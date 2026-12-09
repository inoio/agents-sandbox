package configdecode

import (
	"bytes"
	"errors"
	"fmt"
	"io"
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
// decoded string, or the canonical JSON text of a number, bool, or null.
type TransferValue struct {
	Kind     TransferKind
	Scalar   string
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
	if _, err := reader.decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, transferRefusal(TransferInvalidSyntax, int(reader.decoder.InputOffset())+offsetBase, nil)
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
	var second yaml.Node
	if err := decoder.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, transferRefusal(TransferInvalidSyntax, transferYAMLOffset(data, &second), nil)
	}

	reader := transferYAMLReader{data: data, nodes: 0}
	root, err := reader.readDocument(&document, nil, 1)
	if err != nil {
		return nil, err
	}
	return &TransferDocument{Format: format, Root: root}, nil
}

type transferYAMLReader struct {
	data  []byte
	nodes int
}

func (r *transferYAMLReader) readDocument(document *yaml.Node, path []string, depth int) (*TransferValue, error) {
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 {
		return nil, transferRefusal(TransferInvalidSyntax, transferYAMLOffset(r.data, document), path)
	}
	return r.readNode(document.Content[0], path, depth)
}

func (r *transferYAMLReader) readNode(node *yaml.Node, path []string, depth int) (*TransferValue, error) {
	offset := transferYAMLOffset(r.data, node)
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
		scalar := node.Value
		if kind == TransferNull && scalar == "" {
			// An implicit YAML null (`a:`, `---`) carries no text; the tree's
			// null keeps the canonical text so Encode writes a value that parses.
			scalar = "null"
		}
		return transferScalar(kind, scalar, offset), nil
	case yaml.DocumentNode, yaml.AliasNode, yaml.StreamNode:
		return nil, transferRefusal(TransferInvalidSyntax, offset, path)
	default:
		return nil, transferRefusal(TransferInvalidSyntax, offset, path)
	}
}

func (r *transferYAMLReader) readMapping(node *yaml.Node, path []string, depth int) (*TransferValue, error) {
	if len(node.Content)%2 != 0 {
		return nil, transferRefusal(TransferInvalidSyntax, transferYAMLOffset(r.data, node), path)
	}
	value := &TransferValue{
		Kind:     TransferObject,
		Scalar:   "",
		Members:  nil,
		Elements: nil,
		Offset:   transferYAMLOffset(r.data, node),
	}
	seen := make(map[string]struct{}, len(node.Content)/2)
	for index := 0; index < len(node.Content); index += 2 {
		key := node.Content[index]
		keyOffset := transferYAMLOffset(r.data, key)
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
		Members:  nil,
		Elements: nil,
		Offset:   transferYAMLOffset(r.data, node),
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

// transferYAMLOffset converts a node's line and column, counted in characters,
// to a byte offset in data.
func transferYAMLOffset(data []byte, node *yaml.Node) int {
	if node == nil || node.Line < 1 || node.Column < 1 {
		return 0
	}
	index := 0
	for line := 1; line < node.Line && index < len(data); {
		if data[index] == '\n' {
			line++
		}
		index++
	}
	for column := 1; column < node.Column && index < len(data); column++ {
		_, size := utf8.DecodeRune(data[index:])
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

	switch token.Kind() {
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
	case jsontext.KindNull:
		return transferScalar(TransferNull, token.String(), offset), nil
	case jsontext.KindInvalid, jsontext.KindEndObject, jsontext.KindEndArray:
		return nil, r.invalidSyntax()
	default:
		return nil, r.invalidSyntax()
	}
}

func (r *transferReader) readObject(path []string, offset int) (*TransferValue, error) {
	value := &TransferValue{Kind: TransferObject, Scalar: "", Members: nil, Elements: nil, Offset: offset}
	seen := make(map[string]struct{})
	for r.decoder.PeekKind() != jsontext.KindEndObject {
		key, err := r.decoder.ReadToken()
		if err != nil || key.Kind() != jsontext.KindString {
			return nil, r.invalidSyntax()
		}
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
	if _, err := r.decoder.ReadToken(); err != nil {
		return nil, r.invalidSyntax()
	}
	return value, nil
}

func (r *transferReader) readArray(path []string, offset int) (*TransferValue, error) {
	value := &TransferValue{Kind: TransferArray, Scalar: "", Members: nil, Elements: nil, Offset: offset}
	for index := 0; r.decoder.PeekKind() != jsontext.KindEndArray; index++ {
		element, err := r.readValue(appendPath(path, strconv.Itoa(index)))
		if err != nil {
			return nil, err
		}
		value.Elements = append(value.Elements, element)
	}
	if _, err := r.decoder.ReadToken(); err != nil {
		return nil, r.invalidSyntax()
	}
	return value, nil
}

func (r *transferReader) invalidSyntax() error {
	return transferRefusal(TransferInvalidSyntax, int(r.decoder.InputOffset())+r.offsetBase, nil)
}

func transferRefusal(reason TransferReason, offset int, path []string) *TransferError {
	return &TransferError{Reason: reason, Offset: offset, Path: path}
}

func transferScalar(kind TransferKind, scalar string, offset int) *TransferValue {
	return &TransferValue{Kind: kind, Scalar: scalar, Members: nil, Elements: nil, Offset: offset}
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
	encoder := jsontext.NewEncoder(&buffer, jsontext.WithIndent("  "))
	if err := writeTransferJSON(encoder, root); err != nil {
		return nil, err
	}
	buffer.WriteByte('\n')
	return buffer.Bytes(), nil
}

func writeTransferJSON(encoder *jsontext.Encoder, value *TransferValue) error {
	switch value.Kind {
	case TransferObject:
		if err := encoder.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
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
		if err := encoder.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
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
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagString, Value: value.Scalar}, nil
	case TransferNumber:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: transferYAMLNumberTag(value.Scalar), Value: value.Scalar}, nil
	case TransferBool:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagBool, Value: value.Scalar}, nil
	case TransferNull:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: yamlTagNull, Value: value.Scalar}, nil
	default:
		return nil, transferRefusal(TransferInvalidSyntax, value.Offset, nil)
	}
}

// transferYAMLNumberTag keeps an integer's text an integer while rendering a
// decimal or exponent form as a float. The tag decides the emitted form; the
// parse maps both back to TransferNumber.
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
