package configmerge

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"sync/atomic"

	"github.com/titanous/json5"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// maxOrderedDepth bounds how deeply member order is recovered. Recovering it
// re-reads each nested value, so the cost grows with depth times size; a value
// nested deeper keeps key order. opencode's order-sensitive objects (permission
// rules) sit within the first few levels.
const maxOrderedDepth = 16

// object is a config object that keeps its members in order. A JSON-family
// document keeps its source order, because opencode turns a permission object
// into rules in member order and the last matching rule wins; a YAML or TOML
// document is ordered by key, as their encoders write it. Values are strings,
// integers, float64, bool, nil, []any, or *object.
type object struct {
	keys   []string
	values map[string]any
	// orderUnknown marks an object ordered by key because its source order is
	// not known (YAML, TOML, or a JSON object the order pass could not reread);
	// its order does not count when it is compared.
	orderUnknown bool
}

func newObject() *object {
	return &object{keys: []string{}, values: map[string]any{}, orderUnknown: false}
}

func (o *object) len() int {
	return len(o.keys)
}

func (o *object) get(key string) (any, bool) {
	if o == nil {
		return nil, false
	}
	value, ok := o.values[key]
	return value, ok
}

// orderedKeys returns o's keys in order; a nil o has none.
func (o *object) orderedKeys() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

// childObject returns the member key when it is an object, else nil.
func (o *object) childObject(key string) *object {
	value, _ := o.get(key)
	child, _ := value.(*object)
	return child
}

// set gives key a value: an existing key keeps its position, a new key is
// appended. This is how a JavaScript object, and so opencode's own config merge,
// orders an assignment.
func (o *object) set(key string, value any) {
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

// MarshalJSON writes the members in order.
func (o *object) MarshalJSON() ([]byte, error) {
	var buffer bytes.Buffer
	buffer.WriteByte('{')
	for index, key := range o.keys {
		if index > 0 {
			buffer.WriteByte(',')
		}
		name, _ := json.Marshal(key) // a string always marshals
		value, err := json.Marshal(o.values[key])
		if err != nil {
			return nil, err
		}
		buffer.Write(name)
		buffer.WriteByte(':')
		buffer.Write(value)
	}
	buffer.WriteByte('}')
	return buffer.Bytes(), nil
}

// plain returns o as nested maps and slices for the YAML and TOML encoders,
// which order keys themselves.
func (o *object) plain() map[string]any {
	result := make(map[string]any, len(o.keys))
	for _, key := range o.keys {
		result[key] = plainValue(o.values[key])
	}
	return result
}

func plainValue(value any) any {
	switch typed := value.(type) {
	case *object:
		return typed.plain()
	case []any:
		items := make([]any, len(typed))
		for index, item := range typed {
			items[index] = plainValue(item)
		}
		return items
	default:
		return value
	}
}

// objectsEqual reports whether a and b, both non-nil, hold the same members in the same order;
// when either one's order is unknown, the same members in any order. Otherwise
// a written object whose order cannot be read back would never compare equal
// to what was written, and Reconcile would rewrite it on every run.
func objectsEqual(a, b *object) bool {
	if a.orderUnknown || b.orderUnknown {
		if a.len() != b.len() ||
			slices.ContainsFunc(a.keys, func(key string) bool { _, held := b.get(key); return !held }) {
			return false
		}
	} else if !slices.Equal(a.keys, b.keys) {
		return false
	}
	for _, key := range a.keys {
		if !valuesEqual(a.values[key], b.values[key]) {
			return false
		}
	}
	return true
}

func valuesEqual(a, b any) bool {
	switch typedA := a.(type) {
	case *object:
		typedB, ok := b.(*object)
		return ok && objectsEqual(typedA, typedB)
	case []any:
		typedB, ok := b.([]any)
		return ok && slices.EqualFunc(typedA, typedB, valuesEqual)
	default:
		return reflect.DeepEqual(a, b)
	}
}

// decodeSnippet decodes data in the format name's extension implies,
// defaulting an unknown extension to the JSON family: a best-effort parse the
// caller skips on failure. A top-level null decodes to an object without
// members, so it compares equal to an empty object.
func decodeSnippet(name string, data []byte) (*object, error) {
	format, ok := configdecode.FormatFor(name)
	if !ok {
		format = configdecode.FormatJSON
	}
	plain, err := configdecode.Decode(format, data)
	if err != nil {
		return nil, err
	}
	if format != configdecode.FormatJSON {
		return objectByKey(plain), nil
	}
	return objectInSourceOrder(data, plain, 1), nil
}

// objectByKey converts a decoded map to an object ordered by key.
func objectByKey(plain map[string]any) *object {
	result := newObject()
	result.orderUnknown = true
	for _, key := range slices.Sorted(maps.Keys(plain)) {
		result.set(key, valueByKey(plain[key]))
	}
	return result
}

func valueByKey(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return objectByKey(typed)
	case []any:
		return arrayByKey(typed)
	default:
		return value
	}
}

