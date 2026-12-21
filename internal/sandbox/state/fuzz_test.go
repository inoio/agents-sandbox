package state

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// FuzzParseState drives arbitrary bytes through both persisted-state parsers:
// the per-project HomeState and the launcher-global RootState. A state file is
// hand-editable and an interrupted write can corrupt either one, so neither may
// panic, a malformed document must be classified as ErrStateUnparsable or
// ErrStateSchemaUnsupported (never a bare error), and a document the parser accepts must serialize stably: a
// re-read of what the writer produces yields the same canonical bytes again, so
// state content never drifts from one rewrite to the next.
//
// One target for both documents: `make fuzz` runs `go test -fuzz='^Fuzz'`, and
// Go requires that regexp to match exactly one fuzz test per package.
func FuzzParseState(f *testing.F) {
	for _, seed := range []string{
		"",
		"{}",
		"~",
		"[]",
		"home_volume: vol\nimage_digest: sha256:abc\n",
		"home_volume: vol\nagent_version: 1.2.3\noffered_versions: [1.2.3]\n",
		"env_state:\n  hash: abc\n  names: [FOO, BAR]\n",
		"migrations:\n  runtime_home:\n    status: completed\n    copied: [vol-a]\n",
		"agents:\n  opencode:\n    last_checked: 2026-01-02T03:04:05Z\n    latest_version: 1.2.3\n",
		"updates:\n  agents:\n    opencode:\n      latest_version: new\nagents:\n  opencode:\n    latest_version: old\n",
		"updates:\n  launcher:\n    last_checked: 2026-01-02T03:04:05Z\nagents:\n  opencode:\n    latest_version: 1.2.3\n",
		"migrations: [unterminated",
		"home_volume: [not, a, string]\n",
		"home:\n\tvolume: tab\n",
		"migrations:\n  a: {status: x}\n  a: {status: y}\n",
		"a: &anchor [1]\nb: *anchor\n",
		"schema: 1\nhome_volume: vol\n",
		"schema: 2\n",
		"schema: -1\n",
		"updates:\n  agents:\n    \"20c\": {}\n    \"90C22\": {}\n    \"22222222222222221129\": {}\n",
	} {
		f.Add([]byte(seed))
	}

	f.Fuzz(func(t *testing.T, data []byte) {
		home, err := parseHomeState(data)
		if err != nil {
			if !errors.Is(err, ErrStateUnparsable) && !errors.Is(err, ErrStateSchemaUnsupported) {
				t.Fatalf(
					"parseHomeState(%q) error = %v, want ErrStateUnparsable or ErrStateSchemaUnsupported",
					data,
					err,
				)
			}
		} else {
			assertSerializesStably(t, "parseHomeState", home, parseHomeState)
		}

		root, err := parseRootState(data)
		if err != nil {
			if !errors.Is(err, ErrStateUnparsable) && !errors.Is(err, ErrStateSchemaUnsupported) {
				t.Fatalf(
					"parseRootState(%q) error = %v, want ErrStateUnparsable or ErrStateSchemaUnsupported",
					data,
					err,
				)
			}
		} else {
			assertSerializesStably(t, "parseRootState", root, parseRootState)
		}
	})
}

// assertSerializesStably checks that a document the parser accepted serializes
// stably: marshaling it and parsing the result yields a document that marshals
// to the same bytes. This is stability after the first write, not preservation
// of the input — a sparse document like `{}` is legitimately expanded to the
// full schema on that first write. What it rules out is a reader that accepts a
// shape the writer keeps rewriting differently.
//
// The bytes are compared after canonicalizing mapping key order: the YAML
// library's natural-order key comparator is non-transitive for long numeric
// keys, so the same map can marshal in different key orders across runs.
func assertSerializesStably[T any](t *testing.T, name string, doc T, parse func([]byte) (T, error)) {
	t.Helper()
	first, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatalf("%s: marshaling an accepted document failed: %v", name, err)
	}
	reparsed, err := parse(first)
	if err != nil {
		t.Fatalf("%s: re-parsing a marshaled document failed: %v (bytes %q)", name, err, first)
	}
	second, err := yaml.Marshal(reparsed)
	if err != nil {
		t.Fatalf("%s: re-marshaling an accepted document failed: %v", name, err)
	}
	if !bytes.Equal(canonicalMappingOrder(t, first), canonicalMappingOrder(t, second)) {
		t.Fatalf("%s: marshaled form is not stable across a re-parse:\nfirst:  %q\nsecond: %q", name, first, second)
	}
}

// canonicalMappingOrder returns the document with every mapping's entries
// sorted lexicographically by key, so comparison ignores map iteration order
// while keeping every value, tag, and style intact.
func canonicalMappingOrder(t *testing.T, data []byte) []byte {
	t.Helper()
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("re-parsing marshaled bytes %q for canonicalization failed: %v", data, err)
	}
	var sortMappings func(*yaml.Node)
	sortMappings = func(node *yaml.Node) {
		if node.Kind == yaml.MappingNode {
			type entry struct{ key, value *yaml.Node }
			entries := make([]entry, 0, len(node.Content)/2)
			for i := 0; i+1 < len(node.Content); i += 2 {
				entries = append(entries, entry{node.Content[i], node.Content[i+1]})
			}
			slices.SortFunc(entries, func(a, b entry) int {
				return strings.Compare(a.key.Value, b.key.Value)
			})
			node.Content = node.Content[:0]
			for _, e := range entries {
				node.Content = append(node.Content, e.key, e.value)
			}
		}
		for _, child := range node.Content {
			sortMappings(child)
		}
	}
	sortMappings(&document)
	canonical, err := yaml.Marshal(&document)
	if err != nil {
		t.Fatalf("re-marshaling canonicalized document failed: %v", err)
	}
	return canonical
}

func TestCanonicalMappingOrderIgnoresMappingKeyOrder(t *testing.T) {
	first := []byte("outer:\n  b: 1\n  nested:\n    d: 2\n    c: 3\n  a: 4\n")
	reordered := []byte("outer:\n  a: 4\n  nested:\n    c: 3\n    d: 2\n  b: 1\n")
	if got, want := canonicalMappingOrder(t, reordered), canonicalMappingOrder(t, first); !bytes.Equal(got, want) {
		t.Fatalf("canonical forms differ:\nfirst:     %q\nreordered: %q", want, got)
	}

	changedValue := []byte("outer:\n  a: 5\n  nested:\n    c: 3\n    d: 2\n  b: 1\n")
	if bytes.Equal(canonicalMappingOrder(t, changedValue), canonicalMappingOrder(t, first)) {
		t.Fatal("canonical form ignored a changed value")
	}
}
