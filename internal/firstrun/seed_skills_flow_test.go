package firstrun

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// skillHost is a claude-code host whose seed asks about its scripted skills.
type skillHost struct {
	home    string
	paths   configpaths.ConfigPaths
	strict  bool
	setup   bool
	offers  []SkillOffer
	environ map[string]string
}

func newSkillHost(t *testing.T, files map[string]string) *skillHost {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	host := &skillHost{home: t.TempDir(), paths: configpaths.Get()}
	for rel, content := range files {
		writeHostFile(t, host.home, ".claude/"+rel, content)
	}
	return host
}

// seed imports the host, answering each offer with answer; nil asks nothing.
func (host *skillHost) seed(t *testing.T, answer func(SkillOffer) bool) (SeedResult, error) {
	t.Helper()
	facts, err := BuildFacts(
		"claude-code", "widget-abc", host.home, Gates{Learn: true, StrictTransfer: host.strict}, host.paths)
	require.NoError(t, err)
	if host.setup {
		facts.ReopenSetup(host.paths, host.home, false)
	}
	options := SeedOptions{LookupEnv: hostEnvironment(host.environ)}
	if answer != nil {
		options.ImportSkill = func(offer SkillOffer) bool {
			host.offers = append(host.offers, offer)
			return answer(offer)
		}
	}
	return SeedFromHost(facts, host.paths, host.home, options)
}

func (host *skillHost) managed(rel string) string {
	return filepath.Join(managedClaudeDir(host.paths), rel)
}

func acceptSkill(SkillOffer) bool  { return true }
func declineSkill(SkillOffer) bool { return false }

func TestSeedCopiesAnAcceptedSkillWholeWithItsModes(t *testing.T) {
	host := newSkillHost(t, map[string]string{
		"skills/deploy/SKILL.md":       "# deploy\n",
		"skills/deploy/scripts/run.sh": "#!/bin/sh\n",
		"skills/docs/SKILL.md":         "# docs\n",
	})
	modes := map[string]os.FileMode{
		"skills/deploy/SKILL.md": 0o600, "skills/deploy/scripts/run.sh": 0o750, "skills/docs/SKILL.md": 0o600,
	}
	for rel, mode := range modes {
		require.NoError(t, os.Chmod(filepath.Join(host.home, ".claude", rel), mode))
	}
	modes["skills/docs/SKILL.md"] = managedConfigMode

	result, err := host.seed(t, acceptSkill)

	require.NoError(t, err)
	require.Equal(t, []SkillOffer{{Name: "skills/deploy", Files: []string{"SKILL.md", "scripts/run.sh"}}}, host.offers,
		"only a skill holding more than Markdown is asked about")
	require.Equal(t, 3, result.InstructionFiles)
	require.Empty(t, result.DeclinedSkills)
	for rel, mode := range modes {
		info, statErr := os.Stat(host.managed(rel))
		require.NoError(t, statErr)
		require.Equal(t, mode, info.Mode().Perm(), rel)
	}
}

func TestSeedLeavesADeclinedSkillOut(t *testing.T) {
	host := newSkillHost(t, map[string]string{
		"skills/deploy/SKILL.md": "# deploy\n", "skills/deploy/run.sh": "true\n",
		"skills/release/SKILL.md": "# release\n", "skills/release/run.sh": "true\n",
	})

	result, err := host.seed(t, func(offer SkillOffer) bool { return offer.Name == "skills/release" })

	require.NoError(t, err, "an answer is no failure")
	require.Equal(t, []string{"skills/deploy"}, result.DeclinedSkills)
	require.NoDirExists(t, host.managed("skills/deploy"))
	require.FileExists(t, host.managed("skills/release/run.sh"))
}

func TestStrictSeedReportsADeclinedSkill(t *testing.T) {
	host := newSkillHost(t, map[string]string{"skills/deploy/run.sh": "true\n"})
	host.strict = true

	result, err := host.seed(t, declineSkill)

	require.NoError(t, err)
	require.Equal(t, []string{"skills/deploy"}, result.DeclinedSkills)
	require.NoDirExists(t, managedClaudeDir(host.paths))
}

