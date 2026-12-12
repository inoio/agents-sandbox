package configdecode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-json-experiment/json/jsontext"
	"github.com/tailscale/hujson"
	"go.yaml.in/yaml/v4"
)

// TransferReason is the value-free class of a transfer parse refusal.
type TransferReason string

const (
	TransferInvalidSyntax     TransferReason = "invalid-syntax"
	TransferAmbiguousDocument TransferReason = "ambiguous-document"
	TransferLimitExceeded     TransferReason = "limit-exceeded"
	TransferUnsupportedFormat TransferReason = "unsupported-format"
)

// TransferError carries a refusal's reason, the byte offset in the original
// input, and the decoded path to the offending node. It never carries input
// bytes or a scalar value, and Error renders only the reason and offset: a
// caller that has a policy for the path renders it, redacting every segment the
// policy does not name statically.
type TransferError struct {
	Reason TransferReason
	Offset int
	Path   []string
}

func (e *TransferError) Error() string {
	return fmt.Sprintf("config transfer: %s at byte %d", e.Reason, e.Offset)
}

const (
	MaxTransferDepth = 64
	MaxTransferNodes = 100_000
)

// TransferKind is the JSON type of a TransferValue.
type TransferKind int

const (
	TransferObject TransferKind = iota
	TransferArray
	TransferString
	TransferNumber
	TransferBool
	TransferNull
)

// TransferMember is one object member, keeping source order.
type TransferMember struct {
	Key       string
	KeyOffset int
	Value     *TransferValue
}

// TransferValue is one node of the ordered transfer tree. Scalar holds a
// decoded string, or the canonical JSON text of a number, bool, or null. Tag is
// a YAML scalar's tag, preserved so a number whose text looks like another form
// (`0x1E`, `1e3`) keeps the tag that decides its decoded value; it is empty for
// JSON and for containers.
type TransferValue struct {
	Kind     TransferKind
	Scalar   string
	Tag      string
	Members  []TransferMember
	Elements []*TransferValue
	Offset   int
}

// TransferDocument is a parsed transfer file. Its tree keeps member order, so
// a policy can classify and replace a value at its exact location.
type TransferDocument struct {
	Format Format
	Root   *TransferValue
}

// The YAML tags a transfer document may carry. A custom tag refuses, so the
// encoder only ever emits these.
const (
	yamlTagMap    = "!!map"
	yamlTagSeq    = "!!seq"
	yamlTagString = "!!str"
	yamlTagInt    = "!!int"
	yamlTagFloat  = "!!float"
	yamlTagBool   = "!!bool"
	yamlTagNull   = "!!null"
)

var utf8BOM = []byte{0xef, 0xbb, 0xbf}

// ParseTransfer parses data as a strict transfer document. The JSON family and
// YAML are supported; TOML refuses with TransferUnsupportedFormat. The parse
// enforces the caller's byte bound, MaxTransferDepth, and MaxTransferNodes, and
// refuses duplicate member names, trailing data, a second YAML document,
// JSON5-only syntax, and YAML anchors, aliases, custom tags, and non-string keys.
func ParseTransfer(format Format, data []byte, maxBytes int) (*TransferDocument, error) {
	switch format {
	case FormatJSON:
		return parseTransferJSON(format, data, maxBytes)
	case FormatYAML:
		return parseTransferYAML(format, data, maxBytes)
	case FormatTOML:
		return nil, transferRefusal(TransferUnsupportedFormat, 0, nil)
	default:
		return nil, transferRefusal(TransferUnsupportedFormat, 0, nil)
	}
}

