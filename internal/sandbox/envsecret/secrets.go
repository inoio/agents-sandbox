package envsecret

import (
	"errors"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/yamlfmt"
)

// SecretSpec describes a secret to provision into the VM.
//
//exhaustruct:ignore
type SecretSpec struct {
	Value                 string   `yaml:"value"`
	Host                  string   `yaml:"host"`
	Hosts                 []string `yaml:"hosts"`
	HeaderFields          []string `yaml:"header_fields"`
	Placeholder           string   `yaml:"placeholder,omitempty"`
	AllowAnyHostDangerous bool     `yaml:"allow_any_host_dangerous"`
}

// PlaceholderFor returns the guest-visible placeholder a managed config uses to
// reference envVar. It is the explicit placeholder the runtime substitutes, so
// a config file can carry it verbatim.
func PlaceholderFor(envVar string) string {
	return "${" + envVar + "}"
}

// DefaultPlaceholderPrefix starts the guest value microsandbox gives a secret
// that configures no placeholder of its own: $MSB_<SECRET_NAME>.
const DefaultPlaceholderPrefix = "$MSB_"

func BuildSecretsFromSpecs(
	specs map[string]SecretSpec,
	allowPlaceholderFor []string,
	ui termio.Logger,
) []msb.SecretEntry {
	envVars := make([]string, 0, len(specs))
	for envVar := range specs {
		envVars = append(envVars, envVar)
	}
	sort.Strings(envVars)
	var secrets []msb.SecretEntry
	for _, envVar := range envVars {
		spec := specs[envVar]
		if spec.AllowAnyHostDangerous {
			ui.Warnf(
				"Secret '%s' sets allow_any_host_dangerous, which is deprecated and eligible for removal in 0.10.0; "+
					"list its host or hosts explicitly and remove the field "+
					"('agents-sandbox config harden' rewrites a per-slug or project secret, and reports a "+
					"generic-user-scope or hostless one).",
				envVar,
			)
		}
		if spec.Host == "" && len(spec.Hosts) == 0 && !spec.AllowAnyHostDangerous {
			ui.Warnf("Secret '%s' has no hosts or allow_any_host_dangerous; dropping", envVar)
			continue
		}
		hosts := append([]string{}, spec.Hosts...)
		if spec.Host != "" {
			hosts = append(hosts, spec.Host)
		}
		if len(hosts) == 0 {
			hosts = []string{"*"}
		}
		secrets = append(secrets, msb.Secret.Env(
			envVar,
			spec.Value,
			msb.SecretEnvOptions{
				Allow:               hosts,
				AllowPlaceholderFor: placeholderHostsFor(hosts, allowPlaceholderFor),
				Placeholder:         spec.Placeholder,
				Substitution: msb.SecretSubstitution{
					HeaderFields: normalizeHeaderFields(spec.HeaderFields),
				},
			},
		))
	}
	return secrets
}

// normalizeHeaderFields lowercases, deduplicates and sorts header field names
// so case- or order-only edits compare equal, and returns nil when nothing
// remains (an empty list means every header may be substituted).
func normalizeHeaderFields(fields []string) []string {
	if len(fields) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(fields))
	normalized := make([]string, 0, len(fields))
	for _, field := range fields {
		lower := strings.ToLower(field)
		if _, ok := seen[lower]; ok {
			continue
		}
		seen[lower] = struct{}{}
		normalized = append(normalized, lower)
	}
	sort.Strings(normalized)
	return normalized
}

// placeholderHostsFor returns the hosts from allowPlaceholderFor that may
// receive spec's unchanged placeholder: the launcher-wide list minus the hosts
// the secret already allows, deduplicated and sorted. A host cannot be both
// substituted for and placeholder-passthrough, so the runtime rejects an entry
// that lists one host in both; excluding an allowed host keeps substitution
// (Allow wins). A secret that allows every host already substitutes
// everywhere, so it gets no placeholder passthrough at all. The result is nil
// when nothing remains, so an unset allow-placeholder-for does not change the
// built entry.
func placeholderHostsFor(allowHosts, allowPlaceholderFor []string) []string {
	if slices.Contains(allowHosts, "*") {
		return nil
	}
	var placeholderHosts []string
	for _, host := range allowPlaceholderFor {
		if slices.Contains(allowHosts, host) || slices.Contains(placeholderHosts, host) {
			continue
		}
		placeholderHosts = append(placeholderHosts, host)
	}
	sort.Strings(placeholderHosts)
	return placeholderHosts
}