func TestSeedAsksAboutNoSkillItWouldNotCopy(t *testing.T) {
	outside := t.TempDir()
	for name, test := range map[string]struct {
		content, want string
		prepare       func(t *testing.T, host *skillHost)
	}{
		"a secret":            {content: "TOKEN=deadbeef1234\n", want: "look like they hold a secret"},
		"a value of a config": {content: referencedValue + "\n", want: "skills/deploy/run (CORP_TOKEN)"},
		"no text":             {content: "\x7fELF\x00", want: "skills/deploy/run (not a text file"},
		"no UTF-8":            {content: "\xff\xfe", want: "skills/deploy/run (not a text file"},
		"too large": {
			content: strings.Repeat("x", readback.MaxHashedBytes+1), want: "could not be seeded",
		},
		"a link out of the home": {
			content: "true\n", want: "resolve outside your home",
			prepare: func(t *testing.T, host *skillHost) {
				t.Helper()
				symlinkHostPath(t, outside, host.home, ".claude/skills/deploy/out")
			},
		},
		"a config that cannot be read": {
			content: "true\n", want: "these config files could not be read",
			prepare: func(t *testing.T, host *skillHost) {
				t.Helper()
				writeHostFile(t, host.home, ".claude/settings.json", oversizedConfig)
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			host := newSkillHost(t, map[string]string{
				"settings.json":          `{"env":{"X":"${CORP_TOKEN}"}}`,
				"skills/deploy/SKILL.md": "# deploy\n", "skills/deploy/run": test.content,
			})
			host.strict = true
			host.environ = map[string]string{"CORP_TOKEN": referencedValue}
			if test.prepare != nil {
				test.prepare(t, host)
			}

			_, err := host.seed(t, acceptSkill)

			require.ErrorContains(t, err, test.want)
			require.Empty(t, host.offers)
			require.NoDirExists(t, host.managed("skills/deploy"))
		})
	}
}

func TestSeedAsksAboutNoSkillPastTheCapOfTheAcceptedOnes(t *testing.T) {
	files := map[string]string{"skills/b/run.sh": "true\n"}
	for index := range maxSeedInstructionFiles {
		files[fmt.Sprintf("skills/a/%03d.sh", index)] = "true\n"
	}
	host := newSkillHost(t, files)

	_, err := host.seed(t, acceptSkill)

	assertOverCap(t, err, 1)
	require.Len(t, host.offers, 1)
	require.NoDirExists(t, host.managed("skills/b"))
}

func TestSeedCopiesMarkdownInAnotherEncoding(t *testing.T) {
	host := newSkillHost(t, map[string]string{"skills/docs/SKILL.md": "caf\xe9\n"})

	_, err := host.seed(t, nil)

	require.NoError(t, err)
	require.FileExists(t, host.managed("skills/docs/SKILL.md"))
}

func TestSeedCopiesNoSkillThatChangedAfterTheAnswer(t *testing.T) {
	for name, test := range map[string]struct{ file, content, want string }{
		"a new file": {"more.sh", "true\n", "need your yes to exactly these files"},
		"a secret":   {"run.sh", "TOKEN=deadbeef1234\n", "look like they hold a secret"},
	} {
		t.Run(name, func(t *testing.T) {
			host := newSkillHost(t, map[string]string{"skills/deploy/run.sh": "true\n"})

			_, err := host.seed(t, func(SkillOffer) bool {
				writeHostFile(t, host.home, ".claude/skills/deploy/"+test.file, test.content)
				return true
			})

			require.ErrorContains(t, err, test.want)
			require.NoDirExists(t, host.managed("skills/deploy"))
		})
	}
}

func TestReopenedSetupAsksAboutASkillWithoutAManagedCopy(t *testing.T) {
	for name, settings := range map[string]string{"no config": "", "a conflicting config": `{"model":"opus"}`} {
		t.Run(name, func(t *testing.T) {
			host := newSkillHost(t, map[string]string{
				"skills/deploy/run.sh": "true\n", "skills/kept/run.sh": "true\n",
				"skills/secret/run.sh": "client " + referencedValue + "\n",
			})
			host.strict, host.setup = true, true
			if settings != "" {
				writeHostFile(t, host.home, ".claude/settings.json",
					`{"model":"opus","env":{"ANTHROPIC_AUTH_TOKEN":"`+referencedValue+`"}}`)
				writeHostFile(t, managedClaudeDir(host.paths), "settings.json", settings)
			} else {
				require.NoError(t, os.RemoveAll(filepath.Join(host.home, ".claude/skills/secret")))
			}
			writeHostFile(t, managedClaudeDir(host.paths), "skills/kept/run.sh", "managed\n")

			result, _ := host.seed(t, acceptSkill)

			require.Equal(t, []SkillOffer{{Name: "skills/deploy", Files: []string{"run.sh"}}}, host.offers)
			require.FileExists(t, host.managed("skills/deploy/run.sh"))
			require.Equal(t, []string{host.managed("skills/kept")}, result.KeptInstructions)
			require.NoDirExists(t, host.managed("skills/secret"))
		})
	}
}

func TestReopenedSetupReportsADeclinedSkill(t *testing.T) {
	host := newSkillHost(t, map[string]string{"skills/deploy/run.sh": "true\n"})
	host.setup = true

	result, err := host.seed(t, declineSkill)

	require.NoError(t, err)
	require.Equal(t, []string{"skills/deploy"}, result.DeclinedSkills)
}
