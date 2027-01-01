package viperconfig

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// The network list keys network.egress-allow/egress-deny (documented as
// config-file-only in docs/configuration/networking.md) and network.tls-bypass
// are config-file-only: env:"-" keeps them out of envKeys, and NewResolver binds
// no env var for them (no AutomaticEnv), so an AGENTS_SANDBOX_NETWORK_EGRESS_*
// or AGENTS_SANDBOX_NETWORK_TLS_BYPASS variable is ignored even when a config
// file sets the same key.
func TestConfigEgressListsAreConfigFileOnly(t *testing.T) {
	for _, key := range []string{keyNetworkTLSBypass, "network.egress-allow", "network.egress-deny"} {
		if slices.Contains(envKeys, key) {
			t.Errorf("envKeys must not contain the config-file-only key %q", key)
		}
	}

	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"network": map[string]any{
			"egress-allow": []string{"file.example"},
			"egress-deny":  []string{"deny.example"},
		},
	})
	t.Setenv(envVarName(EnvPrefix, keyNetworkTLSBypass), "env.example")
	t.Setenv(envVarName(EnvPrefix, "network.egress-allow"), "env.example")
	t.Setenv(envVarName(EnvPrefix, "network.egress-deny"), "env-deny.example")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if diff := cmp.Diff([]string{"file.example"}, r.cfg.Network.EgressAllow); diff != "" {
		t.Errorf(
			"Network.EgressAllow = %v, want %v (the config file wins; the env var is not honored) (-want +got):\n%s",
			r.cfg.Network.EgressAllow,
			[]string{"file.example"},
			diff,
		)
	}
	if diff := cmp.Diff([]string{"deny.example"}, r.cfg.Network.EgressDeny); diff != "" {
		t.Errorf(
			"Network.EgressDeny = %v, want %v (the config file wins; the env var is not honored) (-want +got):\n%s",
			r.cfg.Network.EgressDeny,
			[]string{"deny.example"},
			diff,
		)
	}
	if got := r.cfg.Network.TLSBypass; len(got) != 0 {
		t.Errorf(
			"Network.TLSBypass = %v, want none (its env var is not honored)",
			got,
		)
	}
}

// allow-placeholder-for is config-file-only like the network egress lists:
// env:"-" keeps it out of envKeys, and NewResolver binds no env var for it, so
// an AGENTS_SANDBOX_SECRETS_COMMON_ALLOW_PLACEHOLDER_FOR is not honored.
func TestConfigAllowPlaceholderForEnvIsIgnored(t *testing.T) {
	const key = "secrets.common.allow-placeholder-for"
	if slices.Contains(envKeys, key) {
		t.Errorf("envKeys must not contain the config-file-only key %q", key)
	}

	configpathstest.WithMockConfigPaths(t)
	t.Setenv(envVarName(EnvPrefix, key), "env-only.example")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if len(r.cfg.Secrets.Common.AllowPlaceholderFor) != 0 {
		t.Errorf(
			"Secrets.Common.AllowPlaceholderFor = %v, want none (its env var is not honored)",
			r.cfg.Secrets.Common.AllowPlaceholderFor,
		)
	}
}

// A config file that sets secrets.common.allow-placeholder-for must win over an
// AGENTS_SANDBOX_SECRETS_COMMON_ALLOW_PLACEHOLDER_FOR variable: with no
// AutomaticEnv and no binding for the key, the variable is not honored at all.
func TestConfigAllowPlaceholderForEnvIgnoredWhenConfigFileSetsIt(t *testing.T) {
	const key = "secrets.common.allow-placeholder-for"
	configpathstest.WithMockConfigPaths(t)
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"secrets": map[string]any{
			"common": map[string]any{
				"allow-placeholder-for": []string{"file.example"},
			},
		},
	})
	t.Setenv(envVarName(EnvPrefix, key), "env.example")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	want := []string{"file.example"}
	if diff := cmp.Diff(want, r.cfg.Secrets.Common.AllowPlaceholderFor); diff != "" {
		t.Errorf(
			"Secrets.Common.AllowPlaceholderFor = %v, want %v (the config file wins over its env var) (-want +got):\n%s",
			r.cfg.Secrets.Common.AllowPlaceholderFor,
			want,
			diff,
		)
	}
}