func parseTransferJSON(format Format, data []byte, maxBytes int) (*TransferDocument, error) {
	if len(data) > maxBytes {
		return nil, transferRefusal(TransferLimitExceeded, 0, nil)
	}

	content := data
	offsetBase := 0
	if bytes.HasPrefix(content, utf8BOM) {
		// Offsets come from the decoder over the standardized bytes. A stripped
		// BOM moved every byte three positions left, so add it back here.
		content = content[len(utf8BOM):]
		offsetBase = len(utf8BOM)
	}
	// hujson refuses a final `//` comment with no terminating newline; adding
	// one moves no offset.
	content = append(append([]byte(nil), content...), '\n')

	// hujson recurses without a depth limit, so the bracket scan runs before it.
	if exceededAt := transferDepthExceededAt(content, MaxTransferDepth); exceededAt >= 0 {
		return nil, transferRefusal(TransferLimitExceeded, exceededAt+offsetBase, nil)
	}

	standardized, err := hujson.Standardize(content)
	if err != nil {
		return nil, transferRefusal(TransferInvalidSyntax, offsetBase, nil)
	}

	// The reader detects duplicates on decoded names itself, so the decoder
	// must permit them far enough for the offending member to be read.
	reader := transferReader{
		decoder:    jsontext.NewDecoder(bytes.NewReader(standardized), jsontext.AllowDuplicateNames(true)),
		offsetBase: offsetBase,
		nodes:      0,
	}
	root, err := reader.readValue(nil)
	if err != nil {
		return nil, err
	}
	return &TransferDocument{Format: format, Root: root}, nil
}

// parseTransferYAML decodes exactly one YAML document into a node tree and
// walks it. The yaml decoder does not report duplicate mapping keys and ignores
// a second document, so the walker refuses both itself.
func parseTransferYAML(format Format, data []byte, maxBytes int) (*TransferDocument, error) {
	if len(data) > maxBytes {
		return nil, transferRefusal(TransferLimitExceeded, 0, nil)
	}

	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return nil, transferRefusal(TransferInvalidSyntax, 0, nil)
	}
	offsets := newYAMLOffsets(data)
	var second yaml.Node
	if err := decoder.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, transferRefusal(TransferInvalidSyntax, offsets.offset(&second), nil)
	}

	reader := transferYAMLReader{offsets: offsets, nodes: 0}
	root, err := reader.readDocument(&document, nil, 1)
	if err != nil {
		return nil, err
	}
	return &TransferDocument{Format: format, Root: root}, nil
}

type transferYAMLReader struct {
	offsets *yamlOffsets
	nodes   int
}

func (r *transferYAMLReader) readDocument(document *yaml.Node, path []string, depth int) (*TransferValue, error) {
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, transferRefusal(TransferInvalidSyntax, r.offsets.offset(document), path)
	}
	return r.readNode(document.Content[0], path, depth)
}

func (r *transferYAMLReader) readNode(node *yaml.Node, path []string, depth int) (*TransferValue, error) {
	offset := r.offsets.offset(node)
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return nil, transferRefusal(TransferAmbiguousDocument, offset, path)
	}
	r.nodes++
	if r.nodes > MaxTransferNodes {
		return nil, transferRefusal(TransferLimitExceeded, offset, path)
	}

	switch node.Kind {
	case yaml.MappingNode:
		if node.ShortTag() != yamlTagMap {
			return nil, transferRefusal(TransferAmbiguousDocument, offset, path)
		}
		if depth > MaxTransferDepth {
			return nil, transferRefusal(TransferLimitExceeded, offset, path)
		}
		return r.readMapping(node, path, depth)
	case yaml.SequenceNode:
		if node.ShortTag() != yamlTagSeq {
			return nil, transferRefusal(TransferAmbiguousDocument, offset, path)
		}
		if depth > MaxTransferDepth {
			return nil, transferRefusal(TransferLimitExceeded, offset, path)
		}
		return r.readSequence(node, path, depth)
	case yaml.ScalarNode:
		kind, supported := transferYAMLScalarKind(node.ShortTag())
		if !supported {
			return nil, transferRefusal(TransferAmbiguousDocument, offset, path)
		}
		if node.ShortTag() == yamlTagFloat && nonFiniteYAMLFloat(node.Value) {
			return nil, transferRefusal(TransferInvalidSyntax, offset, path)
		}
		scalar := node.Value
		if kind == TransferNull && scalar == "" {
			// An implicit YAML null (`a:`, `---`) carries no text; the tree's
			// null keeps the canonical text so Encode writes a value that parses.
			scalar = "null"
		}
		value := transferScalar(kind, scalar, offset)
		value.Tag = node.ShortTag()
		return value, nil
	case yaml.DocumentNode, yaml.AliasNode, yaml.StreamNode:
		return nil, transferRefusal(TransferInvalidSyntax, offset, path)
	default:
		return nil, transferRefusal(TransferInvalidSyntax, offset, path)
	}
}

