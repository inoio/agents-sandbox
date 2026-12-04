package configmerge

import (
	"errors"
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
	document, err := decodeDocument("config.yaml", []byte("b: 1\na: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(document.keys, ",") != "a,b" {
		t.Errorf("keys = %v, want a,b", document.keys)
	}
}

// TestDecodeDocumentBoundsNesting pins the depth bound that keeps order recovery
// linear: a document nested one level past the bound is refused.
func TestDecodeDocumentBoundsNesting(t *testing.T) {
	nested := func(depth int) []byte {
		return []byte(strings.Repeat(`{"a":`, depth) + "1" + strings.Repeat("}", depth))
	}
	if _, err := decodeDocument("x.json", nested(maxObjectDepth)); err != nil {
		t.Errorf("depth %d: %v, want accepted", maxObjectDepth, err)
	}
	if _, err := decodeDocument("x.json", nested(maxObjectDepth+1)); !errors.Is(err, errTooDeep) {
		t.Errorf("depth %d: %v, want errTooDeep", maxObjectDepth+1, err)
	}
	arrays := []byte(strings.Repeat("[", maxObjectDepth) + "1" + strings.Repeat("]", maxObjectDepth))
	if _, err := decodeDocument(
		"x.json",
		append(append([]byte(`{"a":`), arrays...), '}'),
	); !errors.Is(
		err,
		errTooDeep,
	) {
		t.Errorf("nested arrays: %v, want errTooDeep", err)
	}
}

// TestDecodeDocumentKeepsOrderUnderConcurrentDecodes pins that decodes running
// at the same time each keep their own source order.
func TestDecodeDocumentKeepsOrderUnderConcurrentDecodes(t *testing.T) {
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			for range 50 {
				document, err := decodeDocument("x.json", []byte(`{"c":1,"a":2,"b":{"z":1,"y":2}}`))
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

// TestOrderSubsetReordersOnlyTheNamedSlots pins that the named members take the
// given relative order within the positions they hold, while every other member
// keeps its position.
func TestOrderSubsetReordersOnlyTheNamedSlots(t *testing.T) {
	document := objectOf(t, `{"b": 1, "agent": 2, "a": 3}`)
	document.orderSubset([]string{"a", "b"})
	if strings.Join(document.keys, ",") != "a,agent,b" {
		t.Errorf("keys = %v, want a,agent,b", document.keys)
	}
}

// TestObjectSetKeepsAnExistingPosition pins the JavaScript assignment order the
// snippet merge follows.
func TestObjectSetKeepsAnExistingPosition(t *testing.T) {
	document := objectOf(t, `{"a": 1, "b": 2}`)
	document.set("a", 3)
	document.set("c", 4)
	document.remove("b")
	document.remove("missing")
	if strings.Join(document.keys, ",") != "a,c" || document.values["a"] != 3 {
		t.Errorf("document = %v %v, want a=3 then c", document.keys, document.values)
	}
}
