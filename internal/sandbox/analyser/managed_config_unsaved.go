package analyser

import (
	"errors"
	"path"
	"path/filepath"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// seedOnlyPolicy returns the agent's policy when the strict transfer copies its
// config into the sandbox and writes none of it back.
func seedOnlyPolicy(agentName string, strictTransfer bool) (transfer.TransferPolicy, bool) {
	policy, reviewed := transfer.PolicyFor(agentName)
	_, writesBack := transfer.WriteBackPolicyFor(agentName)
	return policy, strictTransfer && reviewed && !writesBack
}

// reportUnsaved says, for each config file the session touched that holds other
// settings than the launcher's, that they are not saved and where to set them.
func (f ManagedConfigFacts) reportUnsaved(policy transfer.TransferPolicy) {
	for _, configPath := range f.ReadBack.ConfigPaths {
		if !f.changed(configPath) || !policy.FileSupported(configPath) || f.launcherProvides(policy, configPath) {
			continue
		}
		name := path.Base(configPath)
		f.warnf("Not saved: `%s` holds other settings than your agents-sandbox config gives it. "+
			"The next run resets the ones that config holds. For a setting in every project, edit `%s`; "+
			"a setting `%s` already holds must be changed there.",
			configPath,
			f.scopeFile(configpaths.ScopeGenericUser, f.Paths.UserConfigDir(), name),
			f.scopeFile(configpaths.ScopePerSlugUser, f.Paths.UserSlugConfigDir(f.Slug), name))
	}
}

func (f ManagedConfigFacts) scopeFile(kind configpaths.ScopeKind, dir, name string) string {
	scope := configpaths.ConfigScope{Kind: kind, Dir: dir}
	return filepath.Join(scope.AgentConfigDir(f.Agent), name)
}

// launcherProvides reports whether the session's configPath holds the settings
// the launcher's snippets give it, the harness's own state aside.
func (f ManagedConfigFacts) launcherProvides(policy transfer.TransferPolicy, configPath string) bool {
	content, read := readback.ReadHomeFile(f.Home, configPath, readback.MaxHashedBytes)
	if !read {
		return false
	}
	profile, _ := agent.Lookup(f.Agent) // a policy names a known agent
	source, sourceErr := reprovision.ResolveConfigSource(profile, configpaths.ConfigScopes(f.Paths, f.Slug))
	dirs := source.UserDirs
	if source.ProjectDir != "" {
		dirs = append(dirs, source.ProjectDir)
	}
	name := path.Base(configPath)
	merged, err := configmerge.BuildMergedWithout(name, agent.Resolve(profile).ConfigMerger.SnippetPattern(), dirs, "")
	format, _ := configdecode.FormatFor(name) // a policy supports only formats it reads
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="neither the scopes of the test paths nor a re-encode of decoded snippets can fail; the skipped snippet is tested"
	return errors.Join(sourceErr, err) == nil && len(merged.Skipped) == 0 &&
		transfer.SameSettings(policy, format, content, merged.Content)
}
