package learnapply

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestApplySecretWriteConflictFailsPreservesEditAndRetries pins that a
// competing edit landing while a secret is written fails the finding with the
// conflict message, leaves the competing edit and the earlier saved secret
// intact, records no decline, and still lets a retry reuse the saved secret.
func TestApplySecretWriteConflictFailsPreservesEditAndRetries(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	secretFile := filepath.Join(scopeDir, "env.secret.yaml")
	finding := analyser.Finding{
		Evidence:     analyser.Evidence{Summary: "two learned secrets"},
		EvidenceHash: "write-conflict",
		Writes: []analyser.Write{
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{
					EnvVar: "OPENAI_API_KEY", Provider: "openai", Hosts: []string{"api.openai.example"},
				},
			},
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{
					EnvVar: "SECOND_API_KEY", Provider: "openai", Hosts: []string{"api.openai.example"},
				},
			},
		},
	}
	originalWrite := writeSecretSpec
	t.Cleanup(func() { writeSecretSpec = originalWrite })
	const competing = "USER_EDIT:\n  value: user-own\n  host: mine.example\n"
	calls := 0
	writeSecretSpec = func(dir, envVar string, spec envsecret.SecretSpec) error {
		calls++
		if calls == 1 {
			return originalWrite(dir, envVar, spec)
		}
		require.Equal(t, "SECOND_API_KEY", envVar)
		current := readFile(t, secretFile)
		require.Contains(t, current, "OPENAI_API_KEY")
		require.NoError(t, os.WriteFile(secretFile, []byte(current+competing), 0o600))
		return fmt.Errorf("secret %q in %s: %w", envVar, secretFile, envsecret.ErrSecretFileChanged)
	}
	ui, answered := interactiveUI()
	opts := learnedSecretOptions(cp, ui)
	opts.RememberDeclinesOnlyIfAccepted = true
	opts.SecretValue = func(secret analyser.SecretWrite) (string, bool) {
		switch secret.EnvVar {
		case "OPENAI_API_KEY":
			return "sk-openai", true
		case "SECOND_API_KEY":
			return "sk-second", true
		default:
			return "", false
		}
	}

	results := Apply([]analyser.Finding{finding}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeFailed, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, envsecret.ErrSecretFileChanged.Error())
	require.Contains(t, results[0].Err, "SECOND_API_KEY")
	require.Contains(t, results[0].Err, secretFile)
	require.Contains(t, results[0].Note, "Secret OPENAI_API_KEY stays saved on the host; a retry reuses it.")
	require.NotContains(t, results[0].Err+results[0].Note, "sk-second")
	specs := envsecret.ParseSecretSpecYAML(secretFile, termio.DiscardLogger())
	require.Equal(t, "sk-openai", specs["OPENAI_API_KEY"].Value)
	require.Equal(t, "user-own", specs["USER_EDIT"].Value)
	_, secondWritten := specs["SECOND_API_KEY"]
	require.False(t, secondWritten, "the conflicting secret is not written")
	declined, err := learnDeclined(testSlug, finding.EvidenceHash)
	require.NoError(t, err)
	require.False(t, declined, "a failed conflict is not recorded as a decline")

	writeSecretSpec = originalWrite
	results = Apply([]analyser.Finding{finding}, opts)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(t, 2, *answered, "the failed finding was not declined, so the retry asks again")
	specs = envsecret.ParseSecretSpecYAML(secretFile, termio.DiscardLogger())
	require.Equal(t, "sk-openai", specs["OPENAI_API_KEY"].Value)
	require.Equal(t, "sk-second", specs["SECOND_API_KEY"].Value)
	require.Equal(t, "user-own", specs["USER_EDIT"].Value)
}

// TestApplySecretRemovalConflictFailsPreservesEditAndRetries pins that a
// competing edit landing while a secret is removed fails the finding with the
// conflict message, leaves the competing bytes untouched, records no decline,
// and lets a retry remove the key from the current file.
func TestApplySecretRemovalConflictFailsPreservesEditAndRetries(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	secretFile := filepath.Join(scopeDir, "env.secret.yaml")
	testutil.WriteFile(t, scopeDir, "env.secret.yaml",
		"OPENAI_API_KEY:\n  value: sk-old\n  host: api.openai.example\n"+
			"KEEP_ME:\n  value: keep-value\n  host: keep.example\n")
	finding := analyser.Finding{
		Evidence:     analyser.Evidence{Summary: "remove the learned secret"},
		EvidenceHash: "removal-conflict",
		Writes: []analyser.Write{{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{
				EnvVar: "OPENAI_API_KEY", Provider: "openai", Hosts: []string{"api.openai.example"}, Remove: true,
			},
		}},
	}
	const competing = "OPENAI_API_KEY:\n  value: sk-competing\n  host: api.competing.example\n" +
		"KEEP_ME:\n  value: keep-value\n  host: keep.example\n" +
		"USER_EDIT:\n  value: user-own\n  host: mine.example\n"
	originalRemove := removeSecretSpec
	t.Cleanup(func() { removeSecretSpec = originalRemove })
	removeSecretSpec = func(dir, envVar string) error {
		require.Equal(t, scopeDir, dir)
		require.Equal(t, "OPENAI_API_KEY", envVar)
		require.NoError(t, os.WriteFile(secretFile, []byte(competing), 0o600))
		return fmt.Errorf("secret %q in %s: %w", envVar, secretFile, envsecret.ErrSecretFileChanged)
	}
	ui, answered := interactiveUI()
	opts := learnedSecretOptions(cp, ui)
	opts.RememberDeclinesOnlyIfAccepted = true

	results := Apply([]analyser.Finding{finding}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeFailed, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, envsecret.ErrSecretFileChanged.Error())
	require.Contains(t, results[0].Err, "OPENAI_API_KEY")
	require.Contains(t, results[0].Err, secretFile)
	require.NotContains(t, results[0].Err, "sk-competing")
	require.NotContains(t, results[0].Err, "user-own")
	require.Empty(t, results[0].WroteDirs)
	require.Equal(t, competing, readFile(t, secretFile), "the competing edit must survive")
	declined, err := learnDeclined(testSlug, finding.EvidenceHash)
	require.NoError(t, err)
	require.False(t, declined, "a failed conflict is not recorded as a decline")

	removeSecretSpec = originalRemove
	results = Apply([]analyser.Finding{finding}, opts)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(t, 2, *answered, "the failed finding was not declined, so the retry asks again")
	specs := envsecret.ParseSecretSpecYAML(secretFile, termio.DiscardLogger())
	_, removed := specs["OPENAI_API_KEY"]
	require.False(t, removed, "the retry removes the key")
	require.Equal(t, "keep-value", specs["KEEP_ME"].Value)
	require.Equal(t, "user-own", specs["USER_EDIT"].Value)
}