func (r *transferYAMLReader) readMapping(node *yaml.Node, path []string, depth int) (*TransferValue, error) {
	if len(node.Content)%2 != 0 {
		return nil, transferRefusal(TransferInvalidSyntax, r.offsets.offset(node), path)
	}
	value := &TransferValue{
		Kind:     TransferObject,
		Scalar:   "",
		Tag:      "",
		Members:  nil,
		Elements: nil,
		Offset:   r.offsets.offset(node),
	}
	seen := make(map[string]struct{}, len(node.Content)/2)
	for index := 0; index < len(node.Content); index += 2 {
		key := node.Content[index]
		keyOffset := r.offsets.offset(key)
		if key.Kind != yaml.ScalarNode || key.ShortTag() != yamlTagString || key.Anchor != "" {
			return nil, transferRefusal(TransferAmbiguousDocument, keyOffset, path)
		}
		memberPath := appendPath(path, key.Value)
		if _, duplicate := seen[key.Value]; duplicate {
			return nil, transferRefusal(TransferAmbiguousDocument, keyOffset, memberPath)
		}
		seen[key.Value] = struct{}{}

		memberValue, err := r.readNode(node.Content[index+1], memberPath, depth+1)
		if err != nil {
			return nil, err
		}
		value.Members = append(value.Members, TransferMember{Key: key.Value, KeyOffset: keyOffset, Value: memberValue})
	}
	return value, nil
}

func (r *transferYAMLReader) readSequence(node *yaml.Node, path []string, depth int) (*TransferValue, error) {
	value := &TransferValue{
		Kind:     TransferArray,
		Scalar:   "",
		Tag:      "",
		Members:  nil,
		Elements: nil,
		Offset:   r.offsets.offset(node),
	}
	for index, element := range node.Content {
		elementValue, err := r.readNode(element, appendPath(path, strconv.Itoa(index)), depth+1)
		if err != nil {
			return nil, err
		}
		value.Elements = append(value.Elements, elementValue)
	}
	return value, nil
}

// nonFiniteYAMLFloat reports whether value is a YAML float spelling of
// infinity or NaN. The transfer tree holds only finite numbers — Encode has no
// representation for a non-finite one — so the document is refused before a node
// carries it.
func nonFiniteYAMLFloat(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case ".inf", "+.inf", "-.inf", ".nan":
		return true
	}
	// A finite YAML float parses; an overflowing literal returns ±Inf even
	// though ParseFloat also reports a range error.
	parsed, _ := strconv.ParseFloat(value, 64)
	return math.IsInf(parsed, 0) || math.IsNaN(parsed)
}

func transferYAMLScalarKind(tag string) (TransferKind, bool) {
	switch tag {
	case yamlTagString:
		return TransferString, true
	case yamlTagInt, yamlTagFloat:
		return TransferNumber, true
	case yamlTagBool:
		return TransferBool, true
	case yamlTagNull:
		return TransferNull, true
	}
	return TransferNull, false
}

// yamlOffsets maps a YAML node's 1-based line and character column to a byte
// offset without rescanning the document for every node. lineStarts holds each
// line's byte start; columns holds every line's byte offset per character, so a
// valid position resolves in constant time even on one long flow line.
type yamlOffsets struct {
	data       []byte
	lineStarts []int
	columns    [][]int
}

