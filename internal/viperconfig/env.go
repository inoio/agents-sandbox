package viperconfig

import (
	"strings"
)

const (
	// EnvPrefix is the launcher environment-variable prefix.
	EnvPrefix = "AGENTS_SANDBOX"
)

// envKeyReplacer maps config-key separators to the underscore used in env
// var names.
var envKeyReplacer = strings.NewReplacer("-", "_", ".", "_")

// envVarName returns the environment variable name for key under prefix.
func envVarName(prefix, key string) string {
	return strings.ToUpper(prefix + "_" + envKeyReplacer.Replace(key))
}
