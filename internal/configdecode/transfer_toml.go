package configdecode

import (
	"maps"
	"math"
	"slices"
	"strconv"

	"github.com/pelletier/go-toml/v2"
)

// parseTransferTOML decodes data with go-toml, which refuses duplicate keys and
// bounds value nesting, and builds the tree from the decoded map. TOML tables
// carry no order, so members are sorted by key.
func parseTransferTOML(data []byte, maxBytes int) (*TransferDocument, error) {
	if len(data) > maxBytes {
		return nil, transferRefusal(TransferLimitExceeded, 0, nil)
	}
	var table map[string]any
	if err := toml.Unmarshal(data, &table); err != nil {
		return nil, transferRefusal(TransferInvalidSyntax, 0, nil)
	}
	builder := transferTOMLBuilder{nodes: 0}
	root, err := builder.build(table, nil, 1)
	if err != nil {
		return nil, err
	}
	return &TransferDocument{Format: FormatTOML, Root: root}, nil
}

type transferTOMLBuilder struct {
	nodes int
}

// build converts one decoded value. A node's offset is its position in the
// walk, because the decoded map carries no byte positions.
func (b *transferTOMLBuilder) build(decoded any, path []string, depth int) (*TransferValue, error) {
	offset := b.nodes
	b.nodes++
	if b.nodes > MaxTransferNodes {
		return nil, transferRefusal(TransferLimitExceeded, offset, path)
	}

	switch typed := decoded.(type) {
	case map[string]any:
		if depth > MaxTransferDepth {
			return nil, transferRefusal(TransferLimitExceeded, offset, path)
		}
		return b.buildTable(typed, offset, path, depth)
	case []any:
		if depth > MaxTransferDepth {
			return nil, transferRefusal(TransferLimitExceeded, offset, path)
		}
		return b.buildArray(typed, offset, path, depth)
	case string:
		return transferScalar(TransferString, typed, offset), nil
	case bool:
		return transferScalar(TransferBool, strconv.FormatBool(typed), offset), nil
	case int64:
		return transferScalar(TransferNumber, strconv.FormatInt(typed, 10), offset), nil
	case float64:
		if math.IsInf(typed, 0) || math.IsNaN(typed) {
			return nil, transferRefusal(TransferAmbiguousDocument, offset, path)
		}
		return transferScalar(TransferNumber, transferTOMLFloatText(typed), offset), nil
	default:
		// Dates and times have no JSON type.
		return nil, transferRefusal(TransferAmbiguousDocument, offset, path)
	}
}

func (b *transferTOMLBuilder) buildTable(
	table map[string]any, offset int, path []string, depth int,
) (*TransferValue, error) {
	value := &TransferValue{Kind: TransferObject, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: offset}
	for _, key := range slices.Sorted(maps.Keys(table)) {
		member, err := b.build(table[key], appendPath(path, key), depth+1)
		if err != nil {
			return nil, err
		}
		value.Members = append(value.Members, TransferMember{Key: key, KeyOffset: member.Offset, Value: member})
	}
	return value, nil
}

func (b *transferTOMLBuilder) buildArray(
	array []any, offset int, path []string, depth int,
) (*TransferValue, error) {
	value := &TransferValue{Kind: TransferArray, Scalar: "", Tag: "", Members: nil, Elements: nil, Offset: offset}
	for index, element := range array {
		built, err := b.build(element, appendPath(path, strconv.Itoa(index)), depth+1)
		if err != nil {
			return nil, err
		}
		value.Elements = append(value.Elements, built)
	}
	return value, nil
}

// transferTOMLFloatText keeps a decimal point or exponent in a float's text, so
// that it stays a float when encoded again.
func transferTOMLFloatText(number float64) string {
	// gomutants:disable-next-line INTEGER_INCREMENT reason="every negative precision means shortest"
	text := strconv.FormatFloat(number, 'g', -1, 64)
	if isTransferFloatText(text) {
		return text
	}
	return text + ".0"
}

func encodeTransferTOML(root *TransferValue) ([]byte, error) {
	if root.Kind != TransferObject {
		return nil, transferRefusal(TransferInvalidSyntax, root.Offset, nil)
	}
	table, err := transferTOMLValue(root)
	if err != nil {
		return nil, err
	}
	return toml.Marshal(table)
}

// transferTOMLValue converts a node for the TOML marshaller. A null and a
// number outside int64 or float64 have no TOML form and refuse.
func transferTOMLValue(value *TransferValue) (any, error) {
	switch value.Kind {
	case TransferObject:
		table := make(map[string]any, len(value.Members))
		for _, member := range value.Members {
			converted, err := transferTOMLValue(member.Value)
			if err != nil {
				return nil, err
			}
			table[member.Key] = converted
		}
		return table, nil
	case TransferArray:
		array := make([]any, 0, len(value.Elements))
		for _, element := range value.Elements {
			converted, err := transferTOMLValue(element)
			if err != nil {
				return nil, err
			}
			array = append(array, converted)
		}
		return array, nil
	case TransferString:
		return value.Scalar, nil
	case TransferBool:
		// ParseBool reads every spelling YAML tags as a boolean.
		boolean, err := strconv.ParseBool(value.Scalar)
		if err != nil {
			return nil, transferRefusal(TransferInvalidSyntax, value.Offset, nil)
		}
		return boolean, nil
	case TransferNumber:
		return transferTOMLNumber(value)
	case TransferNull:
		return nil, transferRefusal(TransferInvalidSyntax, value.Offset, nil)
	default:
		return nil, transferRefusal(TransferInvalidSyntax, value.Offset, nil)
	}
}

// transferTOMLNumber reads a number in its JSON, TOML or YAML spelling. An
// integer outside int64 refuses instead of losing precision as a float.
func transferTOMLNumber(value *TransferValue) (any, error) {
	// Base 0 reads the prefixed and grouped integers of YAML.
	integer, err := strconv.ParseInt(value.Scalar, 0, 64)
	if err == nil {
		return integer, nil
	}
	if isTransferFloatText(value.Scalar) {
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="ParseFloat reads every bit size but 32 as 64"
		number, floatErr := strconv.ParseFloat(value.Scalar, 64)
		if floatErr == nil {
			return number, nil
		}
	}
	return nil, transferRefusal(TransferInvalidSyntax, value.Offset, nil)
}
