package configmerge

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestBuildLayersReportsTheOwningLayer pins that every decoded key path maps to
// the index of the layer whose value won the merge: a lower layer's key keeps
// its owner, and a higher layer's override takes its own.
func TestBuildLayersReportsTheOwningLayer(t *testing.T) {
	generic, perSlug, project := t.TempDir(), t.TempDir(), t.TempDir()
	writeSnippet(t, generic, "opencode-a.json", `{"a": "generic", "b": "generic"}`)
	writeSnippet(t, perSlug, "opencode-b.json", `{"b": "per-slug"}`)
	writeSnippet(t, project, "opencode-c.json", `{"c": "project"}`)

	merged, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{Dir: generic},
		{Dir: perSlug},
		{Dir: project},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]string
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["a"] != "generic" || parsed["b"] != "per-slug" || parsed["c"] != "project" {
		t.Errorf("merged = %v, want a=generic b=per-slug c=project", parsed)
	}
	want := map[string]int{
		ownedPathKey([]string{"a"}): 0,
		ownedPathKey([]string{"b"}): 1,
		ownedPathKey([]string{"c"}): 2,
	}
	for key, layer := range want {
		if ownership[key] != layer {
			t.Errorf("Ownership[%q] = %d, want %d", key, ownership[key], layer)
		}
	}
}

// TestBuildLayersSubstitutesTheCandidate pins that a candidate named like an
// on-disk snippet replaces that file's contribution to the merge and owns the
// keys it sets.
func TestBuildLayersSubstitutesTheCandidate(t *testing.T) {
	generic, perSlug := t.TempDir(), t.TempDir()
	writeSnippet(t, generic, "opencode-base.json", `{"keep": true}`)
	writeSnippet(t, perSlug, "opencode-model.json", `{"model": "disk"}`)

	merged, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{Dir: generic},
		{
			Dir:           perSlug,
			CandidateName: "opencode-model.json",
			Candidate:     []byte(`{"model": "candidate"}`),
		},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["model"] != "candidate" {
		t.Errorf("model = %v, want the candidate value", parsed["model"])
	}
	if parsed["keep"] != true {
		t.Errorf("keep = %v, want the generic layer's key", parsed["keep"])
	}
	if ownership[ownedPathKey([]string{"model"})] != 1 {
		t.Errorf("Ownership[model] = %d, want the candidate's layer 1", ownership[ownedPathKey([]string{"model"})])
	}
	wantSource := filepath.Join(perSlug, "opencode-model.json")
	if !slices.Contains(merged.Sources, wantSource) {
		t.Errorf("sources = %v, want the substituted file %q", merged.Sources, wantSource)
	}
	if !slices.Contains(merged.Sources, filepath.Join(generic, "opencode-base.json")) {
		t.Errorf("sources = %v, want the generic layer's file too", merged.Sources)
	}
}

// TestBuildLayersKeepsMemberOrder pins that a JSON-family object merged across
// layers keeps source order: opencode reads a permission object's members as
// rules in that order.
func TestBuildLayersKeepsMemberOrder(t *testing.T) {
	user, project := t.TempDir(), t.TempDir()
	writeSnippet(t, user, "opencode-permissions.json", `{"permission": {"bash": {"*": "ask", "git *": "deny"}}}`)
	writeSnippet(
		t,
		project,
		"opencode-permissions.json",
		`{"permission": {"bash": {"git status": "allow", "*": "deny"}}}`,
	)

	merged, _, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{Dir: user},
		{Dir: project},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	assertMemberOrder(t, merged.Content, "git *", "git status", "*")
}

// TestBuildLayersAddsAnAbsentCandidate pins that a candidate whose name is not
// on disk still merges into its layer at its name position.
func TestBuildLayersAddsAnAbsentCandidate(t *testing.T) {
	generic, perSlug := t.TempDir(), t.TempDir()
	writeSnippet(t, generic, "opencode-a.json", `{"a": 1}`)
	writeSnippet(t, perSlug, "opencode-b.json", `{"b": 2}`)

	merged, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{Dir: generic},
		{
			Dir:           perSlug,
			CandidateName: "opencode-z.json",
			Candidate:     []byte(`{"z": 3}`),
		},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]int
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["z"] != 3 {
		t.Errorf("z = %v, want the absent candidate's value", parsed["z"])
	}
	if ownership[ownedPathKey([]string{"z"})] != 1 {
		t.Errorf("Ownership[z] = %d, want the candidate's layer 1", ownership[ownedPathKey([]string{"z"})])
	}
}

