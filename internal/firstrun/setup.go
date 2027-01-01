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
	f.seedConflict = f.checkSetupSeed(paths, hostHome)
	f.instructionConflict = f.checkSetupInstructions(paths)
}

func (f Facts) checkSetupInstructions(paths configpaths.ConfigPaths) error {
	if len(f.InstructionFiles) == 0 {
		return nil
	}
	profile, found := agent.Lookup(f.Agent)
	if !found {
		return fmt.Errorf("firstrun: unknown agent %q", f.Agent)
	}
	return setupInstructionConflict(profile, configpaths.ConfigScopes(paths, f.Slug))
}

// setupInstructionConflict reports why a reopened setup must not copy
// instruction files: their directory is a link that leads elsewhere, or
// creating it would displace an active legacy config directory.
func setupInstructionConflict(profile agent.Agent, scopes []configpaths.ConfigScope) error {
	source, err := reprovision.ResolveConfigSource(profile, scopes)
	if err != nil {
		return fmt.Errorf("cannot check the existing agent configuration: %w", err)
	}
	for _, scope := range scopes {
		if scope.Kind == configpaths.ScopePerSlugUser {
			if err := symlinkedDestination(profile, scope); err != nil {
				return err
			}
		}
		if source.Fallback == "" {
			continue
		}
		legacy := scope.AgentConfigDir(source.Fallback)
		if _, err := os.Stat(legacy); err == nil {
			return displacedLegacyDirectory(legacy)
		}
	}
	return nil
}

func symlinkedDestination(profile agent.Agent, scope configpaths.ConfigScope) error {
	target := scope.AgentConfigDir(profile.ConfigDirName())
	if hasSymlinkedPath(scope.Dir, profile.ConfigDirName()) {
		return fmt.Errorf("a host import cannot use the symlinked agent config directory %q", target)
	}
	return nil
}

