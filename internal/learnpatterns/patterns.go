// Package learnpatterns loads and appends the user-authorized path tier:
// learn.safe-key-patterns.<harness>, a list of key-path patterns that authorizes
// unknown transfer paths in the generic-user and per-slug-user config scopes.
//
// The project layer is never an authority for this key. It is ignored even when
// approved and reported as shadowed, because a project declaration would ship
// with the checkout rather than stay a user-layer fact. Validation therefore
// happens per scope here, never on the merged config: a merged config cannot
// tell an ignored project entry from a user entry.
package learnpatterns

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

const (
	scopeNameGenericUser = "generic user"
	scopeNamePerSlugUser = "per-slug user"
	scopeNameProject     = "project"

	reasonInvalidPattern = "invalid pattern"
	reasonProjectIgnored = "project config layer is ignored"
	reasonUnreadable     = "config could not be read"
	reasonMalformedEntry = "safe-key-patterns entry is not a list of strings"
	reasonMalformedShape = "declaration is not a mapping"

	keyLearn           = "learn"
	keySafeKeyPatterns = "safe-key-patterns"

	// keyPathLearn and keyPathSafeKeyPatterns name a declaration in a
	// diagnostic: config key names only, never a config value.
	keyPathLearn           = keyLearn
	keyPathSafeKeyPatterns = keyPathLearn + "." + keySafeKeyPatterns
)

// Diagnostic reports one entry Load dropped, or one declaration it could not
// read. Scope names the config layer ("generic user", "per-slug user", or
// "project"); Entry is either the raw pattern (or patterns, for the single
// project-layer report), or the config key path whose shape is malformed. It is
// never a config value.
type Diagnostic struct {
	Scope  string
	Entry  string
	Reason string
}

// Set is the tier Load resolved: the compiled user patterns and one diagnostic
// per dropped entry.
type Set struct {
	Patterns    []keypattern.Pattern
	Diagnostics []Diagnostic
}

// Load resolves the tier for agentName from the generic-user and per-slug-user
// scopes; a project-layer entry is ignored with one diagnostic. It never fails:
// an invalid user pattern, a malformed entry, or an unreadable scope is dropped
// with a diagnostic. An invalid pattern never authorizes a path, and a
// projectguard.ErrNotApproved on the project layer is a shadowed-project
// diagnostic rather than an error.
func Load(paths configpaths.ConfigPaths, slug, agentName string) Set {
	var set Set
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		values, err := readScope(scope)
		if err != nil {
			set.Diagnostics = append(set.Diagnostics, scopeDiagnostic(scope))
			continue
		}
		if values == nil {
			continue
		}
		entries := agentEntry(values, agentName)
		if !entries.present {
			if entries.malformedPath != "" {
				set.Diagnostics = append(set.Diagnostics, Diagnostic{
					Scope:  scopeName(scope.Kind),
					Entry:  entries.malformedPath,
					Reason: reasonMalformedShape,
				})
			}
			continue
		}
		if scope.Kind == configpaths.ScopeProject {
			set.Diagnostics = append(set.Diagnostics, Diagnostic{
				Scope:  scopeNameProject,
				Entry:  strings.Join(entries.patterns, ", "),
				Reason: reasonProjectIgnored,
			})
			continue
		}
		if !entries.wellFormed {
			set.Diagnostics = append(set.Diagnostics, Diagnostic{
				Scope:  scopeName(scope.Kind),
				Entry:  "",
				Reason: reasonMalformedEntry,
			})
			continue
		}
		for _, raw := range entries.patterns {
			pattern, compileErr := keypattern.Compile(raw)
			if compileErr != nil {
				set.Diagnostics = append(set.Diagnostics, Diagnostic{
					Scope:  scopeName(scope.Kind),
					Entry:  raw,
					Reason: reasonInvalidPattern + ": " + compileErr.Error(),
				})
				continue
			}
			set.Patterns = append(set.Patterns, pattern)
		}
	}
	return set
}