// A field contributes a key only when it is exported *and* carries a
// mapstructure tag: an untagged exported field, the mapstructure "-" and
// env:"-" opt-outs, and an unexported field (tagged or not) are all skipped.
// Config has no untagged exported field and no tagged unexported field, so the
// synthetic type makes each guard observable on its own.
func TestWalkConfigKeysSkipsUntaggedAndUnexportedFields(t *testing.T) {
	type nested struct {
		Inner string `mapstructure:"inner"`
	}
	type sample struct {
		Tagged    string `mapstructure:"tagged"`
		Untagged  string
		Omitted   string `mapstructure:"-"`
		EnvAbsent string `mapstructure:"env-absent" env:"-"`
		Nested    nested `mapstructure:"nested"`

		//nolint:unused // read through the walk's reflection, not by name
		hidden string `mapstructure:"hidden"`
	}

	got := configKeyNames(walkConfigKeys(reflect.TypeFor[sample](), ""))

	want := []string{"tagged", "nested.inner"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("walkConfigKeys = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// The learn-mode observation overlay carries its upstream CA bundles on the
// network.Policy value in memory; it must never be a config key. Policy's
// upstreamCACerts field is unexported and untagged, and walkConfigKeys skips
// unexported fields, so no network.upstream-ca* key is derived (and therefore
// no env var and no CLI flag exist for it).
func TestUpstreamCACertsIsNotAConfigKey(t *testing.T) {
	for _, key := range configKeyNames(configKeysDerived) {
		if strings.HasPrefix(key, "network.upstream-ca") {
			t.Errorf("configKeysDerived contains %q, want no network.upstream-ca* key", key)
		}
	}
}

// The launcher's env-var and CLI-flag key sets are derived from the Config
// struct tags (#360). This golden list is the user-visible surface: a key
// disappearing from (or appearing in) a derived list changes which env vars and
// flags the launcher honors, so it must fail here first.
func TestConfigBindKeysGoldenSet(t *testing.T) {
	want := []string{
		keyAutoPruneAge, keyManualPruneAge,
		"memory", "tmp-size", "disk-size", "workspace-quota",
		keyYes, "log-level", keyQuiet,
		keyAgent, KeyDocker, KeyDockerCompose, keyCPUs,
		keyProvisionHostConfig, KeyOpenLinks,
		keyAutoStopOnActiveSessions, keyAutoStopTimeout, keyAutoStopMaxSessionRetries,
		keyMaxLifetime,
		"nested-virt",
		keyDockerReadyTimeout, keyDaemonReadyTimeout,
		keyNetworkProfile, keyNetworkDNSServers, keyPorts,
		keyNetworkInterceptTLS, keyNetworkDisableStrict,
		"network.proxy.protocol", "network.proxy.address",
		"network.proxy.username", "network.proxy.password-env",
		"network.observe.skip-upstream-verify",
		keyUpgradeMode, keyUpgradeInterval, keyUpgradeChannel,
		keyExperimentalLearnMode, keyExperimentalStrictConfigTransfer,
		KeyHomeVolumeOnImageChange,
		KeyImageRebuild,
		KeyWorkspaceOnSensitiveBind,
		"memory-autogrow.enabled", "memory-autogrow.max",
		"image-cache-from", "image-cache-to",
		"build-ca-certificates",
	}
	got := slices.Clone(configBindKeys)
	slices.Sort(got)
	slices.Sort(want)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("configBindKeys = %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// envKeys is the env-binding surface. With AutomaticEnv gone, a key missing
// here has no env var at all, so every derived env key and every notify dotted
// key must be present. The bare "notify" key is deliberately absent: it would
// collide with the notify.* keys in viper and is read by runoptions directly.
func TestEnvKeysCoverEveryEnvironmentVariable(t *testing.T) {
	for _, key := range slices.Concat(configBindKeys, notifyEnvKeys) {
		if !slices.Contains(envKeys, key) {
			t.Errorf("envKeys is missing %q", key)
		}
	}
	wantNotify := []string{
		keyNotifyDesktop, keyNotifyAudio, keyNotifyOnInput, keyNotifyOnDone, keyNotifyOnError,
		keyNotifyOnDoneSubagentsRunning, keyNotifyOnDoneCommandsRunning,
	}
	if diff := cmp.Diff(wantNotify, notifyEnvKeys); diff != "" {
		t.Errorf("notifyEnvKeys = %v, want %v (-want +got):\n%s", notifyEnvKeys, wantNotify, diff)
	}
	if slices.Contains(envKeys, "notify") {
		t.Error(`envKeys must not contain the bare "notify" key (it collides with notify.* and is read by runoptions)`)
	}
}

// configBindKeys is offered to bindConfigFlags, which skips keys with no
// matching flag. It must cover every config-backed flag.
func TestConfigBindKeysCoverTheConfigBackedFlags(t *testing.T) {
	for _, key := range []string{
		keyCPUs, "memory", "tmp-size", "disk-size", "workspace-quota",
		keyYes, keyQuiet, "log-level", keyAgent, KeyDocker, KeyDockerCompose, KeyOpenLinks,
		keyDockerReadyTimeout, keyDaemonReadyTimeout,
	} {
		if !slices.Contains(configBindKeys, key) {
			t.Errorf("configBindKeys is missing the config-backed flag key %q", key)
		}
	}
}
