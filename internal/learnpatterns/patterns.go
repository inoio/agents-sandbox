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
	// Key is the config key the diagnostic is about: the harness's tier key,
	// or the parent key whose shape is wrong.
	Key string
	// Entry is the raw pattern that does not compile, never a config value;
	// empty for a diagnostic about the key itself.
	Entry  string
	Reason string
}

// shapeError reports a tier key whose value has the wrong shape. It names the
// key, never the value.
type shapeError struct {
	entry  string
	reason string
}

func (e shapeError) Error() string { return e.entry + " " + e.reason }

// Set is the compiled tier of one harness.
type Set struct {
	Patterns    []keypattern.Pattern
	Diagnostics []Diagnostic
}

// Load reads agentName's patterns from the generic and per-slug user scopes.
// A project-scope entry is ignored with one diagnostic, since a repository
// must not authorize what is copied out of its user's host config; an entry
// that does not compile, and a tier key of the wrong shape, are dropped with a
// diagnostic.
func Load(paths configpaths.ConfigPaths, slug, agentName string) Set {
	var set Set
	tierKey := settingKey[0] + "." + settingKey[1] + "." + agentName
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		entries, err := scopeEntries(scope.Dir, agentName)
		if shape, ok := errors.AsType[shapeError](err); ok {
			set.Diagnostics = append(set.Diagnostics, Diagnostic{
				Scope: scopeName(scope.Kind), Key: shape.entry, Entry: "", Reason: shape.reason,
			})
			continue
		}
		if err != nil {
			set.Diagnostics = append(set.Diagnostics, Diagnostic{
				Scope: scopeName(scope.Kind), Key: tierKey, Entry: "", Reason: "the config file could not be read",
			})
			continue
		}
		if scope.Kind == configpaths.ScopeProject {
			if len(entries) > 0 {
				set.Diagnostics = append(set.Diagnostics, Diagnostic{
					Scope: projectScope, Key: tierKey, Entry: "",
					Reason: "ignored: only a user config can authorize paths",
				})
			}
			continue // gomutants:disable INVERT_LOOP_CTRL reason="the project scope is the last one ConfigScopes returns"
		}
		for _, entry := range entries {
			pattern, err := keypattern.Compile(entry)
			if err != nil {
				set.Diagnostics = append(set.Diagnostics, Diagnostic{
					Scope: scopeName(scope.Kind), Key: tierKey, Entry: entry, Reason: err.Error(),
				})
				continue
			}
			set.Patterns = append(set.Patterns, pattern)
		}
	}
	return set
}

// Append adds raw to agentName's patterns in the per-slug user scope, without
// duplicates. Every pattern must compile and the existing tier must have its
// shape; otherwise nothing is written and the error names the key but not the
// pattern.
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
	return viperconfig.WriteSettingAtForTarget(paths, slug, dir, keyPath, merged)
}

// scopeEntries reads the raw patterns for agentName from dir's config file;
// none when the file or the key is absent, or the key is left empty.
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
	learn, err := mappingAt(values, settingKey[0], settingKey[0])
	if err != nil {
		return nil, err
	}
	tierKey := settingKey[0] + "." + settingKey[1]
	tier, err := mappingAt(learn, settingKey[1], tierKey)
	if err != nil {
		return nil, err
	}
	value := tier[agentName]
	if value == nil {
		return nil, nil
	}
	notAList := shapeError{entry: tierKey + "." + agentName, reason: "is not a list of strings"}
	list, ok := value.([]any)
	if !ok {
		return nil, notAList
	}
	entries := make([]string, 0, len(list))
	for _, item := range list {
		entry, ok := item.(string)
		if !ok {
			return nil, notAList
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// mappingAt returns the mapping under key in values: a nil one, which reads as
// empty, when the key is absent or left empty, a shapeError naming entry when
// its value is not a mapping.
func mappingAt(values map[string]any, key, entry string) (map[string]any, error) {
	value := values[key]
	mapping, ok := value.(map[string]any)
	if value != nil && !ok {
		return nil, shapeError{entry: entry, reason: "is not a mapping"}
	}
	return mapping, nil
}

func scopeName(kind configpaths.ScopeKind) string {
	switch kind {
	case configpaths.ScopeGenericUser:
		return "user"
	case configpaths.ScopePerSlugUser:
		return "repository user"
	case configpaths.ScopeGroup:
		return "group"
	case configpaths.ScopeProject:
	}
	return projectScope
}