// Append adds raw patterns to learn.safe-key-patterns.<agentName> in the
// per-slug user config, leaving an existing entry out when it compiles to a
// pattern already present. Every pattern is compiled before anything is read or
// written, so an uncompilable entry writes nothing and its error names only the
// harness key, never the raw pattern.
//
// Append matches key spellings as Load does, so a `Learn:` /
// `Safe-Key-Patterns:` / `<Agent>:` declared by hand is updated in place rather
// than shadowed by a second, differently-cased key.
//
// The write is YAML-only. When the per-slug scope holds a config file that is
// not YAML (config.json, config.jsonc, or config.json5), Append refuses before
// writing with an error naming the file and format and pointing at that scope's
// config.yaml, which Load also reads.
func Append(paths configpaths.ConfigPaths, slug, agentName string, raw []string) error {
	compiled := make([]string, 0, len(raw))
	for _, candidate := range raw {
		pattern, err := keypattern.Compile(candidate)
		if err != nil {
			return fmt.Errorf("learn.safe-key-patterns.%s: %w", agentName, err)
		}
		compiled = append(compiled, pattern.String())
	}

	scope, ok := perSlugUserScope(paths, slug)
	if !ok {
		return fmt.Errorf(
			"learn.safe-key-patterns.%s: add it in a per-slug user config, but no project slug resolved",
			agentName,
		)
	}

	path, ext, found, err := configdecode.FindFile(scope.Dir)
	if err != nil {
		return fmt.Errorf("learn.safe-key-patterns.%s: %w", agentName, err)
	}
	var existing []string
	if found {
		format, known := configdecode.FormatFor(path)
		if !known || format != configdecode.FormatYAML {
			return fmt.Errorf(
				"cannot add learn.safe-key-patterns.%s to %s: %s config is not YAML; declare the pattern in %s",
				agentName, path, formatLabel(format, ext, known), filepath.Join(scope.Dir, "config.yaml"),
			)
		}
		values, readErr := configdecode.DecodeFile(path, "per-slug user config")
		if readErr != nil {
			return fmt.Errorf("learn.safe-key-patterns.%s: %w", agentName, readErr)
		}
		entries := agentEntry(values, agentName)
		if entries.malformedPath != "" {
			return fmt.Errorf(
				"learn.safe-key-patterns.%s: %s in %s is not a mapping", agentName, entries.malformedPath, path,
			)
		}
		if entries.present && !entries.wellFormed {
			return fmt.Errorf("learn.safe-key-patterns.%s in %s is not a list of strings", agentName, path)
		}
		existing = entries.patterns
	}

	merged, added := mergePatterns(existing, raw, compiled)
	if !added {
		return nil
	}
	values := make([]any, len(merged))
	for index, pattern := range merged {
		values[index] = pattern
	}
	if err := viperconfig.WriteSettingPath(
		scope.Dir, []string{keyLearn, keySafeKeyPatterns, agentName}, values,
	); err != nil {
		return fmt.Errorf("learn.safe-key-patterns.%s: %w", agentName, err)
	}
	return nil
}

// readScope decodes a scope's config file, or returns nil when it has none.
func readScope(scope configpaths.ConfigScope) (map[string]any, error) {
	path, _, found, err := configdecode.FindFile(scope.Dir)
	if err != nil || !found {
		return nil, err
	}
	return configdecode.DecodeFile(path, scopeName(scope.Kind)+" config")
}

// scopeDiagnostic reports a scope Load could not read. The project layer is
// ignored whether or not it can be read, so it keeps the one shadowed-project
// report; the reason deliberately omits the read error so no document text can
// reach a diagnostic.
func scopeDiagnostic(scope configpaths.ConfigScope) Diagnostic {
	if scope.Kind == configpaths.ScopeProject {
		return Diagnostic{Scope: scopeNameProject, Entry: "", Reason: reasonProjectIgnored}
	}
	return Diagnostic{Scope: scopeName(scope.Kind), Entry: "", Reason: reasonUnreadable}
}

// patternEntry is one agent's entry under safe-key-patterns. present is false
// when the nested key is absent, or when a declaration on the way to it has the
// wrong shape: malformedPath then names that declaration's key path, so a
// mistyped declaration is diagnosed instead of read as absent. wellFormed is
// false when the agent key is present but not a list of strings.
type patternEntry struct {
	patterns      []string
	present       bool
	wellFormed    bool
	malformedPath string
}

// agentEntry returns agentName's pattern list from values. Lookups are
// case-insensitive, mirroring launcher config key resolution.
func agentEntry(values map[string]any, agentName string) patternEntry {
	learn, ok := lookupKey(values, keyPathLearn)
	if !ok {
		return absentEntry()
	}
	learnMapping, ok := asMapping(learn)
	if !ok {
		return malformedEntry(keyPathLearn)
	}
	safe, ok := lookupKey(learnMapping, keySafeKeyPatterns)
	if !ok {
		return absentEntry()
	}
	safeMapping, ok := asMapping(safe)
	if !ok {
		return malformedEntry(keyPathSafeKeyPatterns)
	}
	value, ok := lookupKey(safeMapping, agentName)
	if !ok {
		return absentEntry()
	}
	return stringList(value)
}

