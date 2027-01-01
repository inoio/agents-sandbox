package transfer

import (
	"bytes"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// ReferencedVariables are the host variables a config file at path names: by a
// ${NAME} or {env:NAME} reference, codex's env_key, bearer_token_env_var, and
// env_http_headers, or a provider's env list, except those the sandbox owns.
// pi's provider and MCP files interpolate $NAME spelled bare beside the closed
// forms, so a pi-family file adds its variable names from pi's own interpolation.
// The hooks are left out, whose expansions are the shell's. A file that does
// not decode yields the references of its text.
func ReferencedVariables(path string, content []byte) []string {
	var names []string
	content = bytes.TrimPrefix(content, []byte("\ufeff"))
	format, _ := configdecode.FormatFor(path)
	piFamily := readback.PiFamilyFile(path)
	if settings, err := configdecode.Decode(format, content); err == nil {
		delete(settings, keyHooks)
		names = variablesNamedBy("", settings)
		if piFamily {
			names = append(names, piInterpolationNames(settings)...)
		}
	} else {
		names = namesIn(string(content))
		if piFamily {
			names = append(names, readback.PiConfigRefs(string(content))...)
		}
	}
	for index, name := range names {
		// ${NAME:-fallback} names the variable before the operator.
		names[index], _, _ = strings.Cut(name, ":-")
	}
	names = slices.DeleteFunc(names, func(name string) bool {
		return !isEnvVarName(name) || systemVariableName(name)
	})
	slices.Sort(names)
	return slices.Compact(names)
}

// piInterpolationNames returns the env-var names pi's own interpolation
// records of the decoded settings, whose bare $NAME spelling the shared
// reference scan does not see.
func piInterpolationNames(node any) []string {
	var names []string
	switch typed := node.(type) {
	case map[string]any:
		for _, child := range typed {
			names = append(names, piInterpolationNames(child)...)
		}
	case []any:
		for _, element := range typed {
			names = append(names, piInterpolationNames(element)...)
		}
	case string:
		names = append(names, readback.ParsePiConfigValue(typed).Refs...)
	}
	return names
}

// variablesNamedBy returns the variables the decoded value of the member key
// names, its descendants included.
func variablesNamedBy(key string, node any) []string {
	var names []string
	switch typed := node.(type) {
	case map[string]any:
		for name, child := range typed {
			if key == keyCodexEnvHTTPHeaders {
				// What is no string is no variable name either.
				header, _ := child.(string)
				names = append(names, header)
			}
			names = append(names, variablesNamedBy(name, child)...)
		}
	case []any:
		for _, element := range typed {
			if key == keyEnv {
				name, _ := element.(string)
				names = append(names, name)
			}
			names = append(names, variablesNamedBy(key, element)...)
		}
	case string:
		names = namesIn(typed)
		if key == keyCodexEnvKey || key == keyCodexBearerEnvVar {
			names = append(names, typed)
		}
	}
	return names
}
