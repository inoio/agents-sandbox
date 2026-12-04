package configmerge

import (
	"strings"
	"sync"
	"testing"
)

// TestDecodeDocumentKeepsJSON5SourceOrder pins source order across the JSON5
// forms a snippet may use: unquoted, single-quoted, and escaped member names,
// comments, and trailing commas.
func TestDecodeDocumentKeepsJSON5SourceOrder(t *testing.T) {
	document := objectOf(t, "{\n  // comment\n  zeta: 1,\n  'b\\u0041': 2,\n  \"*\": 3, /* c */ alpha: 4,\n}")
	want := []string{"zeta", "bA", "*", "alpha"}
	if strings.Join(document.keys, ",") != strings.Join(want, ",") {
		t.Errorf("keys = %v, want %v", document.keys, want)
	}
}

// TestDecodeDocumentOrdersYAMLByKey pins that YAML keeps its key-sorted order,
// as its encoder writes it.
func TestDecodeDocumentOrdersYAMLByKey(t *testing.T) {
	// The flow form is also valid JSON, so only the format decides its order.
	for _, data := range []string{"b: 1\na: 2\n", `{"b": 1, "a": 2}`} {
		document, err := decodeSnippet("config.yaml", []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Join(document.keys, ",") != "a,b" {
			t.Errorf("%q: keys = %v, want a,b", data, document.keys)
		}
	}
}

// TestDecodeDocumentKeepsKeyOrderPastTheDepthBound pins that member order is
// recovered down to maxOrderedDepth and that a value nested deeper still
// decodes, in key order, instead of failing.
func TestDecodeDocumentKeepsKeyOrderPastTheDepthBound(t *testing.T) {
	nested := func(depth int) []byte {
		return []byte(strings.Repeat(`{"o":`, depth-1) + `{"b":1,"a":2}` + strings.Repeat("}", depth-1))
	}
	innermost := func(document *object) *object {
		for document.childObject("o") != nil {
			document = document.childObject("o")
		}
		return document
	}
	// The bound is 16 levels, as the decoding spec states.
	cases := map[int]string{16: "b,a", 17: "a,b", 200: "a,b"}
	for depth, want := range cases {
		document, err := decodeSnippet("x.json", nested(depth))
		if err != nil {
			t.Fatalf("depth %d: %v", depth, err)
		}
		if got := strings.Join(innermost(document).keys, ","); got != want {
			t.Errorf("depth %d: innermost keys = %s, want %s", depth, got, want)
		}
	}
}

// TestDecodeDocumentAcceptsAnEmptyMemberName pins that an object json5 cannot
// reread for its order (it refuses an empty member name as a map key) still
// decodes, in key order, while its siblings keep source order.
func TestDecodeDocumentAcceptsAnEmptyMemberName(t *testing.T) {
	document := objectOf(t, `{"z": {"y": 1, "": 2, "a": 3}, "b": {"d": 1, "c": 2}}`)
	if strings.Join(document.keys, ",") != "z,b" {
		t.Errorf("keys = %v, want z,b", document.keys)
	}
	if got := strings.Join(document.childObject("z").keys, ","); got != ",a,y" {
		t.Errorf("z keys = %q, want the key order of \"\", a, and y", got)
	}
	if got := strings.Join(document.childObject("b").keys, ","); got != "d,c" {
		t.Errorf("b keys = %s, want d,c", got)
	}
}

// TestDecodeDocumentKeepsOrderUnderConcurrentDecodes pins that decodes running
// at the same time each keep their own source order. A non-atomic sequence is
// caught reliably only under -race (make test-race).
func TestDecodeDocumentKeepsOrderUnderConcurrentDecodes(t *testing.T) {
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 50 {
				document, err := decodeSnippet("x.json", []byte(`{"c":1,"a":2,"b":{"z":1,"y":2}}`))
				if err != nil {
					t.Error(err)
					return
				}
				if strings.Join(document.keys, ",") != "c,a,b" ||
					strings.Join(document.childObject("b").keys, ",") != "z,y" {
					t.Errorf("keys = %v, want c,a,b with b z,y", document.keys)
					return
				}
			}
		})
	}
	group.Wait()
}

