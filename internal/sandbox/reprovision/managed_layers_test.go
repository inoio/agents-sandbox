package reprovision

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestManagedConfigLayersForResolvesTheUserAndProjectLayers pins the resolved
// layer order: the generic user dir, the per-slug user dir, then the project
// dir, with the per-slug layer named as the candidate's slot.
func TestManagedConfigLayersForResolvesTheUserAndProjectLayers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	genericDir := configpathstest.CreateDir(filepath.Join(paths.UserConfigDir(), "opencode"))
	perSlugDir := configpathstest.CreateDir(filepath.Join(paths.UserSlugConfigDir("widget-bbb"), "opencode"))
	projectDir := configpathstest.CreateDir(filepath.Join(paths.ProjectConfigDir(), "opencode"))
	testutil.WriteFile(t, genericDir, "opencode-a.json", `{"a": 1}`)
	testutil.WriteFile(t, perSlugDir, "opencode-b.json", `{"b": 2}`)
	testutil.WriteFile(t, projectDir, "opencode-c.json", `{"c": 3}`)

	layers, err := ManagedConfigLayersFor(paths, "opencode", "widget-bbb")
	if err != nil {
		t.Fatalf("ManagedConfigLayersFor: %v", err)
	}
	if layers.Pattern != "opencode*.json*" {
		t.Errorf("Pattern = %q, want opencode*.json*", layers.Pattern)
	}
	if want := filepath.Join(VMHomeDir, ".config", "opencode", "opencode.jsonc"); layers.ConfigPath != want {
		t.Errorf("ConfigPath = %q, want %q", layers.ConfigPath, want)
	}
	gotDirs := make([]string, len(layers.Layers))
	for index, layer := range layers.Layers {
		gotDirs[index] = layer.Dir
	}
	wantDirs := []string{genericDir, perSlugDir, projectDir}
	if !slices.Equal(gotDirs, wantDirs) {
		t.Errorf("layer dirs = %v, want %v", gotDirs, wantDirs)
	}
	if layers.CandidateAt != 1 {
		t.Errorf("CandidateAt = %d, want the per-slug layer 1", layers.CandidateAt)
	}
	if layers.DropInAt != -1 {
		t.Errorf("DropInAt = %d, want -1 with snippets present", layers.DropInAt)
	}
}

// TestManagedConfigLayersForOmitsTheProjectLayer pins that the project layer is
// absent when the paths were wrapped to exclude it.
func TestManagedConfigLayersForOmitsTheProjectLayer(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	genericDir := configpathstest.CreateDir(filepath.Join(paths.UserConfigDir(), "opencode"))
	perSlugDir := configpathstest.CreateDir(filepath.Join(paths.UserSlugConfigDir("widget-bbb"), "opencode"))
	testutil.WriteFile(t, genericDir, "opencode-a.json", `{"a": 1}`)
	testutil.WriteFile(t, perSlugDir, "opencode-b.json", `{"b": 2}`)

	layers, err := ManagedConfigLayersFor(
		configpaths.WithoutProjectLayer(paths),
		"opencode",
		"widget-bbb",
	)
	if err != nil {
		t.Fatalf("ManagedConfigLayersFor: %v", err)
	}
	gotDirs := make([]string, len(layers.Layers))
	for index, layer := range layers.Layers {
		gotDirs[index] = layer.Dir
	}
	wantDirs := []string{genericDir, perSlugDir}
	if !slices.Equal(gotDirs, wantDirs) {
		t.Errorf("layer dirs = %v, want %v", gotDirs, wantDirs)
	}
}

// TestManagedConfigLayersForUsesTheDropInFallback pins that with no snippet the
// provisioned host drop-in becomes a synthetic layer and the baseline both, so
// the proposed effect is not measured against an empty config.
func TestManagedConfigLayersForUsesTheDropInFallback(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := configpathstest.CreateDir(filepath.Join(home, ".config", "opencode"))
	dropIn := []byte(`{"model": "drop-in"}`)
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", string(dropIn))

	layers, err := ManagedConfigLayersFor(paths, "opencode", "")
	if err != nil {
		t.Fatalf("ManagedConfigLayersFor: %v", err)
	}
	if layers.DropInAt != 0 {
		t.Fatalf("DropInAt = %d, want the index-0 drop-in base", layers.DropInAt)
	}
	dropInLayer := layers.Layers[layers.DropInAt]
	if dropInLayer.CandidateName != "opencode.jsonc" {
		t.Errorf("drop-in CandidateName = %q, want opencode.jsonc", dropInLayer.CandidateName)
	}
	if string(dropInLayer.Candidate) != string(dropIn) {
		t.Errorf("drop-in Candidate = %q, want %q", dropInLayer.Candidate, dropIn)
	}
	if layers.CandidateAt != len(layers.Layers)-1 {
		t.Errorf("CandidateAt = %d, want the appended layer above the base", layers.CandidateAt)
	}
	if layers.CandidateAt <= layers.DropInAt {
		t.Errorf("CandidateAt = %d, want above DropInAt %d", layers.CandidateAt, layers.DropInAt)
	}
	candidateLayer := layers.Layers[layers.CandidateAt]
	if candidateLayer.CandidateName != "" || candidateLayer.Candidate != nil {
		t.Errorf("candidate layer = %+v, want an empty slot for the proposal", candidateLayer)
	}
}

// TestProvisionedMainConfigReturnsTheLauncherContent pins that the exported
// launcher content is the merged snippets, or the host drop-in fallback, with
// the VM path it belongs at.
func TestProvisionedMainConfigReturnsTheLauncherContent(t *testing.T) {
	merged := &ConfigFiles{HasSnippets: true, Merged: []byte("merged"), MergedPath: codexMainConfig}
	path, content := merged.ProvisionedMainConfig()
	if path != codexMainConfig || string(content) != "merged" {
		t.Errorf("merged ProvisionedMainConfig = (%q, %q), want (%q, %q)", path, content, codexMainConfig, "merged")
	}

	dropIn := &ConfigFiles{
		MergedPath:  codexMainConfig,
		Provisioned: map[string][]byte{codexMainConfig: []byte("drop-in")},
	}
	path, content = dropIn.ProvisionedMainConfig()
	if path != codexMainConfig || string(content) != "drop-in" {
		t.Errorf("drop-in ProvisionedMainConfig = (%q, %q), want (%q, %q)", path, content, codexMainConfig, "drop-in")
	}

	path, content = (&ConfigFiles{}).ProvisionedMainConfig()
	if path != "" || len(content) != 0 {
		t.Errorf("empty ProvisionedMainConfig = (%q, %q), want no path and no content", path, content)
	}
}