func newYAMLOffsets(data []byte) *yamlOffsets {
	offsets := &yamlOffsets{data: data, lineStarts: nil, columns: nil}
	lineStart := 0
	var columns []int
	for index := 0; index < len(data); {
		columns = append(columns, index)
		if data[index] == '\n' {
			offsets.lineStarts = append(offsets.lineStarts, lineStart)
			offsets.columns = append(offsets.columns, columns)
			index++
			lineStart = index
			columns = nil
			continue
		}
		_, size := utf8.DecodeRune(data[index:])
		index += size
	}
	offsets.lineStarts = append(offsets.lineStarts, lineStart)
	offsets.columns = append(offsets.columns, columns)
	return offsets
}

// offset converts a node's line and column, counted in characters, to a byte
// offset. An invalid or past-the-end position keeps the previous results: zero
// for a missing position and the data length past the last line.
func (o *yamlOffsets) offset(node *yaml.Node) int {
	if node == nil || node.Line < 1 || node.Column < 1 {
		return 0
	}
	if node.Line > len(o.lineStarts) {
		return len(o.data)
	}
	columns := o.columns[node.Line-1]
	if node.Column-1 < len(columns) {
		return columns[node.Column-1]
	}
	// Only a malformed position reaches a column past the recorded line; keep
	// the old scan for it so the result is unchanged.
	index := o.lineStarts[node.Line-1]
	for column := 1; column < node.Column && index < len(o.data); column++ {
		_, size := utf8.DecodeRune(o.data[index:])
		index += size
	}
	return index
}

type transferReader struct {
	decoder    *jsontext.Decoder
	offsetBase int
	nodes      int
}

func (r *transferReader) readValue(path []string) (*TransferValue, error) {
	token, err := r.decoder.ReadToken()
	if err != nil {
		return nil, r.invalidSyntax()
	}
	r.nodes++
	offset := int(r.decoder.InputOffset()) + r.offsetBase
	if r.nodes > MaxTransferNodes {
		return nil, transferRefusal(TransferLimitExceeded, offset, path)
	}

	switch token.Kind() { //nolint:exhaustive // KindNull is the default branch; every other kind has a case.
	case jsontext.KindBeginObject:
		return r.readObject(path, offset)
	case jsontext.KindBeginArray:
		return r.readArray(path, offset)
	case jsontext.KindString:
		return transferScalar(TransferString, token.String(), offset), nil
	case jsontext.KindNumber:
		return transferScalar(TransferNumber, token.String(), offset), nil
	case jsontext.KindTrue, jsontext.KindFalse:
		return transferScalar(TransferBool, token.String(), offset), nil
	case jsontext.KindInvalid, jsontext.KindEndObject, jsontext.KindEndArray:
		return nil, r.invalidSyntax()
	default:
		// Every other jsontext.Kind has a case above, so this is KindNull.
		return transferScalar(TransferNull, token.String(), offset), nil
	}
}

func (r *transferReader) readObject(path []string, offset int) (*TransferValue, error) {
	value := &TransferValue{Kind: TransferObject, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: offset}
	seen := make(map[string]struct{})
	for {
		key, err := r.decoder.ReadToken()
		if err != nil {
			return nil, r.invalidSyntax()
		}
		if key.Kind() == jsontext.KindEndObject {
			return value, nil
		}
		// The decoder reports a non-string member name as an error, so the token
		// is a string here.
		name := key.String()
		keyOffset := int(r.decoder.InputOffset()) + r.offsetBase
		memberPath := appendPath(path, name)
		if _, duplicate := seen[name]; duplicate {
			return nil, transferRefusal(TransferAmbiguousDocument, keyOffset, memberPath)
		}
		seen[name] = struct{}{}

		memberValue, err := r.readValue(memberPath)
		if err != nil {
			return nil, err
		}
		value.Members = append(value.Members, TransferMember{Key: name, KeyOffset: keyOffset, Value: memberValue})
	}
}