func arrayByKey(plain []any) []any {
	items := make([]any, len(plain))
	for index, item := range plain {
		items[index] = valueByKey(item)
	}
	return items
}

// memberSequence numbers decoded member names; see sourceKey.
var memberSequence atomic.Uint64

// sourceKey is a member name with the position json5 decoded it at. json5
// decodes a map's members in source order and calls each key's UnmarshalText as
// it goes, so the numbers it draws from memberSequence rise in source order
// within one decode, also while other decodes run.
type sourceKey struct {
	name     string
	position uint64
}

func (key *sourceKey) UnmarshalText(text []byte) error {
	key.name = string(text)
	// gomutants:disable-next-line INTEGER_INCREMENT reason="only the rising order of positions counts, and any positive step keeps it"
	key.position = memberSequence.Add(1)
	return nil
}

// rawValue is a member's source text. Unlike json5.RawMessage it does not copy:
// it aliases the bytes being decoded, so recovering order allocates no copies of
// nested values.
type rawValue []byte

func (value *rawValue) UnmarshalJSON(data []byte) error {
	*value = data
	return nil
}

// objectInSourceOrder rebuilds plain, the json5 decode of the object raw, with
// its members in source order. plain supplies each value's type and scalar
// value; raw supplies the order. A duplicate name keeps its first position and
// its last value, as plain already holds it. Order recovery never fails where
// plain decoded: an object it cannot reread (json5 refuses an empty member name
// as a map key), with everything nested in it, or one nested deeper than
// maxOrderedDepth keeps key order.
func objectInSourceOrder(raw []byte, plain map[string]any, depth int) *object {
	if depth > maxOrderedDepth {
		return objectByKey(plain)
	}
	var members map[sourceKey]rawValue
	if err := json5.Unmarshal(raw, &members); err != nil {
		return objectByKey(plain)
	}
	keys := slices.SortedFunc(
		maps.Keys(members),
		func(a, b sourceKey) int { return cmp.Compare(a.position, b.position) },
	)
	lastRaw := make(map[string]rawValue, len(keys))
	for _, key := range keys {
		lastRaw[key.name] = members[key]
	}
	result := newObject()
	for _, key := range keys {
		if _, seen := result.get(key.name); !seen {
			result.set(key.name, valueInSourceOrder(lastRaw[key.name], plain[key.name], depth))
		}
	}
	return result
}

func valueInSourceOrder(raw rawValue, plain any, depth int) any {
	switch typed := plain.(type) {
	case map[string]any:
		return objectInSourceOrder(raw, typed, depth+1)
	case []any:
		return arrayInSourceOrder(raw, typed, depth+1)
	default:
		return plain
	}
}

func arrayInSourceOrder(raw []byte, plain []any, depth int) []any {
	// gomutants:disable-next-line EXPRESSION_REMOVE,CONDITIONALS_BOUNDARY,BRANCH_IF reason="an object below re-checks the depth itself, so this bound only caps the re-reads of deep arrays; the decoded result is the same"
	if depth > maxOrderedDepth {
		return arrayByKey(plain)
	}
	// raw is the array plain was decoded from, so it rereads without error and
	// to as many items.
	var items []rawValue
	_ = json5.Unmarshal(raw, &items)
	result := make([]any, len(items))
	for index, item := range items {
		result[index] = valueInSourceOrder(item, plain[index], depth)
	}
	return result
}
