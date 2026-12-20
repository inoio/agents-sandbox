package learnapply

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestRefuseActivatedPlaceholder(t *testing.T) {
	secretWrite := func(scope analyser.Scope, target string) analyser.Write {
		//exhaustruct:ignore // the guard reads the scope, env var, and target
		return analyser.Write{Scope: scope, Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Target: target}}
	}
	for name, tc := range map[string]struct {
		write   analyser.Write
		refused bool
		snippet string
	}{
		"a referenced custom token": {write: secretWrite(analyser.ScopePerSlugUser, "msb-custom"), refused: true},
		"the referenced default token": {
			write: secretWrite(analyser.ScopePerSlugUser, "${OPENAI_API_KEY}"), snippet: `{"key":"${OPENAI_API_KEY}"}`,
		},
		"no token":                     {write: secretWrite(analyser.ScopePerSlugUser, "")},
		"a project-scope write":        {write: secretWrite(analyser.ScopeProject, "msb-custom")},
		"a write that is not secret":   {write: analyser.Write{Scope: analyser.ScopePerSlugUser}}, //exhaustruct:ignore // no action
		"an unreferenced custom token": {write: secretWrite(analyser.ScopePerSlugUser, "msb-other")},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(agentDir, 0o750))
			snippet := tc.snippet
			if snippet == "" {
				snippet = `{"auth":"msb-custom"}`
			}
			testutil.WriteFile(t, agentDir, "snippet.jsonc", snippet)
			ui, _ := interactiveUI()

			refused := refuseActivatedPlaceholder(tc.write, ApplyOptions{Paths: cp, Slug: testSlug, UI: ui})

			if !tc.refused {
				require.Nil(t, refused)
				return
			}
			require.NotNil(t, refused)
			require.Contains(t, refused.note, "snippet.jsonc already references it")
		})
	}
}

func TestRefuseActivatedPlaceholderRefusesWhenTheConfigsCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	restore := referencesPlaceholder
	referencesPlaceholder = func(configpaths.ConfigPaths, string, string, string, string) (string, error) {
		return "", errors.New("unreadable tree")
	}
	t.Cleanup(func() { referencesPlaceholder = restore })
	ui, _ := interactiveUI()
	//exhaustruct:ignore // the guard reads the scope, env var, and target
	write := analyser.Write{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Target: "msb-custom"},
	}

	refused := refuseActivatedPlaceholder(write, ApplyOptions{Paths: configpaths.Get(), Slug: testSlug, UI: ui})

	require.NotNil(t, refused)
	require.Contains(t, refused.note, "the agent configs cannot be read: unreadable tree")
	require.Equal(t, "unreadable tree", refused.err)
}

func TestMovesProjectEntry(t *testing.T) {
	withoutRemoval := projectMoveFinding()
	withoutRemoval.Writes = withoutRemoval.Writes[1:]
	notARemoval := projectMoveFinding()
	notARemoval.Writes[0].Secret().Remove = false
	perSlugRemoval := projectMoveFinding()
	perSlugRemoval.Writes[0].Scope = analyser.ScopePerSlugUser
	notASecret := projectMoveFinding()
	notASecret.Writes[0].Action = nil
	for name, tc := range map[string]struct {
		finding analyser.Finding
		envVar  string
		moves   bool
	}{
		"a move of the env var":        {finding: projectMoveFinding(), envVar: "OPENAI_API_KEY", moves: true},
		"a move of another env var":    {finding: projectMoveFinding(), envVar: "ANTHROPIC_API_KEY"},
		"no project removal":           {finding: withoutRemoval, envVar: "OPENAI_API_KEY"},
		"a project write that stays":   {finding: notARemoval, envVar: "OPENAI_API_KEY"},
		"a per-slug removal":           {finding: perSlugRemoval, envVar: "OPENAI_API_KEY"},
		"a project write of no secret": {finding: notASecret, envVar: "OPENAI_API_KEY"},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.moves, movesProjectEntry(tc.finding, tc.envVar))
		})
	}
}

func TestConfirmedSecretPlaceholders(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserSlugConfigDir(testSlug), "env.secret.yaml",
		"OPENAI_API_KEY:\n  placeholder: msb-custom\n  hosts: [api.example]\n")
	secretWrite := func(scope analyser.Scope, envVar string) analyser.Write {
		//exhaustruct:ignore // only the scope and env var are read
		return analyser.Write{Scope: scope, Action: &analyser.SecretWrite{EnvVar: envVar}}
	}
	finding := analyser.Finding{Writes: []analyser.Write{ //exhaustruct:ignore // only the writes are read
		secretWrite(analyser.ScopePerSlugUser, "OPENAI_API_KEY"),
		secretWrite(analyser.ScopePerSlugUser, "UNDECLARED_KEY"),
		secretWrite(analyser.ScopeProject, "OPENAI_API_KEY"),
		{Scope: analyser.ScopePerSlugUser}, //exhaustruct:ignore // no action
	}}

	confirmed := confirmedSecretPlaceholders(finding, ApplyOptions{Paths: cp, Slug: testSlug})

	require.Len(t, confirmed, 1, "only the per-slug user scope is read")
	require.Equal(t, "msb-custom", *confirmed[analyser.ScopePerSlugUser]["OPENAI_API_KEY"])
	require.NotContains(t, confirmed[analyser.ScopePerSlugUser], "UNDECLARED_KEY")
}

func TestConfirmedSecretPlaceholdersSkipsAProjectScopeWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.UserSlugConfigDir(testSlug), "env.secret.yaml",
		"OPENAI_API_KEY:\n  placeholder: msb-custom\n")
	//exhaustruct:ignore // only the scope and env var are read
	projectWrite := analyser.Write{
		Scope:  analyser.ScopeProject,
		Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"},
	}

	confirmed := confirmedSecretPlaceholders(
		analyser.Finding{Writes: []analyser.Write{projectWrite}}, //exhaustruct:ignore // only the writes are read
		ApplyOptions{Paths: cp, Slug: testSlug},
	)

	require.Empty(t, confirmed)
}
