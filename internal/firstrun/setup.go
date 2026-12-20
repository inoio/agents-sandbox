package firstrun

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// ReopenSetup offers the existing menu independently of the first-run record.
// The seed checks the same destinations again under its write lock.
func (f *Facts) ReopenSetup(paths configpaths.ConfigPaths, hostHome string, rawProvisioning bool) {
	f.reopenSetup = true
	f.rawProvisioning = rawProvisioning
	profile, found := agent.Lookup(f.Agent)
	if !found || len(f.HostFiles) == 0 {
		return
	}
	snippets, err := setupSeedSnippets(*f, profile, paths)
	if err != nil {
		f.seedConflict = err
		return
	}
	policy, strict := strictTransferPolicy(f.Agent, f.StrictTransfer)
	if !strict || len(snippets) == 0 {
		return
	}
	var candidates []*configdecode.TransferDocument
	for _, path := range f.HostFiles {
		if policy.FileSupported(hostRelativePath(hostHome, path)) {
			// The seed reports invalid source files through its transfer diagnostics.
			if document, err := readSetupSnippet(path); err == nil {
				candidates = append(candidates, document)
			}
		}
	}
	f.seedConflict = setupSnippetConflict(policy, snippets, candidates)
}

// setupSeedSnippets checks which existing files a retried seed would join. A
// new primary directory would displace an active legacy config directory.
func setupSeedSnippets(f Facts, profile agent.Agent, paths configpaths.ConfigPaths) ([]string, error) {
	scopes := configpaths.ConfigScopes(paths, f.Slug)
	if err := setupHomeConflict(profile, scopes); err != nil {
		return nil, err
	}
	source, err := reprovision.ResolveConfigSource(profile, scopes)
	if err != nil {
		return nil, fmt.Errorf("cannot check the existing agent configuration: %w", err)
	}
	userDirs, projectDir := reprovision.SourceDirs(source)
	dirs := append([]string(nil), userDirs...)
	if projectDir != "" {
		dirs = append(dirs, projectDir)
	}
	policy, _ := strictTransferPolicy(f.Agent, f.StrictTransfer)
	target, err := filepath.Abs(filepath.Join(paths.UserSlugConfigDir(f.Slug), profile.ConfigDirName()))
	if err != nil {
		return nil, fmt.Errorf("cannot check the host import destination: %w", err)
	}
	var snippets []string
	for _, dir := range dirs {
		found, snippetErr := setupSeedDirectorySnippets(dir, f.Agent, policy, source.Fallback != "", dir == target)
		if snippetErr != nil {
			return nil, snippetErr
		}
		snippets = append(snippets, found...)
	}
	return snippets, nil
}

func setupHomeConflict(profile agent.Agent, scopes []configpaths.ConfigScope) error {
	merger, ok := agent.AsConfigMerger(profile)
	if !ok {
		return nil
	}
	layers, present, err := homeconfig.LoadLayers(configpaths.ScopeDirs(scopes))
	if err != nil || !present {
		return err
	}
	mappings, err := homeconfig.DescribeLayers(layers, reprovision.VMHomeDir, nil)
	if err != nil {
		return err
	}
	main := merger.VMConfigPath(reprovision.VMHomeDir)
	for _, mapping := range mappings {
		target, source := mapping[0], mapping[1]
		if target == main || filepath.Dir(target) == filepath.Dir(main) &&
			slices.Contains(merger.ConfigFileNames(), filepath.Base(target)) {
			return fmt.Errorf("a host import would overlap with the home: mapping for %q from %q", target, source)
		}
	}
	return nil
}

func setupSeedDirectorySnippets(
	dir, agentName string,
	policy transfer.TransferPolicy,
	legacy, destination bool,
) ([]string, error) {
	if destination {
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("a host import cannot use the symlinked agent config directory %q", dir)
		}
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot check the existing agent configuration: %w", err)
	}
	if legacy {
		return nil, fmt.Errorf("a host import would displace the active legacy config directory %q", dir)
	}
	var snippets []string
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(dir, name)
		merges := !entry.IsDir() && agent.MergesSnippetName(agentName, name)
		if policy != nil && policy.UnitMember(name) && (destination || !merges) {
			return nil, fmt.Errorf("a host import would overlap with the existing transfer unit at %q", path)
		}
		if !merges {
			continue
		}
		if policy == nil {
			return nil, fmt.Errorf("a host import would overlap with the existing agent config %q", path)
		}
		snippets = append(snippets, path)
	}
	return snippets, nil
}

// setupSnippetConflict allows independent top-level settings to merge. A
// shared group, including alternative spellings, requires a manual merge.
func setupSnippetConflict(
	policy transfer.TransferPolicy,
	snippets []string,
	candidates []*configdecode.TransferDocument,
) error {
	if len(candidates) == 0 || len(snippets) == 0 {
		return nil
	}
	groups := make(map[string]bool)
	for _, candidate := range candidates {
		for _, member := range candidate.Root.Members {
			groups[setupGroup(policy, member.Key)] = true
		}
	}
	for _, path := range snippets {
		document, err := readSetupSnippet(path)
		if err != nil {
			return fmt.Errorf("cannot check the existing agent config %q", path)
		}
		for _, member := range document.Root.Members {
			if groups[setupGroup(policy, member.Key)] {
				return fmt.Errorf("a host import would overlap with the existing agent config %q", path)
			}
		}
	}
	return nil
}

func setupGroup(policy transfer.TransferPolicy, key string) string {
	for _, pair := range policy.SpellingPairs() {
		if first, _, _ := strings.Cut(pair[0], "."); key == first {
			group, _, _ := strings.Cut(pair[1], ".")
			return group
		}
	}
	switch key {
	case "providers", "agents", "commands":
		return strings.TrimSuffix(key, "s")
	}
	return key
}

func readSetupSnippet(path string) (*configdecode.TransferDocument, error) {
	data, err := projectguard.ReadFile(path, func(path string) ([]byte, error) {
		content, ok := readback.ReadCappedFile(path, readback.MaxHashedBytes)
		if !ok {
			return nil, fs.ErrInvalid
		}
		return content, nil
	})
	if err != nil {
		return nil, err
	}
	format, _ := configdecode.FormatFor(path)
	doc, err := configdecode.ParseTransfer(format, data, readback.MaxHashedBytes)
	if err != nil || doc.Root.Kind != configdecode.TransferObject {
		return nil, fs.ErrInvalid
	}
	return doc, nil
}