func ParseSecretSpecLegacy(filename string, ui termio.Logger) map[string]SecretSpec {
	data, ok := readSecretFile(filename, ui)
	if !ok {
		return nil
	}
	return ParseSecretSpecLegacyData(data, ui)
}

// readSecretFile reads a secret file, warning about one that is too large or
// changed since the project config was approved.
func readSecretFile(filename string, ui termio.Logger) ([]byte, bool) {
	if ui == nil {
		ui = termio.DiscardLogger()
	}
	data, err := projectguard.ReadFile(filename, configread.ReadFile)
	if err != nil {
		if errors.Is(err, configread.ErrTooLarge) || errors.Is(err, projectguard.ErrNotApproved) {
			ui.Warnf("ignoring secret file '%s': %v", filename, err)
		}
		return nil, false
	}
	return data, true
}

// ParseSecretSpecLegacyData parses legacy "NAME=value@host" secret lines.
func ParseSecretSpecLegacyData(data []byte, ui termio.Logger) map[string]SecretSpec {
	return parseLegacySpecs(data, func(key, valueAndHost string) {
		ui.Warnf("Value of secret '%s' not defined in format 'value@host': '%s'", key, valueAndHost)
	})
}

// parseLegacySpecs parses legacy "NAME=value@host" secret lines, handing a line
// without a host to onMalformed and skipping it.
func parseLegacySpecs(data []byte, onMalformed func(key, valueAndHost string)) map[string]SecretSpec {
	specs := make(map[string]SecretSpec)
	_ = parseKeyValueLines(string(data), func(key, value string) error {
		key = strings.TrimSpace(key)
		if key == "" {
			return nil
		}
		valueAndHost := value
		before, after, ok := strings.CutLast(valueAndHost, "@")
		if !ok {
			onMalformed(key, valueAndHost)
			return nil
		}
		specs[key] = SecretSpec{
			Value: before, Host: "", Hosts: []string{after},
		}
		return nil
	})
	return specs
}

func ParseSecretSpecYAML(filename string, ui termio.Logger) map[string]SecretSpec {
	data, ok := readSecretFile(filename, ui)
	if !ok {
		return nil
	}
	return ParseSecretSpecYAMLData(filename, data, ui)
}

// ParseSecretSpecYAMLData parses the YAML secret file data read from filename.
func ParseSecretSpecYAMLData(filename string, data []byte, ui termio.Logger) map[string]SecretSpec {
	if ui == nil {
		ui = termio.DiscardLogger()
	}
	specs, err := decodeSecretSpecYAML(data)
	if err != nil {
		ui.Warnf("Parsing secret file '%s' as YAML: %v", filename, err)
		return nil
	}
	return specs
}

// loadSecretSpecYAML reads and parses the YAML secret file filename for a
// session. A file that is missing, too large, or not approved yields no specs,
// as in ParseSecretSpecYAML; a file that exists but cannot be parsed is an
// error, because starting without its secrets fails later and silently.
func loadSecretSpecYAML(filename string, ui termio.Logger) (map[string]SecretSpec, error) {
	data, ok := readSecretFile(filename, ui)
	if !ok {
		return map[string]SecretSpec{}, nil
	}
	specs, err := decodeSecretSpecYAML(data)
	if err != nil {
		return nil, yamlfmt.WrapErr(filename, err)
	}
	return specs, nil
}

// quotedScalar matches the start of a value the YAML library quotes in a type
// error, such as `sk-live...` in "cannot construct !!str `sk-live...`".
var quotedScalar = regexp.MustCompile("`[^`]*`")

// decodeSecretSpecYAML parses a YAML secret file. Its error keeps the line and
// the kind of failure but not the characters of a value it quotes, because
// those may be part of a secret.
func decodeSecretSpecYAML(data []byte) (map[string]SecretSpec, error) {
	specs := make(map[string]SecretSpec)
	if err := yaml.Unmarshal(data, &specs); err != nil {
		return nil, errors.New(quotedScalar.ReplaceAllString(err.Error(), "<value>"))
	}
	return specs, nil
}

// MergeSecretSpecs merges multiple secret-spec maps into a fresh map. Later
// maps win on key collisions, and no argument map is modified.
func MergeSecretSpecs(mapsToMerge ...map[string]SecretSpec) map[string]SecretSpec {
	result := make(map[string]SecretSpec)
	for _, m := range mapsToMerge {
		maps.Copy(result, m)
	}
	return result
}
