package reprovision

import (
	"path/filepath"
	"slices"
	"testing"

	config "github.com/inoio/agents-sandbox/internal/configmerge"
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

	layers, err := ManagedConfigLayersFor(paths, "opencode", "widget-bbb", true)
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
		true,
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

	layers, err := ManagedConfigLayersFor(paths, "opencode", "", true)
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
	if dropInLayer.SourcePath != "" {
		t.Errorf("drop-in SourcePath = %q, want it omitted (only the VM path is known)", dropInLayer.SourcePath)
	}
	merged, _, err := config.BuildLayers(layers.ConfigPath, layers.Pattern, layers.Layers)
	if err != nil {
		t.Fatalf("BuildLayers: %v", err)
	}
	if !merged.HasSnippets || len(merged.Content) == 0 {
		t.Errorf("BuildLayers = %+v, want the drop-in merged as the baseline", merged)
	}
	if slices.Contains(merged.Sources, "opencode.jsonc") {
		t.Errorf("sources = %v, want no bare basename for the drop-in", merged.Sources)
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

// TestManagedConfigLayersForSkipsTheDropInWhenProvisioningIsOff pins that a run
// whose prepare path did not provision host config gets no synthesized drop-in,
// even when the host copy exists on disk.
func TestManagedConfigLayersForSkipsTheDropInWhenProvisioningIsOff(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := configpathstest.CreateDir(filepath.Join(home, ".config", "opencode"))
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", `{"model": "drop-in"}`)

	layers, err := ManagedConfigLayersFor(paths, "opencode", "", false)
	if err != nil {
		t.Fatalf("ManagedConfigLayersFor: %v", err)
	}
	if layers.DropInAt != -1 {
		t.Errorf("DropInAt = %d, want -1 when provisioning is off", layers.DropInAt)
	}
	for index, layer := range layers.Layers {
		if layer.CandidateName != "" {
			t.Errorf("layer %d = %+v, want no synthesized drop-in layer", index, layer)
		}
	}
	if layers.CandidateAt != len(layers.Layers)-1 {
		t.Errorf("CandidateAt = %d, want the appended candidate above every layer", layers.CandidateAt)
	}
}

// TestProvisionedMainConfigReturnsTheLauncherContent pins that the exported
// launcher content is what provisioning writes: the merged snippets, or the
// host drop-in fallback, with the VM path it belongs at, and that a document
// decoding to zero keys is no content.
func TestProvisionedMainConfigReturnsTheLauncherContent(t *testing.T) {
	merged := &ConfigFiles{HasSnippets: true, Merged: []byte(`{"model":"merged"}`), MergedPath: codexMainConfig}
	path, content := merged.ProvisionedMainConfig()
	if path != codexMainConfig || string(content) != `{"model":"merged"}` {
		t.Errorf("merged ProvisionedMainConfig = (%q, %q), want (%q, %q)",
			path, content, codexMainConfig, `{"model":"merged"}`)
	}

	dropIn := &ConfigFiles{
		MergedPath:  codexMainConfig,
		Provisioned: map[string][]byte{codexMainConfig: []byte(`{"model":"drop-in"}`)},
	}
	path, content = dropIn.ProvisionedMainConfig()
	if path != codexMainConfig || string(content) != `{"model":"drop-in"}` {
		t.Errorf("drop-in ProvisionedMainConfig = (%q, %q), want (%q, %q)",
			path, content, codexMainConfig, `{"model":"drop-in"}`)
	}

	for name, files := range map[string]*ConfigFiles{
		"keyless merged snippets": {
			HasSnippets: true,
			Merged:      []byte("{}\n"),
			MergedPath:  opencodeMergedPath,
		},
		"keyless drop-in": {
			MergedPath:  opencodeMergedPath,
			Provisioned: map[string][]byte{opencodeMergedPath: []byte("{}\n")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			path, content := files.ProvisionedMainConfig()
			if path != opencodeMergedPath || len(content) != 0 {
				t.Errorf("ProvisionedMainConfig = (%q, %q), want (%q, no content)",
					path, content, opencodeMergedPath)
			}
		})
	}

	path, content = (&ConfigFiles{}).ProvisionedMainConfig()
	if path != "" || len(content) != 0 {
		t.Errorf("empty ProvisionedMainConfig = (%q, %q), want no path and no content", path, content)
	}
}

// TestManagedConfigLayersForSkipsTheKeylessDropIn pins that the drop-in layer
// uses the same content ProvisionedMainConfig returns: a host file decoding to
// zero keys is no layer, so the proposal is not measured against it.
func TestManagedConfigLayersForSkipsTheKeylessDropIn(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	home, err := paths.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	hostConfigDir := configpathstest.CreateDir(filepath.Join(home, ".config", "opencode"))
	testutil.WriteFile(t, hostConfigDir, "opencode.jsonc", "{}\n")

	layers, err := ManagedConfigLayersFor(paths, "opencode", "", true)
	if err != nil {
		t.Fatalf("ManagedConfigLayersFor: %v", err)
	}
	if layers.DropInAt != -1 {
		t.Errorf("DropInAt = %d, want -1 for a keyless drop-in", layers.DropInAt)
	}
	for index, layer := range layers.Layers {
		if layer.CandidateName == "opencode.jsonc" {
			t.Errorf("layer %d = %+v, want no synthesized drop-in layer", index, layer)
		}
	}
}