func (r *transferReader) readArray(path []string, offset int) (*TransferValue, error) {
	value := &TransferValue{Kind: TransferArray, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: offset}
	for index := 0; r.decoder.PeekKind() != jsontext.KindEndArray; index++ {
		element, err := r.readValue(appendPath(path, strconv.Itoa(index)))
		if err != nil {
			return nil, err
		}
		value.Elements = append(value.Elements, element)
	}
	// PeekKind just reported the end token, so consuming it cannot fail.
	_, _ = r.decoder.ReadToken()
	return value, nil
}

func (r *transferReader) invalidSyntax() error {
	return transferRefusal(TransferInvalidSyntax, int(r.decoder.InputOffset())+r.offsetBase, nil)
}

func transferRefusal(reason TransferReason, offset int, path []string) *TransferError {
	return &TransferError{Reason: reason, Offset: offset, Path: path}
}

func transferScalar(kind TransferKind, scalar string, offset int) *TransferValue {
	return &TransferValue{Kind: kind, Scalar: scalar, Tag: "", Members: nil, Elements: nil, Offset: offset}
}

func appendPath(path []string, segment string) []string {
	result := make([]string, len(path)+1)
	copy(result, path)
	result[len(path)] = segment
	return result
}

// Encode serializes document's tree without comments. Member and element order
// survive, and the original bytes are never reused. A nil document or root
// refuses, as does a format without an encoder.
func Encode(document *TransferDocument) ([]byte, error) {
	if document == nil || document.Root == nil {
		return nil, transferRefusal(TransferInvalidSyntax, 0, nil)
	}
	switch document.Format {
	case FormatJSON:
		return encodeTransferJSON(document.Root)
	case FormatYAML:
		return encodeTransferYAML(document.Root)
	case FormatTOML:
		return nil, transferRefusal(TransferUnsupportedFormat, 0, nil)
	default:
		return nil, transferRefusal(TransferUnsupportedFormat, 0, nil)
	}
}

func encodeTransferJSON(root *TransferValue) ([]byte, error) {
	var buffer bytes.Buffer
	if err := encodeTransferJSONTo(&buffer, root); err != nil {
		return nil, err
	}
	buffer.WriteByte('\n')
	return buffer.Bytes(), nil
}

// encodeTransferJSONTo writes the tree to writer. Extract for a test that needs
// to exercise an encoder write error, which a bytes.Buffer never produces.
func encodeTransferJSONTo(writer io.Writer, root *TransferValue) error {
	encoder := jsontext.NewEncoder(writer, jsontext.WithIndent("  "))
	return writeTransferJSON(encoder, root)
}

func writeTransferJSON(encoder *jsontext.Encoder, value *TransferValue) error {
	switch value.Kind {
	case TransferObject:
		// A begin token is buffered, so it cannot fail here; a later flush
		// reports any writer error at the end token.
		_ = encoder.WriteToken(jsontext.BeginObject)
		for _, member := range value.Members {
			if err := encoder.WriteToken(jsontext.String(member.Key)); err != nil {
				return err
			}
			if err := writeTransferJSON(encoder, member.Value); err != nil {
				return err
			}
		}
		return encoder.WriteToken(jsontext.EndObject)
	case TransferArray:
		// A begin token is buffered, so it cannot fail here; a later flush
		// reports any writer error at the end token.
		_ = encoder.WriteToken(jsontext.BeginArray)
		for _, element := range value.Elements {
			if err := writeTransferJSON(encoder, element); err != nil {
				return err
			}
		}
		return encoder.WriteToken(jsontext.EndArray)
	case TransferString:
		return encoder.WriteToken(jsontext.String(value.Scalar))
	case TransferNumber, TransferBool, TransferNull:
		return encoder.WriteValue(jsontext.Value(value.Scalar))
	default:
		return transferRefusal(TransferInvalidSyntax, value.Offset, nil)
	}
}

func encodeTransferYAML(root *TransferValue) ([]byte, error) {
	node, err := transferYAMLNode(root)
	if err != nil {
		return nil, err
	}
	return yaml.Marshal(node)
}

