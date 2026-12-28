// Package interceptconflict explains the refusal of `intercept-tls: off` beside
// a configured secret: which setting and which secrets collide, and what
// resolves it. network.Policy.ValidateWithSecrets owns the rule itself.
package interceptconflict

import (
	"errors"
	"fmt"
	"strings"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

const (
	interceptTLSKey = "network.intercept-tls"
	autoMeaning     = "auto, the default, intercepts only when a secret or network.tls-bypass is configured."
)

// Launch is the configuration one agent of one checkout starts with.
type Launch struct {
	Paths  configpaths.ConfigPaths
	Slug   string
	Agent  string
	Policy network.Policy
}

// Validate reports whether the launch's network policy can be applied beside
// secrets. Its refusal of `intercept-tls: off` names the setting, each secret
// with the files declaring it, and the ways out, never a secret's value.
func (l Launch) Validate(secrets []msb.SecretEntry) error {
	err := l.Policy.ValidateWithSecrets(len(secrets) > 0)
	if !errors.Is(err, network.ErrInterceptOffWithSecrets) {
		return err
	}
	source, known := viperconfig.FindInterceptOff(l.Paths, l.Slug, l.Agent)
	lines := []string{"Secrets configured for " + l.Agent + ":"}
	files := l.secretFiles()
	for _, secret := range secrets {
		line := "  " + termio.EscapeControl(secret.EnvVar)
		if declaring := files[secret.EnvVar]; len(declaring) > 0 {
			line += " from " + strings.Join(declaring, " and ")
		}
		lines = append(lines, line)
	}
	lines = append(lines,
		fmt.Sprintf("Interception is turned off by %s.", l.describe(source, known)),
		fmt.Sprintf("To start %s, do one of these:", l.Agent),
		fmt.Sprintf("  - %s. %s", setToAuto(source), autoMeaning),
		"  - Remove every secret listed above from its files. Whoever shares a file loses the secret too.",
	)
	if source.EnvVar == "" {
		interceptEnv := viperconfig.EnvVarNames(interceptTLSKey)[0]
		lines = append(lines, fmt.Sprintf("  - For one run, set %s=auto in the environment.", interceptEnv))
	}
	return fmt.Errorf("%w\n%s", err, strings.Join(lines, "\n"))
}

// SavedSecretWarning warns that a secret saved now keeps the launch from
// starting, or returns "" when its policy allows secrets.
func (l Launch) SavedSecretWarning() string {
	if !errors.Is(l.Policy.ValidateWithSecrets(true), network.ErrInterceptOffWithSecrets) {
		return ""
	}
	source, known := viperconfig.FindInterceptOff(l.Paths, l.Slug, l.Agent)
	return fmt.Sprintf(
		"TLS interception is off for %s in this checkout, by %s. With a secret saved, %s starts only in learn mode. %s.",
		l.Agent,
		l.describe(source, known),
		l.Agent,
		setToAuto(source),
	)
}

// describe names the setting that turns interception off, or the settings that
// can when the one in effect is unknown.
func (l Launch) describe(source viperconfig.InterceptOffSource, known bool) string {
	switch {
	case !known:
		agentKey := viperconfig.AgentNetworkKey(l.Agent, "intercept-tls")
		return fmt.Sprintf("%s or %s in the launcher config", agentKey, interceptTLSKey)
	case source.EnvVar != "":
		return "the environment variable " + source.EnvVar
	default:
		return source.Key + " in " + termio.EscapeControl(source.File)
	}
}

// setToAuto is the remedy that works for every source. Deleting the setting
// would not: a lower config layer may turn interception off as well.
func setToAuto(source viperconfig.InterceptOffSource) string {
	if source.EnvVar != "" {
		return "Set " + source.EnvVar + " to auto"
	}
	return "Set it to auto there"
}

// secretFiles maps each secret name to the files that declare it, each with who
// shares it. A name can be declared in several files, and removing only the one
// in effect would bring the next into effect.
func (l Launch) secretFiles() map[string][]string {
	files := map[string][]string{}
	silent := termio.DiscardLogger()
	for _, scope := range configpaths.ConfigScopesWithGroups(l.Paths, l.Slug) {
		declare := func(file string, specs map[string]envsecret.SecretSpec) {
			shown := fmt.Sprintf("%s (%s)", termio.EscapeControl(file), sharedBy[scope.Kind])
			for name := range specs {
				files[name] = append(files[name], shown)
			}
		}
		declare(scope.EnvSecretFile(), envsecret.ParseSecretSpecLegacy(scope.EnvSecretFile(), silent))
		declare(scope.EnvSecretYAMLFile(), envsecret.ParseSecretSpecYAML(scope.EnvSecretYAMLFile(), silent))
	}
	return files
}

// sharedBy says who loads the secret files of each config scope.
var sharedBy = map[configpaths.ScopeKind]string{
	configpaths.ScopeGenericUser: "shared by all your repositories",
	configpaths.ScopeGroup:       "shared by projects in this directory group",
	configpaths.ScopePerSlugUser: "shared by every clone and agent of this repository",
	configpaths.ScopeProject:     "shared by every agent of this project",
}