// TestBuildLayersKeepsTheCandidatesNamePosition pins that a candidate named
// between two on-disk snippets merges between them: it overrides the earlier
// file's key and is overridden by the later file's key.
func TestBuildLayersKeepsTheCandidatesNamePosition(t *testing.T) {
	dir := t.TempDir()
	writeSnippet(t, dir, "opencode-a.json", `{"x": "a"}`)
	writeSnippet(t, dir, "opencode-c.json", `{"y": "c"}`)

	merged, _, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{{
		Dir:           dir,
		CandidateName: "opencode-b.json",
		Candidate:     []byte(`{"x": "b", "y": "b"}`),
	}})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]string
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["x"] != "b" {
		t.Errorf("x = %q, want the candidate above a.json", parsed["x"])
	}
	if parsed["y"] != "c" {
		t.Errorf("y = %q, want c.json above the candidate", parsed["y"])
	}
}

// TestBuildLayersMergesACandidateInADirectorylessLayer pins that a synthesized
// layer with no directory still merges its candidate, and that SourcePath names
// it in Sources instead of a bare basename.
func TestBuildLayersMergesACandidateInADirectorylessLayer(t *testing.T) {
	onDisk := t.TempDir()
	writeSnippet(t, onDisk, "opencode-a.json", `{"a": 1}`)
	sourcePath := filepath.Join(t.TempDir(), "opencode-drop-in.json")

	merged, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{Dir: onDisk},
		{Dir: "", CandidateName: "opencode-drop-in.json", Candidate: []byte(`{"b": 2}`), SourcePath: sourcePath},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]int
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["b"] != 2 {
		t.Errorf("b = %d, want the directoryless candidate's value", parsed["b"])
	}
	if ownership[ownedPathKey([]string{"b"})] != 1 {
		t.Errorf("Ownership[b] = %d, want the candidate's layer 1", ownership[ownedPathKey([]string{"b"})])
	}
	for _, source := range merged.Sources {
		if source == "opencode-drop-in.json" {
			t.Errorf("sources = %v, want SourcePath not a bare basename", merged.Sources)
		}
	}
	if !slices.Contains(merged.Sources, sourcePath) {
		t.Errorf("sources = %v, want the candidate's source path %q", merged.Sources, sourcePath)
	}
}

// TestBuildLayersMergesACandidateWhenTheDirectoryReadFails pins that an
// unreadable layer still contributes its candidate.
func TestBuildLayersMergesACandidateWhenTheDirectoryReadFails(t *testing.T) {
	original := readDir
	readDir = func(string) ([]os.DirEntry, error) { return nil, errors.New("unreadable") }
	t.Cleanup(func() { readDir = original })

	merged, _, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{{
		Dir:           t.TempDir(),
		CandidateName: "opencode-b.json",
		Candidate:     []byte(`{"b": 2}`),
	}})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]int
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["b"] != 2 {
		t.Errorf("b = %d, want the candidate merged despite the read error", parsed["b"])
	}
}

// TestBuildLayersMergesIntoCandidateOwnedContainers pins the ownership
// granularity for a container the candidate introduced: a higher layer's leaf
// override owns only that leaf, while its sibling stays the candidate's.
func TestBuildLayersMergesIntoCandidateOwnedContainers(t *testing.T) {
	dir := t.TempDir()

	_, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{
			Dir:           dir,
			CandidateName: "opencode-a.json",
			Candidate:     []byte(`{"obj": {"leaf": 1, "sibling": 2}}`),
		},
		{Dir: dir, CandidateName: "opencode-b.json", Candidate: []byte(`{"obj": {"leaf": 9}}`)},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	if ownership[ownedPathKey([]string{"obj"})] != 0 {
		t.Errorf("Ownership[obj] = %d, want the candidate's layer 0", ownership[ownedPathKey([]string{"obj"})])
	}
	if ownership[ownedPathKey([]string{"obj", "leaf"})] != 1 {
		t.Errorf("Ownership[obj.leaf] = %d, want the higher layer 1", ownership[ownedPathKey([]string{"obj", "leaf"})])
	}
	if ownership[ownedPathKey([]string{"obj", "sibling"})] != 0 {
		t.Errorf(
			"Ownership[obj.sibling] = %d, want the candidate's layer 0",
			ownership[ownedPathKey([]string{"obj", "sibling"})],
		)
	}
}

