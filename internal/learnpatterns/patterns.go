// Package learnpatterns stores the user-authorized path tier: the key-path
// patterns, per harness, under which the strict config transfer may copy
// settings no reviewed policy row covers.
package learnpatterns

import (
	"errors"
	"fmt"
	"slices"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// settingKey is the config key holding the tier, keyed by harness name.
var settingKey = []string{"learn", "safe-key-patterns"}

// projectScope names the scope a project-layer entry came from.
const projectScope = "project"

// Diagnostic reports a tier entry that authorizes nothing.
type Diagnostic struct {
	// Scope names the config scope of the entry.
	Scope string
	// Entry is the raw pattern, never a config value.
	Entry  string
	Reason string
}

// Set is the compiled tier of one harness.
type Set struct {
	Patterns    []keypattern.Pattern
	Diagnostics []Diagnostic
}

// Load reads agentName's patterns from the generic and per-slug user scopes.
// A project-scope entry is ignored with one diagnostic, since a repository
// must not authorize what is copied out of its user's host config; an entry
// that does not compile is dropped with a diagnostic.
func Load(paths configpaths.ConfigPaths, slug, agentName string) Set {
	var set Set
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		entries, err := scopeEntries(scope.Dir, agentName)
		if err != nil {
			set.Diagnostics = append(set.Diagnostics, Diagnostic{
				Scope: scopeName(scope.Kind), Entry: "", Reason: "the config file could not be read",
			})
			continue
		}
		if scope.Kind == configpaths.ScopeProject {
			if len(entries) > 0 {
				set.Diagnostics = append(set.Diagnostics, Diagnostic{
					Scope: projectScope, Entry: "", Reason: "ignored: only a user config can authorize paths",
				})
			}
			continue // gomutants:disable INVERT_LOOP_CTRL reason="the project scope is the last one ConfigScopes returns"
		}
		for _, entry := range entries {
			pattern, err := keypattern.Compile(entry)
			if err != nil {
				set.Diagnostics = append(set.Diagnostics, Diagnostic{
					Scope: scopeName(scope.Kind), Entry: entry, Reason: err.Error(),
				})
				continue
			}
			set.Patterns = append(set.Patterns, pattern)
		}
	}
	return set
}

// Append adds raw to agentName's patterns in the per-slug user scope, without
// duplicates. Every pattern must compile; otherwise nothing is written and the
// error names the harness key but not the pattern.
func Append(paths configpaths.ConfigPaths, slug, agentName string, raw []string) error {
	keyPath := append(slices.Clone(settingKey), agentName)
	for _, entry := range raw {
		if _, err := keypattern.Compile(entry); err != nil {
			// gomutants:disable-next-line ERRORF_WRAP reason="the compile errors are unexported, so no caller can match them"
			return fmt.Errorf("%s.%s: a pattern is invalid: %w", settingKey[0]+"."+settingKey[1], agentName, err)
		}
	}
	if slug == "" {
		return errors.New("no repository slug: the per-slug user config is unknown")
	}
	dir := paths.UserSlugConfigDir(slug)
	existing, err := scopeEntries(dir, agentName)
	// gomutants:disable-next-line BRANCH_IF reason="the writer refuses the same unreadable file, so the early return only names the failure sooner"
	if err != nil {
		return err
	}
	merged := slices.Clone(existing)
	for _, entry := range raw {
		if !slices.Contains(merged, entry) {
			merged = append(merged, entry)
		}
	}
	// gomutants:disable-next-line BRANCH_IF reason="rewriting an unchanged value leaves the file as written"
	if slices.Equal(merged, existing) {
		return nil
	}
	return viperconfig.WriteSettingAt(dir, keyPath, merged)
}

// scopeEntries reads the raw patterns for agentName from dir's config file;
// none when the file or the key is absent.
func scopeEntries(dir, agentName string) ([]string, error) {
	path, _, found, err := configdecode.FindFile(dir)
	// gomutants:disable-next-line EXPRESSION_REMOVE reason="found is false whenever FindFile fails"
	if err != nil || !found {
		// gomutants:disable-next-line RETURN_ERROR_NIL reason="FindFile fails only when an approved project config is gone: a user scope never fails, and the project scope authorizes nothing either way"
		return nil, err
	}
	values, err := configdecode.DecodeFile(path, "config")
	if err != nil {
		return nil, err
	}
	learn, _ := values[settingKey[0]].(map[string]any)
	tier, _ := learn[settingKey[1]].(map[string]any)
	list, _ := tier[agentName].([]any)
	entries := make([]string, 0, len(list))
	for _, item := range list {
		if entry, ok := item.(string); ok {
			entries = append(entries, entry)
		}
	}
	return entries, nil
}

func scopeName(kind configpaths.ScopeKind) string {
	switch kind {
	case configpaths.ScopeGenericUser:
		return "user"
	case configpaths.ScopePerSlugUser:
		return "repository user"
	case configpaths.ScopeProject:
	}
	return projectScope
}
