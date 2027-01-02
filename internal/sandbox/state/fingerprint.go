package state

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
)

// EnvContentHash returns a SHA-256 hex digest of the env map contents.
// Keys are sorted and hashed as "K=V" lines for order-independence.
func EnvContentHash(env map[string]string) string {
	lines := make([]string, 0, len(env))
	for k, v := range env {
		lines = append(lines, k+"="+v)
	}
	sort.Strings(lines)
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:])
}

// SecretsContentHash returns a SHA-256 hex digest of the secret entries.
// Entries are sorted by EnvVar and hashed as a stable set of field values.
// Every field that microsandbox bakes into
// the VM at creation is included so a change to any of them (not just the
// value) triggers the VM recreate that applies it.
func SecretsContentHash(entries []msb.SecretEntry) string {
	byEnv := make(map[string]msb.SecretEntry, len(entries))
	for _, e := range entries {
		byEnv[e.EnvVar] = e
	}
	envVars := make([]string, 0, len(byEnv))
	for k := range byEnv {
		envVars = append(envVars, k)
	}
	sort.Strings(envVars)
	var b strings.Builder
	for _, k := range envVars {
		e := byEnv[k]
		tls := ""
		if e.RequireTLSIdentity != nil {
			tls = strconv.FormatBool(*e.RequireTLSIdentity)
		}
		headers := ""
		if e.Substitution.Headers != nil {
			headers = strconv.FormatBool(*e.Substitution.Headers)
		}
		fmt.Fprintf(&b, "%s=%s|%s|%s|%s|%s|%s|%t|%t|%s",
			k,
			e.Value,
			strings.Join(e.Allow, ","),
			strings.Join(e.Passthrough, ","),
			e.Placeholder,
			tls,
			headers,
			e.Substitution.Query,
			e.Substitution.Body,
			string(e.ViolationAction),
		)
		// The header-fields segment is appended only when scoping is set, so an
		// all-headers secret keeps the record format (and digest) it had before
		// scoping existed and upgrading the launcher recreates nothing.
		if fields := strings.Join(e.Substitution.HeaderFields, ","); fields != "" {
			b.WriteString("|")
			b.WriteString(fields)
		}
		b.WriteString("\n")
	}
	h := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(h[:])
}

// EnvChanged reports whether the applied env state differs from the desired
// env map, comparing content hashes for a stable order-independent result.
// A zero-value appliedEnv indicates "no persisted state yet" (first run),
// which is considered "changed" only when the desired map is non-empty.
func EnvChanged(applied EnvState, desired map[string]string) bool {
	if applied.Hash == "" {
		return len(desired) > 0
	}
	return applied.Hash != EnvContentHash(desired)
}

// SecretsChanged reports whether the applied secret state differs from the
// desired secret entries, comparing content hashes.
// A zero-value appliedSecrets indicates "no persisted state yet" (first run),
// which is only considered "changed" when the desired slice is non-empty.
func SecretsChanged(applied SecretState, desired []msb.SecretEntry) bool {
	if applied.Hash == "" {
		return len(desired) > 0
	}
	return applied.Hash != SecretsContentHash(desired)
}

// BuildEnvState computes the content hash and the sorted variable names; the
// values are left out of the entries.
func BuildEnvState(desired map[string]string) EnvState {
	names := make([]string, 0, len(desired))
	for k := range desired {
		names = append(names, k)
	}
	sort.Strings(names)
	return EnvState{
		Hash:    EnvContentHash(desired),
		Entries: names,
	}
}

// BuildSecretState computes the content hash and one entry per secret
// describing where it may be sent, sorted by variable name. The secret value is
// never part of an entry.
func BuildSecretState(desired []msb.SecretEntry) SecretState {
	byEnv := make(map[string]msb.SecretEntry, len(desired))
	for _, e := range desired {
		byEnv[e.EnvVar] = e
	}
	names := make([]string, 0, len(byEnv))
	for k := range byEnv {
		names = append(names, k)
	}
	sort.Strings(names)
	entries := make([]string, 0, len(names))
	for _, name := range names {
		entries = append(entries, describeSecret(byEnv[name]))
	}
	return SecretState{
		Hash:    SecretsContentHash(desired),
		Entries: entries,
	}
}

// describeSecret renders a secret's substitution scope: the hosts that receive
// the value, the hosts that may receive the placeholder, and the header fields
// substitution is limited to.
func describeSecret(e msb.SecretEntry) string {
	parts := []string{}
	if hosts := sortedList(e.Allow); hosts != "" {
		parts = append(parts, "hosts "+hosts)
	}
	if passthrough := sortedList(e.Passthrough); passthrough != "" {
		parts = append(parts, "passthrough "+passthrough)
	}
	if fields := sortedList(e.Substitution.HeaderFields); fields != "" {
		parts = append(parts, "header fields "+fields)
	}
	if len(parts) == 0 {
		return e.EnvVar
	}
	return e.EnvVar + ": " + strings.Join(parts, "; ")
}

func sortedList(values []string) string {
	sorted := slices.Clone(values)
	sort.Strings(sorted)
	return strings.Join(sorted, ", ")
}

// NetworkChanged reports whether the applied network state differs from the
// desired network policy, comparing content fingerprints. A zero-value applied
// state indicates "no persisted state yet" (first run or a VM created before
// network policies existed), so an existing VM must be recreated to apply the
// secure default.
func NetworkChanged(applied NetworkState, desired network.Policy) bool {
	if applied.Hash == "" {
		return true
	}
	return applied.Hash != desired.Fingerprint()
}

// BuildNetworkState computes the fingerprint for the desired network policy.
func BuildNetworkState(desired network.Policy) NetworkState {
	return NetworkState{
		Hash:    desired.Fingerprint(),
		Entries: desired.Describe(),
	}
}

// BuildRecordingNetworkState computes the network state of a recording VM: the
// hash fingerprints the overlay policy the VM is created with, which only an
// ordinary later run can undo, while the entries describe the user policy the
// overlay was applied to. The overlay's recording proxy and its CA are
// launcher-owned, not user config, so a later run's change list compares its
// policy entries against the user policy here and never names the recording
// proxy.
func BuildRecordingNetworkState(overlay, base network.Policy) NetworkState {
	return NetworkState{
		Hash:    overlay.Fingerprint(),
		Entries: base.Describe(),
	}
}

// MountsChanged reports whether the applied mount state differs from the
// desired host bind mounts, comparing content fingerprints. The comparison is
// fingerprint-based because the microsandbox SDK does not round-trip volumes
// when reading back an existing VM, so the live config cannot be inspected. A
// zero-value applied state indicates "no persisted state yet" (first run or a
// VM created before mounts existed); it is only considered "changed" when
// mounts are actually configured.
func MountsChanged(applied MountState, desired mounts.Mounts) bool {
	if applied.Hash == "" {
		return len(desired) > 0
	}
	return applied.Hash != mounts.Fingerprint(desired)
}

// BuildMountState computes the fingerprint for the desired host bind mounts.
func BuildMountState(desired mounts.Mounts) MountState {
	return MountState{
		Hash:    mounts.Fingerprint(desired),
		Entries: mounts.Describe(desired),
	}
}
