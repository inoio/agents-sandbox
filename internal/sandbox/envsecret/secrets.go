package envsecret

import (
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio"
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

// placeholderEveryHost is the SDK host pattern that matches every destination.
// Every secret carries it so the proxy forwards the unchanged placeholder
// wherever the secret does not substitute: a placeholder is a marker, and an
// agent sends its whole transcript to the model endpoint, so blocking one
// there kills the session.
const placeholderEveryHost = "*"

// BuildSecretsFromSpecs builds one SDK secret entry per spec. Every entry
// allows its unchanged placeholder on every host (placeholderEveryHost); the
// hosts in Allow still substitute the real value. allowPlaceholderFor is the
// retired secrets.common.allow-placeholder-for list, kept only to warn.
func BuildSecretsFromSpecs(
	specs map[string]SecretSpec,
	allowPlaceholderFor []string,
	ui termio.Logger,
) []msb.SecretEntry {
	if len(allowPlaceholderFor) > 0 {
		ui.Warnf(
			"secrets.common.allow-placeholder-for is deprecated: every secret's placeholder is now forwarded " +
				"unchanged to every host the secret does not substitute for; remove the key.",
		)
	}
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
				AllowPlaceholderFor: []string{placeholderEveryHost},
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
		ui.Warnf("Value of secret '%s' not defined in format 'value@host'; skipping it", key)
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
// session. A file that is missing, too large, or not approved reads as no data
// and yields no specs, as in ParseSecretSpecYAML; a file that exists but cannot
// be parsed is an error, because starting without its secrets fails later and
// silently.
func loadSecretSpecYAML(filename string, ui termio.Logger) (map[string]SecretSpec, error) {
	data, _ := readSecretFile(filename, ui)
	specs, err := decodeSecretSpecYAML(data)
	if err != nil {
		return nil, fmt.Errorf("%s contains invalid YAML: %w", filename, err)
	}
	return specs, nil
}

// decodeSecretSpecYAML parses a YAML secret file. Its error names only the
// position and the kind of failure: the parser's own message may quote the
// file's content, which may be part of a secret.
func decodeSecretSpecYAML(data []byte) (map[string]SecretSpec, error) {
	specs := make(map[string]SecretSpec)
	if err := yaml.Unmarshal(data, &specs); err != nil {
		return nil, errors.New(safeYAMLDiagnostic(err))
	}
	return specs, nil
}

// ValidateSecretSpecYAMLData parses one YAML secret document with the loader's
// decoder. Like production loading, parse failures are errors and a hostless
// entry is accepted (production drops it with a warning).
func ValidateSecretSpecYAMLData(data []byte) error {
	_, err := decodeSecretSpecYAML(data)
	return err
}

// safeYAMLDiagnostic describes a YAML load error from its stage and position
// alone.
func safeYAMLDiagnostic(err error) string {
	if loadErrors, ok := errors.AsType[*yaml.LoadErrors](err); ok {
		var diagnostics []string
		for _, loadError := range loadErrors.Errors {
			diagnostics = append(diagnostics, describeLoadError(loadError))
		}
		return strings.Join(diagnostics, "; ")
	}
	if loadError, ok := errors.AsType[*yaml.LoadError](err); ok {
		return describeLoadError(loadError)
	}
	return unknownYAMLFailure
}

// unknownYAMLFailure describes a YAML failure the parser gives no stage for.
const unknownYAMLFailure = "the file cannot be parsed"

func describeLoadError(loadError *yaml.LoadError) string {
	kind := yamlFailureKinds[loadError.Stage]
	if kind == "" {
		kind = unknownYAMLFailure
	}
	if loadError.Mark.Line == 0 {
		return kind
	}
	return fmt.Sprintf("line %d, column %d: %s", loadError.Mark.Line, loadError.Mark.Column, kind)
}

// yamlFailureKinds names the failure of each YAML load stage in words that
// carry no file content. The dump stages never fail a load.
//
//exhaustive:ignore
var yamlFailureKinds = map[yaml.Stage]string{
	yaml.ReaderStage:      "a character YAML does not allow, such as a pasted terminal escape sequence",
	yaml.ScannerStage:     "a YAML syntax error",
	yaml.ParserStage:      "a YAML syntax error",
	yaml.ComposerStage:    "a broken anchor or alias",
	yaml.ResolverStage:    "a value of the wrong type",
	yaml.ConstructorStage: "a value of the wrong type or a key defined twice",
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