// absentEntry reports no declaration at all. It is no patternEntry{} literal
// because a set field list keeps every construction explicit.
func absentEntry() patternEntry {
	return patternEntry{patterns: nil, present: false, wellFormed: false, malformedPath: ""}
}

// malformedEntry reports a declaration present with the wrong shape, naming the
// key path that holds it.
func malformedEntry(keyPath string) patternEntry {
	return patternEntry{patterns: nil, present: false, wellFormed: false, malformedPath: keyPath}
}

// lookupKey finds key case-insensitively, as viper resolves config keys.
func lookupKey(mapping map[string]any, key string) (any, bool) {
	if value, ok := mapping[key]; ok {
		return value, true
	}
	for candidate, value := range mapping {
		if strings.EqualFold(candidate, key) {
			return value, true
		}
	}
	return nil, false
}

// asMapping returns value as a string-keyed mapping, converting the
// map[any]any shape a YAML parser may produce.
func asMapping(value any) (map[string]any, bool) {
	switch mapping := value.(type) {
	case map[string]any:
		return mapping, true
	case map[any]any:
		converted := make(map[string]any, len(mapping))
		for key, nested := range mapping {
			converted[fmt.Sprint(key)] = nested
		}
		return converted, true
	default:
		return nil, false
	}
}

// stringList returns value as a list of strings. A present but non-list value,
// or any non-string element, is present but not well formed.
func stringList(value any) patternEntry {
	switch list := value.(type) {
	case []string:
		return patternEntry{patterns: list, present: true, wellFormed: true, malformedPath: ""}
	case []any:
		entries := make([]string, 0, len(list))
		for _, item := range list {
			text, ok := item.(string)
			if !ok {
				return patternEntry{patterns: nil, present: true, wellFormed: false, malformedPath: ""}
			}
			entries = append(entries, text)
		}
		return patternEntry{patterns: entries, present: true, wellFormed: true, malformedPath: ""}
	default:
		return patternEntry{patterns: nil, present: true, wellFormed: false, malformedPath: ""}
	}
}

// perSlugUserScope returns the per-slug user scope; it is absent for an empty
// slug, whose merged entries must not be written anywhere.
func perSlugUserScope(paths configpaths.ConfigPaths, slug string) (configpaths.ConfigScope, bool) {
	for _, scope := range configpaths.ConfigScopes(paths, slug) {
		if scope.Kind == configpaths.ScopePerSlugUser {
			return scope, true
		}
	}
	return configpaths.ConfigScope{}, false
}

// mergePatterns appends raw entries whose compiled form is not already present.
// Existing uncompilable entries are preserved as written; they are already
// reported by Load and never authorize anything.
func mergePatterns(existing, raw, compiled []string) ([]string, bool) {
	merged := slices.Clone(existing)
	seen := make(map[string]bool, len(existing)+len(raw))
	for _, entry := range existing {
		if pattern, err := keypattern.Compile(entry); err == nil {
			seen[pattern.String()] = true
		}
	}
	added := false
	for index, entry := range raw {
		key := compiled[index]
		if seen[key] {
			continue
		}
		seen[key] = true
		merged = append(merged, entry)
		added = true
	}
	return merged, added
}

// scopeName renders a scope kind for a diagnostic.
func scopeName(kind configpaths.ScopeKind) string {
	switch kind {
	case configpaths.ScopeGenericUser:
		return scopeNameGenericUser
	case configpaths.ScopePerSlugUser:
		return scopeNamePerSlugUser
	case configpaths.ScopeProject:
		return scopeNameProject
	default:
		return scopeNameGenericUser
	}
}

// formatLabel names the format rejected by Append. An unknown extension is
// named by its extension alone. configpaths discovers no config.toml, so the
// TOML family is unreachable here and keeps no arm.
func formatLabel(format configdecode.Format, ext string, known bool) string {
	if !known {
		return strings.TrimPrefix(ext, ".")
	}
	switch format {
	case configdecode.FormatYAML:
		return "YAML"
	case configdecode.FormatJSON:
		return "JSON"
	case configdecode.FormatTOML:
		return "TOML"
	default:
		return "YAML"
	}
}