func symlinkAt(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func displacedLegacyDirectory(dir string) error {
	return fmt.Errorf("a host import would displace the active legacy config directory %q", dir)
}

// managedInstructionCopy reports a destination whose path passes through a
// symlink, else an existing managed copy in any scope.
func managedInstructionCopy(
	targetDir string, dirNames []string, scopes []configpaths.ConfigScope,
) func(string) instructionDestination {
	return func(unitName string) instructionDestination {
		targetPath := filepath.Join(targetDir, unitName)
		targetRelativePath := filepath.Join(filepath.Base(targetDir), unitName)
		if hasSymlinkedPath(filepath.Dir(targetDir), targetRelativePath) {
			return instructionDestination{path: targetPath, symlinked: true}
		}
		for _, scope := range scopes {
			for _, dirName := range dirNames {
				path := filepath.Join(scope.Dir, dirName, unitName)
				if _, err := os.Lstat(path); err == nil {
					return instructionDestination{path: path, symlinked: false}
				}
			}
		}
		return instructionDestination{}
	}
}

// hasSymlinkedPath reports whether root or any component from root through
// root/name is a symlink.
func hasSymlinkedPath(root, name string) bool {
	if !filepath.IsLocal(name) {
		return true
	}
	if symlinkAt(root) {
		return true
	}
	current := root
	for component := range strings.SplitSeq(filepath.Clean(name), string(filepath.Separator)) {
		current = filepath.Join(current, component)
		if symlinkAt(current) {
			return true
		}
	}
	return false
}

func (f Facts) checkSetupSeed(paths configpaths.ConfigPaths, hostHome string) error {
	if len(f.HostFiles) == 0 {
		return nil
	}
	profile, found := agent.Lookup(f.Agent)
	if !found {
		return fmt.Errorf("firstrun: unknown agent %q", f.Agent)
	}
	policy, _ := strictTransferPolicy(f.Agent, f.StrictTransfer)
	snippets, err := setupSeedSnippets(profile, configpaths.ConfigScopes(paths, f.Slug), policy)
	if err != nil {
		return err
	}
	// Only the strict seed can coexist with other snippets. Without them
	// there is no need to read the host candidates again before the seed.
	if snippets == nil {
		return nil
	}
	var candidates []*configdecode.TransferDocument
	for _, path := range f.HostFiles {
		if f.Agent == claudeCodeName && isClaudeStatePath(hostRelativePath(hostHome, path)) {
			if document := setupClaudeMCPDocument(path, paths.WorkspaceRoot()); document != nil {
				transfer.RemoveUntransferred(policy, document)
				candidates = append(candidates, document)
			}
			continue
		}
		if policy.FileSupported(hostRelativePath(hostHome, path)) {
			// The seed reports invalid source files through its transfer diagnostics.
			if document, err := readSetupSnippet(path); err == nil {
				transfer.RemoveUntransferred(policy, document)
				candidates = append(candidates, document)
			}
		}
	}
	return setupSnippetConflict(policy, snippets, candidates)
}

// setupSeedSnippets checks which existing files a retried seed would join. A
// new primary directory would displace an active legacy config directory.
func setupSeedSnippets(
	profile agent.Agent,
	scopes []configpaths.ConfigScope,
	policy transfer.TransferPolicy,
) ([]string, error) {
	if err := setupHomeConflict(profile, scopes); err != nil {
		return nil, err
	}
	source, err := reprovision.ResolveConfigSource(profile, scopes)
	if err != nil {
		return nil, fmt.Errorf("cannot check the existing agent configuration: %w", err)
	}
	dirName := profile.ConfigDirName()
	if source.Fallback != "" {
		dirName = source.Fallback
	}
	var snippets []string
	for _, scope := range scopes {
		destination := scope.Kind == configpaths.ScopePerSlugUser
		if destination {
			if err := symlinkedDestination(profile, scope); err != nil {
				return nil, err
			}
		}
		dir := scope.AgentConfigDir(dirName)
		found, snippetErr := setupSeedDirectorySnippets(dir, profile.Name(), policy, source.Fallback != "", destination)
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
	layers, _, err := homeconfig.LoadLayers(configpaths.ScopeDirs(scopes))
	if err != nil {
		return err
	}
	mappings, err := homeconfig.DescribeLayers(layers, reprovision.VMHomeDir, nil)
	if err != nil {
		return err
	}
	main := merger.VMConfigPath(reprovision.VMHomeDir)
	configDir := filepath.Dir(main)
	configNames := append(slices.Clone(merger.ConfigFileNames()), filepath.Base(main))
	// A member the import never copies cannot overlap with a mapping.
	if hostOnly, ok := agent.AsHostOnlyConfigFilesProvider(profile); ok {
		// gomutants:disable-next-line STATEMENT_REMOVE reason="DeleteFunc shifts in place and zeroes the tail, so a discarded result holds the same names"
		configNames = slices.DeleteFunc(configNames, func(name string) bool {
			return slices.Contains(hostOnly.HostOnlyConfigFiles(), name)
		})
	}
	for _, mapping := range mappings {
		target, source := mapping[0], mapping[1]
		if filepath.Dir(target) == configDir && slices.Contains(configNames, filepath.Base(target)) {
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
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot check the existing agent configuration: %w", err)
	}
	if legacy {
		return nil, displacedLegacyDirectory(dir)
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
	if len(candidates) == 0 {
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

// setupClaudeMCPDocument parses the projected MCP document without reading the
// rest of the host state file.
func setupClaudeMCPDocument(hostPath, projectRoot string) *configdecode.TransferDocument {
	content, ok := claudeMCPProjectionForMember(hostPath, projectRoot)
	if !ok {
		return nil
	}
	return parseClaudeMCPDocument(content)
}

func parseClaudeMCPDocument(content []byte) *configdecode.TransferDocument {
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, content, readback.MaxHashedBytes)
	if err != nil || document.Root.Kind != configdecode.TransferObject {
		return nil
	}
	return document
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
	if err != nil {
		return nil, err
	}
	if doc.Root.Kind != configdecode.TransferObject {
		return nil, fs.ErrInvalid
	}
	return doc, nil
}
