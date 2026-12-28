package reprovision

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configmerge"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// ManagedSnippetPreview describes the effective snippet merge and any config
// sibling that provisioning could put next to it.
type ManagedSnippetPreview struct {
	Merged  []byte
	Sources []string
	Skipped []configmerge.SkippedSnippet
	Sibling string // basename of a potential sibling, or empty
}

// PreviewManagedSnippet merges the proposed snippet in provisioning order and
// checks only the known config siblings. Host drop-ins are considered even
// when the current run omits them. The file contents are irrelevant to that
// check; an existing source may become readable by the next run.
func PreviewManagedSnippet(
	a agent.Resolved, scopes []configpaths.ConfigScope, hostHome, file string, content []byte,
) (ManagedSnippetPreview, error) {
	source, err := ResolveConfigSource(a.Profile, scopes)
	if err != nil {
		return ManagedSnippetPreview{}, err
	}
	subject := resolveConfigSubject(a, VMHomeDir)
	merged, err := subject.buildMergedConfig(source, map[string][]byte{file: content})
	if err != nil {
		return ManagedSnippetPreview{}, err
	}
	sibling, err := subject.potentialConfigSibling(configpaths.ScopeDirs(scopes), hostHome)
	if err != nil {
		return ManagedSnippetPreview{}, err
	}
	return ManagedSnippetPreview{
		Merged:  merged.content,
		Sources: merged.sources,
		Skipped: merged.skipped,
		Sibling: sibling,
	}, nil
}

// DeclaresHomeFile reports whether a home: entry targets one of the
// home-relative files, whether or not its source exists.
func DeclaresHomeFile(a agent.Resolved, scopes []configpaths.ConfigScope, files []string) (bool, error) {
	targets, err := resolveConfigSubject(a, VMHomeDir).declaredHomeTargets(configpaths.ScopeDirs(scopes))
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(targets, func(target [2]string) bool {
		return slices.ContainsFunc(files, func(file string) bool { return target[0] == filepath.Join(VMHomeDir, file) })
	}), nil
}

// declaredHomeTargets returns the (VM target, host source) pairs of the home:
// entries, independent of whether the sources exist.
func (s configSubject) declaredHomeTargets(scopeDirs []string) ([][2]string, error) {
	reserved, err := reservedHomeTargets(s.vmConfigPath, s.vmHome)
	if err != nil {
		return nil, err
	}
	layers, _, err := homeconfig.LoadLayers(scopeDirs)
	if err != nil {
		return nil, err
	}
	return homeconfig.DescribeLayers(layers, s.vmHome, reserved)
}

// potentialConfigSibling checks home definitions and drop-in rules, the two
// sources that can supply a sibling. The mirror excludes top-level config-family
// names, and a hook's contents do not affect its file's provisioning target.
func (s configSubject) potentialConfigSibling(scopeDirs []string, hostHome string) (string, error) {
	homeTargets, err := s.declaredHomeTargets(scopeDirs)
	if err != nil {
		return "", err
	}
	siblings := withoutPath(configFileFamilyPaths(s.vmConfigPath, s.familyNames), s.vmConfigPath)
	for _, sibling := range siblings {
		for _, target := range homeTargets {
			if target[0] == sibling {
				// The proposed write itself can create a missing source.
				return filepath.Base(sibling), nil
			}
		}
		for _, rule := range s.provisionRules {
			if present, err := s.potentialDropIn(rule, sibling, hostHome); present || err != nil {
				return filepath.Base(sibling), err
			}
		}
	}
	return "", nil
}

func (s configSubject) potentialDropIn(rule agent.ProvisionRule, sibling, hostHome string) (bool, error) {
	relative, err := filepath.Rel(filepath.Join(s.vmHome, rule.Dir), sibling)
	if err != nil {
		return false, err
	}
	if rule.Dir == "" || !filepath.IsLocal(relative) ||
		!agent.SelectProvisionRule(rule, relative, false) {
		return false, nil
	}
	root := filepath.Join(hostHome, rule.Dir)
	// The real drop-in walk prunes excluded directories and never descends
	// through a symlink directory entry, including its root.
	for parent := filepath.Dir(relative); ; parent = filepath.Dir(parent) {
		if parent != "." && !agent.SelectProvisionRule(rule, parent, true) {
			return false, nil
		}
		info, statErr := os.Lstat(filepath.Join(root, parent))
		if errors.Is(statErr, fs.ErrNotExist) {
			return false, projectguard.Missing(filepath.Join(root, relative))
		}
		if statErr != nil || !info.IsDir() {
			return false, statErr
		}
		if parent == "." {
			break
		}
	}
	path := filepath.Join(root, relative)
	// An existing symlink is a potential sibling even if its target is absent.
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, projectguard.Missing(path)
	}
	return err == nil && !info.IsDir(), err
}
