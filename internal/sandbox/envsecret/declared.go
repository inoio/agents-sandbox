package envsecret

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// DeclaredSecretSpecs returns every secret spec dir declares for envVar: its
// env.secret.yaml entry and its legacy env.secret entry, whichever exist. An
// absent file declares none; a file that cannot be read or parsed is an error,
// so a caller deciding whether a new binding collides can refuse rather than
// assume absence. It logs nothing, because a spec carries a value.
func DeclaredSecretSpecs(dir, envVar string) ([]SecretSpec, error) {
	var declared []SecretSpec
	structured, err := readOptionalSecretFile(secretPath(dir))
	if err != nil {
		return nil, err
	}
	if structured != nil {
		specs := map[string]SecretSpec{}
		// The parser's message can quote a value, so it is not passed on.
		if yaml.Unmarshal(structured, &specs) != nil {
			return nil, fmt.Errorf("%s is not a valid secret file", secretPath(dir))
		}
		if spec, ok := specs[envVar]; ok {
			declared = append(declared, spec)
		}
	}
	legacy, err := readOptionalSecretFile(filepath.Join(dir, configpaths.EnvSecretFileName))
	if err != nil {
		return nil, err
	}
	// A legacy line without a host still declares the name: the loader skips
	// it with a warning, and the user meant it. It is returned as a spec with
	// no value, which no binding is compatible with.
	malformed := false
	legacySpecs := parseLegacySpecs(legacy, func(key, _ string) { malformed = malformed || key == envVar })
	if spec, ok := legacySpecs[envVar]; ok {
		declared = append(declared, spec)
	}
	if malformed {
		declared = append(declared, SecretSpec{})
	}
	return declared, nil
}

// readOptionalSecretFile reads a secret file, returning nil for an absent one.
func readOptionalSecretFile(path string) ([]byte, error) {
	data, err := readSecretFileAt(path)
	// A refusal wraps fs.ErrNotExist when the approved file has been deleted,
	// so it is checked before the absent-file case.
	if errors.Is(err, projectguard.ErrNotApproved) {
		return nil, err
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// SpecsCompatible reports whether an existing declaration already provides
// exactly the binding proposed would write: the same value, placeholder, host
// set, and header-field set, and no any-host flag. Only then may a new binding
// of the same name reuse it; anything else would overwrite, widen, or narrow a
// declaration the user owns.
func SpecsCompatible(existing, proposed SecretSpec) bool {
	return existing.Value == proposed.Value &&
		existing.Placeholder == proposed.Placeholder &&
		!existing.AllowAnyHostDangerous && !proposed.AllowAnyHostDangerous &&
		slices.Equal(foldedSet(existing.Host, existing.Hosts), foldedSet(proposed.Host, proposed.Hosts)) &&
		(len(existing.HeaderFields) == 0) == (len(proposed.HeaderFields) == 0) &&
		slices.Equal(foldedSet("", existing.HeaderFields), foldedSet("", proposed.HeaderFields))
}

// SpecProvides reports whether an existing declaration serves the proposed
// binding: it is compatible, or differs only in substituting into more headers,
// an absent list meaning all of them. A list of only blank names is a limit.
func SpecProvides(existing, proposed SecretSpec) bool {
	declared := foldedSet("", existing.HeaderFields)
	missing := func(header string) bool { return !slices.Contains(declared, header) }
	wanted := foldedSet("", proposed.HeaderFields)
	if len(wanted) > 0 && (len(existing.HeaderFields) == 0 || !slices.ContainsFunc(wanted, missing)) {
		existing.HeaderFields = proposed.HeaderFields
	}
	return SpecsCompatible(existing, proposed)
}

// foldedSet returns first and rest, lower-cased, sorted, and without empty or
// repeated entries: hosts and header field names compare case-insensitively.
func foldedSet(first string, rest []string) []string {
	set := []string{}
	for _, entry := range append([]string{first}, rest...) {
		if entry != "" {
			set = append(set, strings.ToLower(entry))
		}
	}
	slices.Sort(set)
	return slices.Compact(set)
}