// TestObjectSetKeepsAnExistingPosition pins the JavaScript assignment order a
// decoded duplicate name follows.
func TestObjectSetKeepsAnExistingPosition(t *testing.T) {
	document := objectOf(t, `{"a": 1, "b": 2}`)
	document.set("a", 3)
	document.set("c", 4)
	if strings.Join(document.keys, ",") != "a,b,c" || document.values["a"] != 3 {
		t.Errorf("document = %v %v, want a=3, b, then c", document.keys, document.values)
	}
}

// TestDecodeDocumentKeepsArraysPastTheDepthBound pins that an array nested past
// maxOrderedDepth still decodes, its objects in key order.
func TestDecodeDocumentKeepsArraysPastTheDepthBound(t *testing.T) {
	depth := maxOrderedDepth + 1
	data := []byte(strings.Repeat(`{"o":`, depth-1) + `[{"b":1,"a":2}]` + strings.Repeat("}", depth-1))
	document, err := decodeSnippet("x.json", data)
	if err != nil {
		t.Fatal(err)
	}
	for document.childObject("o") != nil {
		document = document.childObject("o")
	}
	items, _ := document.values["o"].([]any)
	if len(items) != 1 {
		t.Fatalf("innermost array = %v, want one object", document.values["o"])
	}
	if item, _ := items[0].(*object); item == nil || strings.Join(item.keys, ",") != "a,b" {
		t.Errorf("array item = %v, want an object in key order a,b", items[0])
	}
}

// TestDecodeDocumentCountsAnArrayAsOneLevel pins that an array is one nesting
// level: an object inside an array keeps source order down to level 16.
func TestDecodeDocumentCountsAnArrayAsOneLevel(t *testing.T) {
	// objects levels hold the array, the array is one more level, and the
	// object inside it one more again.
	itemKeys := func(objects int) string {
		data := strings.Repeat(`{"o":`, objects-1) + `{"o":[{"b":1,"a":2}]}` + strings.Repeat("}", objects-1)
		document := objectOf(t, data)
		for document.childObject("o") != nil {
			document = document.childObject("o")
		}
		items, _ := document.values["o"].([]any)
		item, _ := items[0].(*object)
		return strings.Join(item.keys, ",")
	}
	if got := itemKeys(14); got != "b,a" {
		t.Errorf("item at level 16: keys = %s, want source order b,a", got)
	}
	if got := itemKeys(15); got != "a,b" {
		t.Errorf("item at level 17: keys = %s, want key order a,b", got)
	}
}

// TestObjectsEqualCountsOrderOnlyWhereItIsKnown pins the comparison rules: a
// known order must match, an unknown order on either side compares members
// only, and a member's kind must match.
func TestObjectsEqualCountsOrderOnlyWhereItIsKnown(t *testing.T) {
	unknown := func(document string) *object {
		decoded, err := decodeSnippet("x.yaml", []byte(document))
		if err != nil {
			t.Fatal(err)
		}
		return decoded
	}
	cases := map[string]struct {
		a, b *object
		want bool
	}{
		"known order differs":                  {objectOf(t, `{"b":1,"a":2}`), objectOf(t, `{"a":2,"b":1}`), false},
		"unknown order, same members":          {unknown("a: x\nb: y\n"), objectOf(t, `{"b":"y","a":"x"}`), true},
		"unknown order, a member more":         {unknown("a: x\n"), objectOf(t, `{"b":"y","a":"x"}`), false},
		"unknown order, other member":          {unknown("a: x\nc: y\n"), objectOf(t, `{"b":"y","a":"x"}`), false},
		"unknown order, a null member renamed": {unknown("a: x\nc: null\n"), objectOf(t, `{"b":null,"a":"x"}`), false},
		"an object against a scalar":           {objectOf(t, `{"a":{}}`), objectOf(t, `{"a":1}`), false},
		"an empty array against a scalar":      {objectOf(t, `{"a":[]}`), objectOf(t, `{"a":"x"}`), false},
	}
	for name, tc := range cases {
		if got := objectsEqual(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: objectsEqual = %v, want %v", name, got, tc.want)
		}
	}
}
