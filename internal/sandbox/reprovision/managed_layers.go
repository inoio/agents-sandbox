package reprovision

import (
	"fmt"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/agent"
	config "github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/termio"
)

// ManagedConfigLayers is the resolved layer set for one agent's managed config.
// Layers holds the resolved user scopes lowest precedence first (generic, then
// the per-slug scope when configSlug is set) and the project scope when the
// paths allow it. Only when no snippet exists does it also hold the host drop-in
// fallback, at index 0 as the base, with an empty candidate layer appended above
// it. BuildLayers merges in slice order, so the candidate either substitutes its
// per-slug file or sits above the drop-in base.
type ManagedConfigLayers struct {
	ConfigPath string
	Pattern    string
	Layers     []config.SnippetLayer
	// CandidateAt is the candidate layer's index: the per-slug user layer when a
	// snippet exists, otherwise the appended layer above the drop-in base.
	CandidateAt int
	// DropInAt is 0 when no snippet exists and the host drop-in is the baseline,
	// else -1. Without it BuildLayers would treat every drop-in key as removed.
	DropInAt int
}

// ManagedConfigLayersFor resolves agentName's snippet pattern and config dirs
// through ResolveConfigSource, honouring the passed paths so a project layer
// wrapped with configpaths.WithoutProjectLayer stays out. When no snippet
// exists, a provisioned host drop-in becomes the index-0 base and an empty
// candidate layer is appended above it. provisionHostConfig must be the same
// effective setting the prepare path used: false means the VM never received a
// drop-in, so none is synthesized and DropInAt stays -1.
func ManagedConfigLayersFor(
	paths configpaths.ConfigPaths,
	agentName, configSlug string,
	provisionHostConfig bool,
) (ManagedConfigLayers, error) {
	profile, ok := agent.Lookup(agentName)
	if !ok {
		return ManagedConfigLayers{}, fmt.Errorf("agent %q is not registered", agentName)
	}
	resolved := agent.Resolve(profile)
	if resolved.ConfigMerger == nil {
		return ManagedConfigLayers{}, fmt.Errorf("agent %q has no config merger", agentName)
	}
	pattern := resolved.ConfigMerger.SnippetPattern()
	configPath := resolved.ConfigMerger.VMConfigPath(VMHomeDir)
	source, err := ResolveConfigSource(profile, configpaths.ConfigScopes(paths, configSlug))
	if err != nil {
		return ManagedConfigLayers{}, err
	}
	layers := make([]config.SnippetLayer, 0, len(source.UserDirs)+2)
	for _, dir := range source.UserDirs {
		layers = append(layers, config.SnippetLayer{Dir: dir, CandidateName: "", Candidate: nil, SourcePath: ""})
	}
	if source.ProjectDir != "" {
		layers = append(
			layers,
			config.SnippetLayer{Dir: source.ProjectDir, CandidateName: "", Candidate: nil, SourcePath: ""},
		)
	}
	merged, err := config.BuildMerged(configPath, pattern, orderedSourceDirs(source))
	if err != nil {
		return ManagedConfigLayers{}, fmt.Errorf("merge agent config: %w", err)
	}
	if merged.HasSnippets {
		return ManagedConfigLayers{
			ConfigPath:  configPath,
			Pattern:     pattern,
			Layers:      layers,
			CandidateAt: max(len(source.UserDirs)-1, 0),
			DropInAt:    -1,
		}, nil
	}
	hostHome, err := paths.UserHomeDir()
	if err != nil {
		return ManagedConfigLayers{}, fmt.Errorf("resolve host home: %w", err)
	}
	subject := resolveConfigSubject(resolved, VMHomeDir)
	provisioned, _, err := subject.loadProvisioned(hostHome, termio.DiscardLogger(), provisionHostConfig)
	if err != nil {
		return ManagedConfigLayers{}, err
	}
	dropInFiles := new(ConfigFiles)
	dropInFiles.MergedPath = configPath
	dropInFiles.Provisioned = provisioned
	dropInAt := -1
	if dropInPath, dropIn := dropInFiles.ProvisionedMainConfig(); dropInPath != "" && len(dropIn) > 0 {
		// Both Dir and SourcePath stay empty: the drop-in is synthesized, not
		// read from a snippet directory, and only its VM path is known here.
		// BuildLayers therefore omits it from Sources rather than reporting a
		// bare basename; its content still merges as the baseline.
		layers = append([]config.SnippetLayer{{
			Dir:           "",
			CandidateName: filepath.Base(dropInPath),
			Candidate:     dropIn,
			SourcePath:    "",
		}}, layers...)
		dropInAt = 0
	}
	candidateAt := len(layers)
	layers = append(layers, config.SnippetLayer{Dir: "", CandidateName: "", Candidate: nil, SourcePath: ""})
	return ManagedConfigLayers{
		ConfigPath:  configPath,
		Pattern:     pattern,
		Layers:      layers,
		CandidateAt: candidateAt,
		DropInAt:    dropInAt,
	}, nil
}