func transferYAMLNode(value *TransferValue) (*yaml.Node, error) {
	switch value.Kind {
	case TransferObject:
		node := &yaml.Node{Kind: yaml.MappingNode, Tag: yamlTagMap}
		for _, member := range value.Members {
			memberValue, err := transferYAMLNode(member.Value)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagString, Value: member.Key},
				memberValue)
		}
		return node, nil
	case TransferArray:
		node := &yaml.Node{Kind: yaml.SequenceNode, Tag: yamlTagSeq}
		for _, element := range value.Elements {
			elementValue, err := transferYAMLNode(element)
			if err != nil {
				return nil, err
			}
			node.Content = append(node.Content, elementValue)
		}
		return node, nil
	case TransferString:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   transferYAMLScalarTag(value, yamlTagString),
			Value: value.Scalar,
		}, nil
	case TransferNumber:
		numberTag := transferYAMLScalarTag(value, transferYAMLNumberTag(value.Scalar))
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   numberTag,
			Value: value.Scalar,
			Style: transferYAMLNumberStyle(numberTag, value.Scalar),
		}, nil
	case TransferBool:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   transferYAMLScalarTag(value, yamlTagBool),
			Value: value.Scalar,
		}, nil
	case TransferNull:
		return &yaml.Node{
			Kind:  yaml.ScalarNode,
			Tag:   transferYAMLScalarTag(value, yamlTagNull),
			Value: value.Scalar,
		}, nil
	default:
		return nil, transferRefusal(TransferInvalidSyntax, value.Offset, nil)
	}
}

// transferYAMLScalarTag returns the tag a parsed scalar carried, or the kind's
// default when the tree came from JSON or otherwise has none.
func transferYAMLScalarTag(value *TransferValue, fallback string) string {
	if value.Tag != "" {
		return value.Tag
	}
	return fallback
}

// transferYAMLNumberStyle forces the explicit tag when the scalar's text would
// infer a different one; otherwise the marshaller would drop it and the decoded
// value could change.
func transferYAMLNumberStyle(tag, scalar string) yaml.Style {
	if tag != transferYAMLNumberTag(scalar) {
		return yaml.TaggedStyle
	}
	return 0
}

// transferYAMLNumberTag is the fallback for a number that carries no parsed tag
// (a JSON-sourced tree): keep an integer's text an integer while rendering a
// decimal or exponent form as a float. A parsed YAML scalar keeps its own tag,
// so `0x1E` stays `!!int` and `!!float 1` stays `!!float` regardless of its text.
func transferYAMLNumberTag(scalar string) string {
	if strings.ContainsAny(scalar, ".eE") {
		return yamlTagFloat
	}
	return yamlTagInt
}

// transferDepthExceededAt returns the offset at which the bracket depth first
// exceeds limit, or -1. It skips strings and comments so their brackets do not
// count, and it decides nothing about acceptance.
func transferDepthExceededAt(data []byte, limit int) int {
	depth := 0
	for index := 0; index < len(data); {
		switch data[index] {
		case '"':
			index = skipTransferString(data, index)
		case '/':
			index = skipTransferComment(data, index)
		case '{', '[':
			depth++
			if depth > limit {
				return index
			}
			index++
		case '}', ']':
			if depth > 0 {
				depth--
			}
			index++
		default:
			index++
		}
	}
	return -1
}

func skipTransferString(data []byte, index int) int {
	index++
	for index < len(data) {
		switch data[index] {
		case '\\':
			index += 2
		case '"':
			return index + 1
		default:
			index++
		}
	}
	return index
}

func skipTransferComment(data []byte, index int) int {
	if index+1 >= len(data) {
		return index + 1
	}
	switch data[index+1] {
	case '/':
		index += 2
		for index < len(data) && data[index] != '\n' {
			index++
		}
		return index
	case '*':
		index += 2
		for index+1 < len(data) && (data[index] != '*' || data[index+1] != '/') {
			index++
		}
		if index+1 < len(data) {
			return index + 2
		}
		return len(data)
	}
	return index + 1
}
