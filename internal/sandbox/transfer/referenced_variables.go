package transfer

import (
	"bytes"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// ReferencedVariables are the host variables a config file at path names: by a
// ${NAME} or {env:NAME} reference, codex's env_key, bearer_token_env_var, and
// env_http_headers, or a provider's env list, except those the sandbox owns.
// The hooks are left out, whose expansions are the shell's. A file that does
// not decode yields the references of its text.
func ReferencedVariables(path string, content []byte) []string {
	var names []string
	content = bytes.TrimPrefix(content, []byte("\ufeff"))
	format, _ := configdecode.FormatFor(path)
	if settings, err := configdecode.Decode(format, content); err == nil {
		delete(settings, keyHooks)
		names = variablesNamedBy("", settings)
	} else {
		names = namesIn(string(content))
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
