package configmerge

import (
	"encoding/json"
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