// TestBuildLayersOwnsACandidateArrayAtItsPath pins that an array is owned as a
// whole by the candidate that set it.
func TestBuildLayersOwnsACandidateArrayAtItsPath(t *testing.T) {
	_, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{{
		Dir:           t.TempDir(),
		CandidateName: "opencode-a.json",
		Candidate:     []byte(`{"arr": [1, 2]}`),
	}})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	if ownership[ownedPathKey([]string{"arr"})] != 0 {
		t.Errorf("Ownership[arr] = %d, want the candidate's layer 0", ownership[ownedPathKey([]string{"arr"})])
	}
}

// TestBuildLayersTypeReplacementClearsDescendantOwnership pins that replacing a
// candidate-owned object with a scalar hands the path to the higher layer and
// drops the old descendant owners.
func TestBuildLayersTypeReplacementClearsDescendantOwnership(t *testing.T) {
	dir := t.TempDir()

	_, ownership, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{
		{
			Dir:           dir,
			CandidateName: "opencode-a.json",
			Candidate:     []byte(`{"obj": {"leaf": 1, "sibling": 2}}`),
		},
		{Dir: dir, CandidateName: "opencode-b.json", Candidate: []byte(`{"obj": "scalar"}`)},
	})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	if ownership[ownedPathKey([]string{"obj"})] != 1 {
		t.Errorf("Ownership[obj] = %d, want the replacing layer 1", ownership[ownedPathKey([]string{"obj"})])
	}
	for _, path := range [][]string{{"obj", "leaf"}, {"obj", "sibling"}} {
		if _, owned := ownership[ownedPathKey(path)]; owned {
			t.Errorf("Ownership[%v] still owned after the scalar replacement", path)
		}
	}
}

// TestOwnedPathsRoundTripsKeys pins that OwnedPaths decodes the length-prefixed
// keys back to their paths, including a NUL inside a segment and a dot or
// underscore, without confusing either with a shorter path.
func TestOwnedPathsRoundTripsKeys(t *testing.T) {
	paths := [][]string{{"a\x00b"}, {"a.b_c"}, {"a", "b"}}
	ownership := make(Ownership, len(paths))
	for layer, path := range paths {
		ownership[ownedPathKey(path)] = layer
	}

	decoded := OwnedPaths(ownership)
	if len(decoded) != len(paths) {
		t.Fatalf("OwnedPaths returned %d paths, want %d", len(decoded), len(paths))
	}
	seen := make(map[string]int, len(decoded))
	for _, path := range decoded {
		seen[ownedPathKey(path)]++
	}
	for _, want := range paths {
		if seen[ownedPathKey(want)] != 1 {
			t.Errorf("OwnedPaths = %v, want the distinct path %v", decoded, want)
		}
	}
}

// TestBuildLayersKeepsACandidatesPositionPastADirectoryOfItsName pins that a
// directory named exactly like the candidate is skipped without pushing the
// candidate past the files that follow it.
func TestBuildLayersKeepsACandidatesPositionPastADirectoryOfItsName(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "opencode-b.json"), 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	writeSnippet(t, dir, "opencode-c.json", `{"x": "c"}`)

	merged, _, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{{
		Dir:           dir,
		CandidateName: "opencode-b.json",
		Candidate:     []byte(`{"x": "candidate"}`),
	}})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	var parsed map[string]string
	if err := json.Unmarshal(merged.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed["x"] != "c" {
		t.Errorf("x = %q, want c.json above the candidate that sits at its name", parsed["x"])
	}
}

// TestBuildLayersOmitsADirectorylessCandidateWithoutASourcePath pins that a
// synthesized candidate with no host path still counts as a merged snippet but
// adds no basename to Sources.
func TestBuildLayersOmitsADirectorylessCandidateWithoutASourcePath(t *testing.T) {
	merged, _, err := BuildLayers("opencode.jsonc", "opencode*.json*", []SnippetLayer{{
		Dir:           "",
		CandidateName: "opencode.jsonc",
		Candidate:     []byte(`{"model": "drop-in"}`),
	}})
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	if !merged.HasSnippets || len(merged.Content) == 0 {
		t.Errorf("BuildLayers = %+v, want the candidate merged as the only snippet", merged)
	}
	if len(merged.Sources) != 0 {
		t.Errorf("sources = %v, want none for a candidate with no source path", merged.Sources)
	}
}
