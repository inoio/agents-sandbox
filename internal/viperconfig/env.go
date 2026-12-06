package viperconfig

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

const (
	// EnvPrefix is the launcher environment-variable prefix.
	EnvPrefix = "AGENTS_SANDBOX"
	// AnnotationAllowsRemovedEnv marks a command that must remain usable while a
	// removed launcher environment variable is present, so an already-running VM
	// can always be stopped or killed for containment. The value must be "true".
	AnnotationAllowsRemovedEnv = "agents-sandbox/allows-removed-env"
	// removedEnvPrefix is the removed launcher environment-variable prefix. A
	// variable carrying it is refused rather than ignored: ignoring a restrictive
	// setting such as OPENCODE_SANDBOX_NETWORK_PROFILE would silently widen egress.
	removedEnvPrefix = "OPENCODE_SANDBOX_"
	// removedDindEnvVar is the removed docker-alias variable.
	removedDindEnvVar = "AGENTS_SANDBOX_DIND"
	// removedAgentEnvVar is the removed agent-selector variable. The containment
	// commands stop and kill do not read it; they require --agent instead so they
	// cannot silently target the default agent's VM.
	removedAgentEnvVar = "OPENCODE_SANDBOX_AGENT"
)

// envKeyReplacer maps config-key separators to the underscore used in env
// var names.
var envKeyReplacer = strings.NewReplacer("-", "_", ".", "_")

// envVarName returns the environment variable name for key under prefix.
func envVarName(prefix, key string) string {
	return strings.ToUpper(prefix + "_" + envKeyReplacer.Replace(key))
}

// removedEnvVariable names a removed environment variable and its canonical
// replacement.
type removedEnvVariable struct {
	name        string
	replacement string
}

// removedEnvVarError reports every removed launcher environment variable present
// in the process environment, naming its canonical replacement. It returns nil
// when none is set.
func removedEnvVarError() error {
	offenders := removedEnvVariables(os.Environ())
	if len(offenders) == 0 {
		return nil
	}
	details := make([]string, 0, len(offenders))
	for _, offender := range offenders {
		details = append(details, fmt.Sprintf("%s (use %s)", offender.name, offender.replacement))
	}
	return fmt.Errorf("removed launcher environment variable(s): %s", strings.Join(details, ", "))
}

// removedEnvVariables returns the removed environment variables in environ,
// sorted by name. A variable counts as present even with an empty value.
func removedEnvVariables(environ []string) []removedEnvVariable {
	var offenders []removedEnvVariable
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		switch {
		case name == removedDindEnvVar:
			offenders = append(offenders, removedEnvVariable{
				name:        name,
				replacement: envVarName(EnvPrefix, KeyDocker),
			})
		case strings.HasPrefix(name, removedEnvPrefix):
			suffix := strings.TrimPrefix(name, removedEnvPrefix)
			replacement := EnvPrefix + "_" + suffix
			if suffix == "DIND" {
				replacement = envVarName(EnvPrefix, KeyDocker)
			}
			offenders = append(offenders, removedEnvVariable{
				name:        name,
				replacement: replacement,
			})
		}
	}
	slices.SortFunc(offenders, func(a, b removedEnvVariable) int {
		return strings.Compare(a.name, b.name)
	})
	return offenders
}
