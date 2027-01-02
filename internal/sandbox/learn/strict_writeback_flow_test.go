package learn

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/reprovision"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestAnalyseUsesTheStrictWriteBack pins that a strict analysis compares the
// session's config against the recorded managed baseline, read together with
// the home under the baseline lock, which the interactive apply no longer
// holds: the changed setting is written back, and
// without a baseline, or without the lock, nothing is.
func TestAnalyseUsesTheStrictWriteBack(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	const configPath = ".config/opencode/opencode.jsonc"
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, configPath)), 0o750))
	testutil.WriteFile(t, home, configPath, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writeShareSnippet(t)
	lockPath := filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName)
	origRead, origApply := readBack, applyFindings
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		if info, err := os.Stat(lockPath); err == nil && info.Mode().IsRegular() {
			lockFile, err := os.Open(lockPath)
			require.NoError(t, err)
			defer lockFile.Close()
			require.True(t, hostlock.IsContention(hostlock.ExclusiveNonBlocking(lockFile)),
				"the home is read back outside the baseline lock")
		}
		//exhaustruct:ignore // only the changed config matters here
		return readback.ReadBack{ConfigPaths: []string{configPath}, Changed: []string{configPath}}, nil
	}
	analyseWrites := func() ([]analyser.Write, *termiotest.Mock) {
		var writes []analyser.Write
		applyFindings = func(findings []analyser.Finding, _ learnapply.ApplyOptions) []learnapply.ApplyResult {
			if info, err := os.Stat(lockPath); err == nil && info.Mode().IsRegular() {
				lockFile, err := os.Open(lockPath)
				require.NoError(t, err)
				defer lockFile.Close()
				require.NoError(t, hostlock.ExclusiveNonBlocking(lockFile), "the findings are applied under the lock")
			}
			writes = managedConfigWrites(findings)
			return nil
		}
		ui := &termiotest.Mock{}
		//exhaustruct:ignore // a strict analysis of one changed config
		_, err := Analyse(context.Background(), Analysis{
			Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
		}, ui, options.ModeRun, nil)
		require.NoError(t, err)
		return writes, ui
	}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}
	require.NoError(t, run.RecordManagedBaseline(key,
		map[string][]byte{"/home/dev/" + configPath: []byte(`{"share":"manual"}`)}, true, drawGeneration(t, key),
		opencode2WriteBack(t), nil))

	writes, ui := analyseWrites()

	require.Len(t, writes, 1)
	require.JSONEq(t, `{"compaction":{"buffer":"2%"}}`, string(writes[0].ManagedConfig().Content))
	require.Empty(t, ui.WarnCalls)

	require.NoError(t, ClearSession(key))
	writes, ui = analyseWrites()
	require.Empty(t, writes, "no baseline, no strict write-back")
	require.Len(t, ui.WarnCalls, 1)
}

// writeShareSnippet writes the snippet the recorded baseline was provisioned
// from.
func writeShareSnippet(t *testing.T) {
	t.Helper()
	dir := filepath.Join(configpaths.Get().UserConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	testutil.WriteFile(t, dir, "opencode.jsonc", `{"share":"manual"}`)
}

func managedConfigWrites(findings []analyser.Finding) []analyser.Write {
	var writes []analyser.Write
	for _, finding := range findings {
		for _, write := range finding.Writes {
			if write.ManagedConfig() != nil {
				writes = append(writes, write)
			}
		}
	}
	return writes
}

type integrationReviewCase struct {
	name, newer, location              string
	otherSnippet, duringReview, accept bool
}

func (tc integrationReviewCase) installNewer(t *testing.T, paths configpaths.ConfigPaths, host string, key state.Key) {
	t.Helper()
	switch tc.location {
	case "project":
		dir := filepath.Join(paths.ProjectConfigDir(), key.Agent)
		require.NoError(t, os.MkdirAll(dir, 0o700))
		testutil.WriteFile(t, dir, "opencode.jsonc", tc.newer)
	case "home":
		testutil.WriteFile(t, paths.UserConfigDir(), "sibling.json", tc.newer)
		testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml",
			"home:\n  .config/opencode/opencode.json:\n    source: sibling.json\n")
	case "drop-in", "latent-drop-in":
		testutil.WriteFile(t, host, ".config/opencode/opencode.json", tc.newer)
		if tc.duringReview {
			testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml", "provision-host-config: true\n")
		}
	case "env":
		testutil.WriteFile(t, paths.UserConfigDir(), "env", tc.newer)
	default:
		scope := configpaths.ConfigScope{
			Kind: configpaths.ScopePerSlugUser,
			Dir:  paths.UserSlugConfigDir(key.Slug),
		}
		name := "opencode.jsonc"
		if tc.otherSnippet {
			name = "opencode-extra.jsonc"
		}
		testutil.WriteFile(t, scope.AgentConfigDir(key.Agent), name, tc.newer)
	}
}

func TestStrictWriteBackRequiresConsentToProvisionReviewedIntegrations(t *testing.T) {
	for _, tc := range []integrationReviewCase{
		{name: "skip"},
		{name: "apply", accept: true},
		{name: "current plugin", newer: `{"plugins":["existing@1.2.3"]}`},
		{name: "current legacy plugin", newer: `{"plugin":["existing@1.2.3"]}`},
		{name: "current native server", newer: `{"mcp":{"servers":{"configured":{"type":"remote","url":"https://existing.example/mcp"}}}}`},
		{name: "current legacy server in the merge", newer: `{"mcp":{"context7":{"type":"remote","url":"https://existing.example/mcp"}}}`, otherSnippet: true},
		{name: "legacy plugin in another snippet", newer: `{"plugin":["existing@1.2.3"]}`, otherSnippet: true},
		{name: "plugin added during review", newer: `{"plugin":["existing@1.2.3"]}`, duringReview: true, accept: true},
		{name: "server snippet added during review", newer: `{"mcp":{"context7":{"type":"remote","url":"https://existing.example/mcp"}}}`, otherSnippet: true, duringReview: true, accept: true},
		{name: "higher precedence empty plugins during review", newer: `{"plugins":[]}`, location: "project", duringReview: true, accept: true},
		{name: "home source appears during review", newer: `{"plugins":["existing@1.2.3"]}`, location: "home", duringReview: true, accept: true},
		{name: "existing home source", newer: `{}`, location: "home"},
		{name: "host drop-in sibling", newer: `{}`, location: "drop-in"},
		{name: "latent host sibling", newer: `{}`, location: "latent-drop-in"},
		{name: "host sibling appears and drop-in is enabled during review", newer: `{}`, location: "latent-drop-in", duringReview: true, accept: true},
		{name: "explicit config redirects to an alternate home file", newer: `OPENCODE_CONFIG=/home/dev/alternate.json`, location: "env"},
		{name: "explicit config redirect appears during review", newer: `OPENCODE_CONFIG=/home/dev/alternate.json`, location: "env", duringReview: true, accept: true},
		{name: "inline config override", newer: `OPENCODE_CONFIG_CONTENT={}`, location: "env"},
		{name: "alternate config directory", newer: `OPENCODE_CONFIG_DIR=/home/dev/alternate`, location: "env"},
		{name: "alternate config directory appears during review", newer: `OPENCODE_CONFIG_DIR=/home/dev/alternate`, location: "env", duringReview: true, accept: true},
		{name: "alternate XDG config root", newer: `XDG_CONFIG_HOME=/home/dev/alternate`, location: "env"},
		{name: "alternate home", newer: `HOME=/home/dev/alternate`, location: "env"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			const configPath = ".config/opencode/opencode.jsonc"
			initial := `{"share":"manual","mcp":{"servers":{}}}`
			if tc.newer != "" {
				initial = `{"share":"manual","mcp":{}}`
			}
			const candidate = `{"share":"manual","mcp":{"servers":{"context7":{"type":"remote","url":"https://mcp.context7.com/mcp","oauth":false}}},"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`
			key := state.Key{Slug: "proj", Agent: "opencode2"}
			paths := configpaths.Get()
			host, err := paths.UserHomeDir()
			require.NoError(t, err)
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(host, configPath)), 0o700))
			testutil.WriteFile(t, host, configPath, initial)
			//exhaustruct:ignore // select the strict transfer of one host file
			_, err = firstrun.SeedFromHost(firstrun.Facts{
				Agent:          key.Agent,
				Slug:           key.Slug,
				StrictTransfer: true,
				HostFiles:      []string{filepath.Join(host, configPath)},
			}, paths, host, firstrun.SeedOptions{})
			require.NoError(t, err)
			profile, ok := agent.Lookup(key.Agent)
			require.True(t, ok)
			if tc.location == "project" {
				dir := filepath.Join(paths.UserConfigDir(), profile.ConfigDirName())
				require.NoError(t, os.MkdirAll(dir, 0o700))
				testutil.WriteFile(t, dir, "opencode.jsonc", tc.newer)
			}
			if tc.location == "env" {
				testutil.WriteFile(t, paths.UserConfigDir(), "config.yaml",
					"home:\n  alternate.json:\n    source: sibling.json\n")
				testutil.WriteFile(t, paths.UserConfigDir(), "sibling.json", `{"plugins":["existing@1.2.3"]}`)
			}
			provisionHostConfig := tc.location == "drop-in"
			ui := &termiotest.Mock{IsInteractiveResult: true}
			load := func() *reprovision.ConfigFiles {
				t.Helper()
				files, err := reprovision.LoadConfigFilesForHost(agent.Resolve(profile), key.Slug,
					host, reprovision.VMHomeDir, termio.DiscardLogger(), provisionHostConfig)
				require.NoError(t, err)
				return files
			}
			provisioned := load()
			if tc.location == "project" {
				initial = `{"share":"manual","mcp":{},"plugins":[]}`
			}
			require.JSONEq(t, initial, string(provisioned.Merged))
			//exhaustruct:ignore // a run that has not continued a session
			run := &Run{}
			require.NoError(t, run.RecordManagedBaseline(key,
				map[string][]byte{provisioned.MergedPath: provisioned.Merged}, true, drawGeneration(t, key),
				opencode2WriteBack(t), nil))
			home := t.TempDir()
			require.NoError(t, reprovision.Materialize(provisioned, reprovision.VMHomeDir, home))
			testutil.WriteFile(t, home, configPath, candidate)
			want := initial
			if tc.newer != "" && !tc.duringReview {
				tc.installNewer(t, paths, host, key)
				want = string(load().Merged)
			}
			originalRead := readBack
			t.Cleanup(func() { readBack = originalRead })
			readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
				//exhaustruct:ignore // only the changed config matters here
				return readback.ReadBack{ConfigPaths: []string{configPath}, Changed: []string{configPath}}, nil
			}
			prompts := 0
			ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
				prompts++
				require.Contains(t, prompt, "remote MCP server at https://mcp.context7.com/mcp")
				require.Contains(t, prompt, "executable plugin @fro.bot/opencode-plugin@0.1.0")
				require.Equal(t, choices[0].Key, defaultKey)
				if tc.duringReview && prompts == 1 {
					tc.installNewer(t, paths, host, key)
					provisionHostConfig = tc.location == "latent-drop-in"
					want = string(load().Merged)
				}
				if tc.accept || tc.newer != "" {
					if prompts == 1 {
						return choices[1].Key, nil
					}
					return choices[0].Key, nil
				}
				return defaultKey, nil
			}
			ui.InputFn = func(string, string) (string, error) { return "1-2", nil }
			//exhaustruct:ignore // a strict analysis of one changed config
			summary, err := analyse(t.Context(), Analysis{
				Key: key, Slug: key.Slug, Agent: key.Agent, Paths: paths, Home: home, StrictTransfer: true,
			}, ui, options.ModeRun, nil, reviewScope{acceptAll: true, repeatable: false})
			require.NoError(t, err)
			if tc.newer != "" && !tc.duringReview {
				require.Zero(t, prompts, "an addition must not be offered over a current integration")
				require.Empty(t, summary.Results)
				require.Len(t, ui.WarnCalls, 1)
				switch {
				case tc.location == "home" || tc.location == "drop-in" || tc.location == "latent-drop-in":
					require.Contains(t, ui.WarnCalls[0], "separately provisioned `opencode.json`")
				case tc.location == "env":
					name, _, _ := strings.Cut(tc.newer, "=")
					require.Contains(t, ui.WarnCalls[0], "config override `"+name+"`")
					require.NotContains(t, ui.WarnCalls[0], tc.newer)
				case tc.name == "current legacy plugin":
					require.Contains(t, ui.WarnCalls[0], "already sets `plugin`")
				default:
					require.Contains(t, ui.WarnCalls[0], "current agent config already sets")
				}
			} else {
				wantPrompts := 1
				if tc.accept || tc.newer != "" {
					wantPrompts = 2 // Change, then accept the selected parts.
				}
				require.Equal(t, wantPrompts, prompts, "Save all still asks about the integration group")
				require.Len(t, summary.Results, 1)
			}
			if tc.duringReview {
				require.Equal(t, learnapply.OutcomeFailed, summary.Results[0].Outcome)
				require.Contains(t, summary.Results[0].Err,
					"the agent-written config changed while you were deciding")
			}
			if tc.accept && tc.newer == "" {
				want = candidate
			}
			fresh := t.TempDir()
			require.NoError(t, reprovision.Materialize(load(), reprovision.VMHomeDir, fresh))
			content, err := os.ReadFile(filepath.Join(fresh, configPath))
			require.NoError(t, err)
			require.JSONEq(t, want, string(content))
			siblingPath := filepath.Join(fresh, ".config/opencode/opencode.json")
			switch tc.location {
			case "home":
				sibling, err := os.ReadFile(siblingPath)
				require.NoError(t, err)
				require.JSONEq(t, tc.newer, string(sibling))
			case "drop-in":
				require.NoFileExists(t, siblingPath)
			}
		})
	}
}

// strictSession records a strict session's baseline for a home whose config
// the session changed, and returns its key and home.
func strictSession(t *testing.T) (state.Key, string) {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	const configPath = ".config/opencode/opencode.jsonc"
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(home, configPath)), 0o750))
	testutil.WriteFile(t, home, configPath, `{"share":"manual","compaction":{"buffer":"2%"}}`)
	writeShareSnippet(t)
	origRead, origApply := readBack, applyFindings
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		//exhaustruct:ignore // only the changed config matters here
		return readback.ReadBack{ConfigPaths: []string{configPath}, Changed: []string{configPath}}, nil
	}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}
	require.NoError(t, run.RecordManagedBaseline(key,
		map[string][]byte{"/home/dev/" + configPath: []byte(`{"share":"manual"}`)}, true, drawGeneration(t, key),
		opencode2WriteBack(t), nil))
	return key, home
}

// TestAnalyseHoldsTheStrictComparisonUntilTheWrite pins the commit-time check:
// the applier saves a strict write-back only while the baseline its findings
// were derived from still holds, under the baseline lock, so a provisioning
// during the review that drops it revokes the save.
func TestAnalyseHoldsTheStrictComparisonUntilTheWrite(t *testing.T) {
	key, home := strictSession(t)
	lockPath := filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName)
	var hold func() (func(), error)
	applyFindings = func(findings []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
		require.Len(t, managedConfigWrites(findings), 1)
		hold = opts.HoldComparison
		return nil
	}

	//exhaustruct:ignore // a strict analysis of one changed config
	_, err := Analyse(context.Background(), Analysis{
		Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
	}, &termiotest.Mock{}, options.ModeRun, nil)
	require.NoError(t, err)
	require.NotNil(t, hold)

	release, err := hold()
	require.NoError(t, err, "an unchanged comparison holds")
	lockFile, err := os.Open(lockPath)
	require.NoError(t, err)
	defer lockFile.Close()
	require.True(t, hostlock.IsContention(hostlock.ExclusiveNonBlocking(lockFile)),
		"the comparison is held under the baseline lock")
	release()

	_, err = GuardProvisioning(key, opencode2WriteBack(t), provisioning(`{"share":"manual"}`, true))
	require.NoError(t, err, "a matching provisioning keeps the baseline")
	release, err = hold()
	require.NoError(t, err, "and so the comparison")
	release()

	_, err = GuardProvisioning(key, opencode2WriteBack(t), provisioning(`{"share":"auto"}`, true))
	require.ErrorIs(t, err, ErrManagedBaselineChanged)
	_, err = hold()
	require.ErrorIs(t, err, learnapply.ErrComparisonChanged, "a provisioning that dropped the baseline revokes it")
}

func TestAnalyseRevokesTheStrictComparisonOfABaselineRemovedOrUnlockable(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, key state.Key){
		"a removed baseline": func(t *testing.T, key state.Key) {
			t.Helper()
			require.NoError(t, deleteManagedBaseline(key))
		},
		"a replaced baseline": func(t *testing.T, key state.Key) {
			t.Helper()
			require.NoError(t, recordBaseline(key, transfer.EffectFingerprint{}))
		},
		"a lock it cannot take": func(t *testing.T, key state.Key) {
			t.Helper()
			lockPath := filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName)
			require.NoError(t, os.Remove(lockPath))
			blockPath(t, lockPath)
		},
	} {
		t.Run(name, func(t *testing.T) {
			key, home := strictSession(t)
			var hold func() (func(), error)
			applyFindings = func(_ []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
				hold = opts.HoldComparison
				return nil
			}
			//exhaustruct:ignore // a strict analysis of one changed config
			_, err := Analyse(context.Background(), Analysis{
				Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
			}, &termiotest.Mock{}, options.ModeRun, nil)
			require.NoError(t, err)

			change(t, key)
			release, err := hold()

			require.Error(t, err)
			require.Nil(t, release)
			if lockFile, openErr := os.Open(
				filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName)); openErr == nil {
				defer lockFile.Close()
				require.NoError(t, hostlock.ExclusiveNonBlocking(lockFile), "a failed hold releases the lock")
			}
		})
	}
}

func TestAnalyseReportsABaselineLockItCannotTakeAtCommit(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	blockPath(t, filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName))
	//exhaustruct:ignore // only the key and the compared baseline matter
	analysis := Analysis{Key: key, ManagedBaseline: transfer.EffectFingerprint{}}

	_, err := analysis.holdComparison(context.Background())

	require.ErrorContains(t, err, "lock the managed config baseline")
	require.NotErrorIs(t, err, learnapply.ErrComparisonChanged)
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
}

// TestAnalyseRevokesTheComparisonOfAnEmptyBaselineRemovedMeanwhile pins that
// a removed baseline revokes the comparison also when it recorded no setting.
func TestAnalyseRevokesTheComparisonOfAnEmptyBaselineRemovedMeanwhile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // only the key and the compared baseline matter
	analysis := Analysis{Key: key, ManagedBaseline: transfer.EffectFingerprint{}}

	_, err := analysis.holdComparison(context.Background())

	require.ErrorIs(t, err, learnapply.ErrComparisonChanged)
}

// TestAnalyseKeepsASessionWhoseBaselineCannotBeRead pins that a baseline that
// exists but cannot be read fails the analysis, which keeps a replayed
// session for a retry, rather than reading as no baseline.
func TestAnalyseKeepsASessionWhoseBaselineCannotBeRead(t *testing.T) {
	key, home := strictSession(t)
	require.NoError(t, os.Remove(managedBaselinePath(key)))
	blockPath(t, managedBaselinePath(key))
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		t.Fatal("nothing is applied")
		return nil
	}

	//exhaustruct:ignore // a strict analysis of one changed config
	_, err := Analyse(context.Background(), Analysis{
		Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
	}, &termiotest.Mock{}, options.ModeRun, nil)

	require.ErrorContains(t, err, "read the managed config baseline")
	require.NotErrorIs(t, err, ErrManagedBaselineMissing)
}

// TestAnalyseReportsABaselineItCannotReadAtCommit pins that a baseline the
// commit-time check cannot read fails the save, which a replayed session
// retries, rather than reading as a changed comparison.
func TestAnalyseReportsABaselineItCannotReadAtCommit(t *testing.T) {
	key, home := strictSession(t)
	var hold func() (func(), error)
	applyFindings = func(_ []analyser.Finding, opts learnapply.ApplyOptions) []learnapply.ApplyResult {
		hold = opts.HoldComparison
		return nil
	}
	//exhaustruct:ignore // a strict analysis of one changed config
	_, err := Analyse(context.Background(), Analysis{
		Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
	}, &termiotest.Mock{}, options.ModeRun, nil)
	require.NoError(t, err)
	writeGeneration(t, key, "not a number")

	release, err := hold()

	require.ErrorContains(t, err, "read the provisioning generation")
	require.NotErrorIs(t, err, learnapply.ErrComparisonChanged)
	require.Nil(t, release)
	lockFile, err := os.Open(filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName))
	require.NoError(t, err)
	defer lockFile.Close()
	require.NoError(t, hostlock.ExclusiveNonBlocking(lockFile), "a failed hold releases the lock")
}

// TestAnalyseFailsOnAPerSlugConfigItCannotRead pins that a per-slug managed
// config the strict analysis cannot read fails it, which keeps a replayed
// session for a retry.
func TestAnalyseFailsOnAPerSlugConfigItCannotRead(t *testing.T) {
	key, home := strictSession(t)
	scope := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser,
		Dir:  configpaths.Get().UserSlugConfigDir("proj"),
	}
	dir := scope.AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.Symlink("opencode.jsonc", filepath.Join(dir, "opencode.jsonc")))
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		t.Fatal("nothing is applied")
		return nil
	}

	//exhaustruct:ignore // a strict analysis of one changed config
	_, err := Analyse(context.Background(), Analysis{
		Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
	}, &termiotest.Mock{}, options.ModeRun, nil)

	require.ErrorContains(t, err, "read the managed agent config")
	require.ErrorIs(t, err, syscall.ELOOP)
}

// TestAnalyseTakesNoBaselineLockForAnAgentWithoutAWriteBackPolicy pins that the
// strict switch adds the baseline lock only for an agent the strict write-back
// covers.
func TestAnalyseTakesNoBaselineLockForAnAgentWithoutAWriteBackPolicy(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := state.Key{Slug: "proj", Agent: "claude"}
	blockPath(t, filepath.Join(state.ProjectVMLockDir(key), managedBaselineLockName))
	origRead, origApply := readBack, applyFindings
	t.Cleanup(func() { readBack, applyFindings = origRead, origApply })
	readBack = func(string, string, readback.Manifest) (readback.ReadBack, error) {
		return readback.ReadBack{}, nil
	}
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult { return nil }

	//exhaustruct:ignore // only the agent and the switch matter
	_, err := Analyse(context.Background(), Analysis{
		Key: key, Slug: "proj", Agent: "claude", Paths: configpaths.Get(), StrictTransfer: true,
	}, &termiotest.Mock{}, options.ModeRun, nil)

	require.NoError(t, err)
}

// TestAnalyseStopsTheStrictAnalysisOnACancelledContext pins that neither the
// analysis nor the commit-time check proceeds once the review is cancelled.
func TestAnalyseStopsTheStrictAnalysisOnACancelledContext(t *testing.T) {
	key, home := strictSession(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	applyFindings = func([]analyser.Finding, learnapply.ApplyOptions) []learnapply.ApplyResult {
		t.Fatal("nothing is applied")
		return nil
	}

	//exhaustruct:ignore // a strict analysis of one changed config
	_, err := Analyse(cancelled, Analysis{
		Key: key, Slug: "proj", Agent: "opencode2", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
	}, &termiotest.Mock{}, options.ModeRun, nil)
	require.ErrorIs(t, err, context.Canceled)

	//exhaustruct:ignore // only the key and the compared baseline matter
	analysis := Analysis{Key: key, ManagedBaseline: transfer.EffectFingerprint{}}
	release, err := analysis.holdComparison(cancelled)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, release)
}

const (
	savedKey      = "sk-ant-abc123def456ghi789"
	otherKey      = "sk-ant-zzz999yyy888xxx777"
	claudeConfig  = ".claude/settings.json"
	openCodeJSONC = ".config/opencode/opencode.jsonc"
	openCodeEnv   = ".config/opencode/.env"
)

// strictSave is one strict session of agentName whose home holds files and
// whose baseline is empty apart from baseline.
type strictSave struct {
	analysis Analysis
	ui       *termiotest.Mock
	prompts  int
	accept   bool
}

func newStrictSave(t *testing.T, agentName, baseline string, files map[string]string) *strictSave {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	for path, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.Dir(path)), 0o750))
		testutil.WriteFile(t, home, path, content)
	}
	policy, ok := transfer.WriteBackPolicyFor(agentName)
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(baseline), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	readBackState, err := readback.Read(home, agentName, readback.Manifest{})
	require.NoError(t, err)
	save := &strictSave{
		//exhaustruct:ignore // a strict session without an observation
		analysis: Analysis{
			Slug: "proj", Agent: agentName, Paths: configpaths.Get(), Home: home, StrictTransfer: true,
			ReadBack: readBackState, ManagedBaseline: fingerprint, ManagedBaselineMembers: []string{},
		},
		ui:      &termiotest.Mock{IsInteractiveResult: true},
		prompts: 0,
		accept:  true,
	}
	save.ui.SelectFn = func(_ string, choices []termio.Choice, defaultKey string) (string, error) {
		save.prompts++
		if save.accept {
			return choices[0].Key, nil
		}
		return defaultKey, nil
	}
	return save
}

func TestManagedConfigSelectionLeavesOutADependentPartAndShowsSelectionAgain(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{
		openCodeJSONC: `{"provider":{"custom":{"models":{"mymodel":{}}}},` +
			`"model":"custom/mymodel","compaction":{"auto":true}}`,
	})
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	var prompts []string
	answers := []string{"c", "a", "a"}
	save.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		if len(answers) == 0 {
			return "", errors.New("unexpected selection prompt")
		}
		answer := answers[0]
		answers = answers[1:]
		return answer, nil
	}
	inputs := []string{"2"}
	save.ui.InputFn = func(string, string) (string, error) {
		if len(inputs) == 0 {
			return "", errors.New("unexpected input prompt")
		}
		input := inputs[0]
		inputs = inputs[1:]
		return input, nil
	}

	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, false, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.Len(t, prompts, 3)
	require.Contains(t, prompts[2],
		"`model` cannot stay without `provider.custom`, so it is left out too.")
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.JSONEq(t, `{"compaction":{"auto":true}}`, string(managed.Content))
}

func TestManagedConfigSelectionLeavesOutEveryPartThatNeedsTheSameMissingPart(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{
		openCodeJSONC: `{"provider":{"custom":{"models":{"m1":{},"m2":{}}}},` +
			`"model":"custom/m1","small_model":"custom/m2","compaction":{"auto":true}}`,
	})
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	var prompts []string
	answers := []string{"c", "a", "a"}
	save.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		if len(answers) == 0 {
			return "", errors.New("unexpected selection prompt")
		}
		answer := answers[0]
		answers = answers[1:]
		return answer, nil
	}
	inputs := []string{"2 4"}
	save.ui.InputFn = func(string, string) (string, error) {
		if len(inputs) == 0 {
			return "", errors.New("unexpected input prompt")
		}
		input := inputs[0]
		inputs = inputs[1:]
		return input, nil
	}

	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, false, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.Len(t, prompts, 3)
	require.Contains(t, prompts[2],
		"`model` cannot stay without `provider.custom`, so it is left out too.")
	require.Contains(t, prompts[2],
		"`small_model` cannot stay without `provider.custom`, so it is left out too.")
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.JSONEq(t, `{"compaction":{"auto":true}}`, string(managed.Content))
}

func TestManagedConfigSelectionReDerivationPrintsWarningsOnce(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{
		openCodeJSONC: `{"compaction":{"auto":true},"share":"manual"}`,
	})
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.Len(t, save.ui.WarnCalls, 1)

	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, false, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.NotNil(t, selected)
	require.Len(t, save.ui.WarnCalls, 1)
}

func TestManagedConfigSelectionSaveAllKeepsAskedClaudeRuleOutByDefault(t *testing.T) {
	save := newStrictSave(t, "claude-code", `{"model":"sonnet"}`, map[string]string{
		claudeConfig: `{"model":"opus","permissions":{"allow":["Bash(npm test:*)"]}}`,
	})
	claudeScope := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser, Dir: save.analysis.Paths.UserSlugConfigDir("proj"),
	}
	claudeDir := claudeScope.AgentConfigDir("claude")
	require.NoError(t, os.MkdirAll(claudeDir, 0o700))
	testutil.WriteFile(t, claudeDir, "settings.json", `{"model":"sonnet"}`)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)

	prompts := 0
	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		prompts++
		require.Contains(t, prompt, "model")
		require.Contains(t, prompt, "permissions.allow")
		require.Equal(t, choices[0].Key, defaultKey)
		return defaultKey, nil
	}
	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, 1, prompts)
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	require.JSONEq(t, `{"model":"opus"}`, string(managed.Content))
	require.NotContains(t, string(managed.Content), "permissions")
}

func newStrictCodexSave(t *testing.T, baseline, candidate string) *strictSave {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	home := t.TempDir()
	const configPath = ".codex/config.toml"
	require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.Dir(configPath)), 0o750))
	testutil.WriteFile(t, home, configPath, candidate)
	policy, ok := transfer.WriteBackPolicyFor("codex")
	require.True(t, ok)
	document, err := configdecode.ParseTransfer(configdecode.FormatTOML, []byte(baseline), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(policy, document)
	require.NoError(t, err)
	readBackState, err := readback.Read(home, "codex", readback.Manifest{})
	require.NoError(t, err)
	writeSnippet := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser, Dir: configpaths.Get().UserSlugConfigDir("proj"),
	}.AgentConfigDir("codex")
	require.NoError(t, os.MkdirAll(writeSnippet, 0o700))
	testutil.WriteFile(t, writeSnippet, "config.toml", baseline)
	return &strictSave{
		//exhaustruct:ignore // a strict session without an observation
		analysis: Analysis{
			Slug: "proj", Agent: "codex", Paths: configpaths.Get(), Home: home, StrictTransfer: true,
			ReadBack: readBackState, ManagedBaseline: fingerprint, ManagedBaselineMembers: []string{configPath},
		},
		ui:      &termiotest.Mock{IsInteractiveResult: true},
		prompts: 0,
		accept:  true,
	}
}

func TestManagedConfigSelectionSaveAllKeepsAskedCodexSecuritySettingsOutByDefault(t *testing.T) {
	const baseline = `model = "gpt-5"
sandbox_mode = "danger-full-access"
`
	const candidate = `model = "gpt-5.6"
sandbox_mode = "workspace-write"
web_search = "live"
`
	save := newStrictCodexSave(t, baseline, candidate)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)

	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		save.prompts++
		require.Contains(t, prompt, "model")
		require.Contains(t, prompt, "sandbox_mode, web_search")
		require.Contains(t, prompt, "Leave out:")
		require.Equal(t, choices[0].Key, defaultKey)
		return defaultKey, nil
	}
	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, 1, save.prompts)
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Equal(t, "danger-full-access", saved["sandbox_mode"], "the asked change is left out")
	require.NotContains(t, saved, "web_search")
}

func TestManagedConfigSelectionSaveAllKeepsAskedCodexApprovalPolicyNeverOutByDefault(t *testing.T) {
	const baseline = `model = "gpt-5"
approval_policy = "on-request"
`
	const candidate = `model = "gpt-5.6"
approval_policy = "never"
`
	save := newStrictCodexSave(t, baseline, candidate)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)

	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		save.prompts++
		require.Contains(t, prompt, "model")
		require.Contains(t, prompt, "approval_policy")
		require.Contains(t, prompt, "codex then runs commands without asking")
		require.Contains(t, prompt, "Leave out:")
		require.Equal(t, choices[0].Key, defaultKey)
		return defaultKey, nil
	}
	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, 1, save.prompts)
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Equal(t, "on-request", saved["approval_policy"], "the asked change is left out")
}

// TestManagedConfigSelectionSaveAllKeepsAskedCodexSwitchesOutByDefault pins
// that Save all leaves the codex model_provider, active-profile, and
// profiles-table asks out, that each is its own asked line with the old and new
// target, and that a model changed in the same session stays in the joined
// part with the switch.
func TestManagedConfigSelectionSaveAllKeepsAskedCodexSwitchesOutByDefault(t *testing.T) {
	for name, test := range map[string]struct {
		description string
		baseline    string
		candidate   string
		saved       func(t *testing.T, saved map[string]any)
	}{
		"model_provider switch": {
			description: "moving the model from corp to dove; prompts and code then go to dove",
			baseline: `model = "gpt-5"
model_provider = "corp"
model_reasoning_effort = "low"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[model_providers.dove]
base_url = "https://dove.example/v1"
`,
			candidate: `model = "gpt-5"
model_provider = "dove"
model_reasoning_effort = "high"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[model_providers.dove]
base_url = "https://dove.example/v1"
`,
			saved: func(t *testing.T, saved map[string]any) {
				require.Equal(t, "high", saved["model_reasoning_effort"], "a preselected change saves")
				require.Equal(t, "gpt-5", saved["model"])
				require.Equal(t, "corp", saved["model_provider"], "the asked change is left out")
			},
		},
		"active profile switch": {
			description: "switching the active profile from work to home",
			baseline: `model = "gpt-5"
profile = "work"
model_reasoning_effort = "low"
[profiles.work]
model = "gpt-5"
`,
			candidate: `model = "gpt-5"
profile = "home"
model_reasoning_effort = "high"
[profiles.work]
model = "gpt-5"
`,
			saved: func(t *testing.T, saved map[string]any) {
				require.Equal(t, "high", saved["model_reasoning_effort"], "a preselected change saves")
				require.Equal(t, "work", saved["profile"], "the asked change is left out")
			},
		},
		"profiles table": {
			description: "the profiles table (each profile's model and provider settings)",
			baseline: `model = "gpt-5"
profile = "work"
model_reasoning_effort = "low"
[profiles.work]
model = "gpt-5"
`,
			candidate: `model = "gpt-5"
profile = "work"
model_reasoning_effort = "high"
[profiles.work]
model = "gpt-5.6"
`,
			saved: func(t *testing.T, saved map[string]any) {
				require.Equal(t, "high", saved["model_reasoning_effort"], "a preselected change saves")
				profiles := saved["profiles"].(map[string]any)["work"].(map[string]any)
				require.Equal(t, "gpt-5", profiles["model"], "the asked change is left out")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictCodexSave(t, test.baseline, test.candidate)
			findings, err := save.analysis.Findings(save.ui)
			require.NoError(t, err)
			require.Len(t, findings, 1)
			require.True(t, findings[0].AlwaysAsk)

			save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
				save.prompts++
				require.Contains(t, prompt, "model")
				require.Contains(t, prompt, test.description)
				require.Contains(t, prompt, "Leave out:")
				require.Equal(t, choices[0].Key, defaultKey)
				return defaultKey, nil
			}
			selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

			require.NoError(t, err)
			require.True(t, accepted)
			require.Equal(t, 1, save.prompts)
			managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
			require.NotNil(t, managed)
			saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
			require.NoError(t, err)
			test.saved(t, saved)
		})
	}
}

// TestManagedConfigSelectionSwitchesAnAskedCodexModelProviderSwitchOn pins that
// switching the asked provider switch on writes it whole with its joined model,
// and that the saved model passes the launch-config checks the consented switch
// carries.
func TestManagedConfigSelectionSwitchesAnAskedCodexModelProviderSwitchOn(t *testing.T) {
	const baseline = `model = "gpt-5"
model_provider = "corp"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[model_providers.dove]
base_url = "https://dove.example/v1"
`
	const candidate = `model = "gpt-5.6"
model_provider = "dove"
[model_providers.corp]
base_url = "https://llm.corp.example/v1"
[model_providers.dove]
base_url = "https://dove.example/v1"
`
	save := newStrictCodexSave(t, baseline, candidate)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)

	var prompts int
	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		prompts++
		if prompts == 1 {
			require.Contains(t, prompt, "moving the model from corp to dove")
			return saveSelectionChange, nil
		}
		require.Equal(t, saveSelectionAccept, defaultKey)
		return defaultKey, nil
	}
	save.ui.InputFn = func(string, string) (string, error) { return "1", nil }

	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	require.Equal(t, 2, prompts)
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	require.Equal(t, "dove", saved["model_provider"])
}

// TestManagedConfigSelectionSwitchesAnAskedCodexProfilesTableOn pins that
// switching the profiles-table ask on writes the changed entries.
func TestManagedConfigSelectionSwitchesAnAskedCodexProfilesTableOn(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
[profiles.home]
model = "gpt-4"
`
	const candidate = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5.6"
[profiles.home]
model = "gpt-4"
`
	save := newStrictCodexSave(t, baseline, candidate)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)

	var prompts int
	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		prompts++
		if prompts == 1 {
			require.Contains(t, prompt, "the profiles table (each profile's model and provider settings)")
			return saveSelectionChange, nil
		}
		return defaultKey, nil
	}
	save.ui.InputFn = func(string, string) (string, error) { return "1", nil }

	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
	require.NoError(t, err)
	profiles := saved["profiles"].(map[string]any)["work"].(map[string]any)
	require.Equal(t, "gpt-5.6", profiles["model"])
}

// TestManagedConfigSelectionSwitchesAnAskedCodexProfileSwitchOn pins that
// switching the profile-switch ask on writes the switched profile.
func TestManagedConfigSelectionSwitchesAnAskedCodexProfileSwitchOn(t *testing.T) {
	const baseline = `model = "gpt-5"
profile = "work"
[profiles.work]
model = "gpt-5"
[profiles.home]
model = "gpt-4.1"
`
	const candidate = `model = "gpt-5"
profile = "home"
[profiles.work]
model = "gpt-5"
[profiles.home]
model = "gpt-4.1"
`
	save := newStrictCodexSave(t, baseline, candidate)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)

	var prompts int
	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		prompts++
		if prompts == 1 {
			require.Contains(t, prompt, "switching the active profile from work to home")
			return saveSelectionChange, nil
		}
		return defaultKey, nil
	}
	save.ui.InputFn = func(string, string) (string, error) { return "1", nil }

	selected, accepted, err := selectManagedConfigParts(save.analysis, save.ui, true, findings[0])

	require.NoError(t, err)
	require.True(t, accepted)
	managed := selected.Writes[len(selected.Writes)-1].ManagedConfig()
	require.NotNil(t, managed)
	saved, err := configdecode.Decode(configdecode.FormatTOML, managed.Content)
	require.NoError(t, err)
	require.Equal(t, "home", saved["profile"])
}

// apply derives the findings and applies them, as the after-run does.
func (save *strictSave) apply(t *testing.T, acceptAll bool) []learnapply.ApplyResult {
	t.Helper()
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	//exhaustruct:ignore // a session proposal
	return learnapply.Apply(findings, learnapply.ApplyOptions{
		Paths: save.analysis.Paths, Slug: "proj", Agent: save.analysis.Agent, UI: save.ui, Mode: options.ModeRun,
		SecretValue: save.analysis.SecretValue(), AcceptAll: acceptAll,
	})
}

func (save *strictSave) secrets() map[string]envsecret.SecretSpec {
	return envsecret.ParseSecretSpecYAML(filepath.Join(save.analysis.Paths.UserSlugConfigDir("proj"),
		configpaths.EnvSecretFileName+".yaml"), termio.DiscardLogger())
}

func (save *strictSave) managedDir() string {
	return configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser,
		Dir:  save.analysis.Paths.UserSlugConfigDir("proj"),
	}.
		AgentConfigDir(
			save.analysis.Agent,
		)
}

func (save *strictSave) managed(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join(save.managedDir(), "opencode.jsonc"))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(content)
}

func opencodeProvider(options string) map[string]string {
	return map[string]string{openCodeJSONC: `{"provider":{"anthropic":{"options":{` + options + `}}}}`}
}

func newKeySession() map[string]string {
	return opencodeProvider(`"apiKey":"` + savedKey + `","baseURL":"https://api.anthropic.com/v1"`)
}

func TestStrictSaveStoresNoSecretOfARefusedConfig(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{"shell":"bash"}`, map[string]string{
		openCodeJSONC: `{"shell":"zsh","provider":{"anthropic":{"options":{"apiKey":"` + savedKey +
			`","baseURL":"https://api.anthropic.com/v1"}}}}`,
	})

	results := save.apply(t, false)

	require.Empty(t, results)
	require.Empty(t, save.secrets())
	require.Empty(t, save.managed(t))
}

func TestStrictSaveStoresTheKeyOfACatalogueProviderWithoutABaseURL(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, opencodeProvider(`"apiKey":"`+savedKey+`"`))

	results := save.apply(t, false)

	require.Len(t, results, 1)
	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0].Note)
	require.Equal(t, savedKey, save.secrets()["ANTHROPIC_API_KEY"].Value)
	require.Equal(t, []string{"api.anthropic.com"}, save.secrets()["ANTHROPIC_API_KEY"].Hosts)
	require.Contains(t, save.managed(t), "${ANTHROPIC_API_KEY}")
	require.NotContains(t, save.managed(t), savedKey)
}

func TestStrictSaveNeedsNoSecretForAnUnchangedLiteralKeyOfClaudeSettings(t *testing.T) {
	const literal = `"env":{"ANTHROPIC_API_KEY":"` + savedKey + `"}`
	save := newStrictSave(t, "claude-code", `{`+literal+`}`,
		map[string]string{claudeConfig: `{` + literal + `,"effortLevel":"high"}`})

	results := save.apply(t, false)

	require.Len(t, results, 1, "%v", save.ui.WarnCalls)
	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0].Note)
	require.Empty(t, save.secrets())
}

func TestStrictSaveDeclinedWritesNeitherSecretNorConfigAlsoUnderSaveAll(t *testing.T) {
	for name, acceptAll := range map[string]bool{"asked": false, "save all": true} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", `{}`, newKeySession())
			save.accept = false

			results := save.apply(t, acceptAll)

			require.Equal(t, 1, save.prompts, "a new key is asked for")
			require.Equal(t, learnapply.OutcomeDeclined, results[0].Outcome)
			require.Empty(t, save.secrets())
			require.Empty(t, save.managed(t))
		})
	}
}

func TestStrictSaveReusesADeclaredSecretOnlyWhenItIsTheSame(t *testing.T) {
	for name, test := range map[string]struct {
		declared string
		outcome  learnapply.Outcome
		config   bool
	}{
		"equal value":     {declared: savedKey, outcome: learnapply.OutcomeApplied, config: true},
		"different value": {declared: otherKey, outcome: learnapply.OutcomeSkipped},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", `{}`, newKeySession())
			require.NoError(t, envsecret.WriteSecretSpec(save.analysis.Paths.UserSlugConfigDir("proj"),
				"ANTHROPIC_API_KEY", envsecret.SecretSpec{
					Value: test.declared, Hosts: []string{"api.anthropic.com"},
					Placeholder: envsecret.PlaceholderFor("ANTHROPIC_API_KEY"),
				}))

			results := save.apply(t, false)

			require.Len(t, results, 1, "%v", save.ui.WarnCalls)
			require.Equal(t, test.outcome, results[0].Outcome, "%+v", results[0].Note)
			require.NotContains(t, results[0].Note, test.declared)
			require.Equal(t, test.declared, save.secrets()["ANTHROPIC_API_KEY"].Value)
			require.Equal(t, test.config, save.managed(t) != "")
		})
	}
}

func TestStrictSaveWritesNeitherForADotenvKeyOfTheSameNameAndAnotherValue(t *testing.T) {
	files := newKeySession()
	files[openCodeEnv] = "ANTHROPIC_API_KEY=" + otherKey + "\n"
	save := newStrictSave(t, "opencode2", `{}`, files)

	results := save.apply(t, false)

	require.Len(t, results, 1, "only the conflict is reported")
	require.Equal(t, learnapply.OutcomeNotApplicable, results[0].Outcome)
	require.Empty(t, save.secrets())
	require.Empty(t, save.managed(t))
	for _, warning := range save.ui.WarnCalls {
		require.NotContains(t, warning, savedKey)
		require.NotContains(t, warning, otherKey)
	}
}

func TestStrictSaveKeepsAndReportsTheSecretOfAFailedConfigWriteAndRetries(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, newKeySession())
	// A dangling link reads as an absent file and cannot be created into.
	require.NoError(t, os.MkdirAll(filepath.Dir(save.managedDir()), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "gone"), save.managedDir()))

	results := save.apply(t, false)

	require.Equal(t, learnapply.OutcomeFailed, results[0].Outcome, "%+v", results[0].Note)
	require.Contains(t, results[0].Note, "ANTHROPIC_API_KEY stays saved")
	require.NotContains(t, results[0].Note, savedKey)
	require.Equal(t, savedKey, save.secrets()["ANTHROPIC_API_KEY"].Value)

	require.NoError(t, os.Remove(save.managedDir()))
	results = save.apply(t, false)

	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0].Note)
	require.Contains(t, save.managed(t), "${ANTHROPIC_API_KEY}")
}

// A key under a setting the session was provisioned with is written by no
// write-back, so the scan has to store it (#1545).
func TestStrictSaveStoresTheKeyOfAProvisionedProviderEntry(t *testing.T) {
	provisioned := newKeySession()[openCodeJSONC]
	for name, test := range map[string]struct {
		session    string
		noBaseline bool
	}{
		"unchanged":               {session: provisioned},
		"another setting changed": {session: `{"compaction":{"buffer":"2%"},` + provisioned[1:]},
		"no baseline (a replay)":  {session: provisioned, noBaseline: true},
	} {
		for path, acceptAll := range map[string]bool{"asked": false, "save all": true} {
			t.Run(name+"/"+path, func(t *testing.T) {
				save := newStrictSave(t, "opencode2", provisioned, map[string]string{openCodeJSONC: test.session})
				if test.noBaseline {
					save.analysis.ManagedBaseline = nil
				}

				save.apply(t, acceptAll)

				require.Equal(t, savedKey, save.secrets()["ANTHROPIC_API_KEY"].Value, "%v", save.ui.WarnCalls)
			})
		}
	}
}

func TestStrictSaveStoresNoProvisionedKeyOfAnEntryTheSessionRedirected(t *testing.T) {
	save := newStrictSave(t, "opencode2", newKeySession()[openCodeJSONC],
		opencodeProvider(`"apiKey":"`+savedKey+`","baseURL":"https://elsewhere.example/v1"`))

	save.apply(t, true)

	require.Empty(t, save.secrets())
}

func TestStrictSaveWritesAClaudeCodeNewProviderWithItsKey(t *testing.T) {
	const secret = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz"
	save := newStrictSave(t, "claude-code", `{}`, map[string]string{
		claudeConfig: `{"model":"opus","env":{"ANTHROPIC_API_KEY":"` + secret + `",` +
			`"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`,
	})
	save.ui.ConfirmResult = true

	results := save.apply(t, false)

	require.Len(t, results, 1, "%v", save.ui.WarnCalls)
	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0].Note)
	spec := save.secrets()["ANTHROPIC_API_KEY"]
	require.Equal(t, secret, spec.Value)
	require.Equal(t, []string{"llm.example.com"}, spec.Hosts)
	require.Equal(t, []string{"x-api-key"}, spec.HeaderFields)
	content, err := os.ReadFile(filepath.Join(
		configpaths.ConfigScope{
			Kind: configpaths.ScopePerSlugUser, Dir: save.analysis.Paths.UserSlugConfigDir("proj"),
		}.AgentConfigDir("claude"), "settings.json",
	))
	require.NoError(t, err)
	require.Contains(t, string(content), "${ANTHROPIC_API_KEY}")
	require.Contains(t, string(content), "https://llm.example.com")
	require.Contains(t, string(content), "opus")
	require.NotContains(t, string(content), secret)
}

func TestStrictSaveDeclinesAClaudeCodeNewProviderWithoutWritingSecretOrConfig(t *testing.T) {
	const secret = "sk-ant-api03-abcdefghijklmnopqrstuvwxyz"
	for name, acceptAll := range map[string]bool{"asked": false, "save all": true} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "claude-code", `{}`, map[string]string{
				claudeConfig: `{"model":"opus","env":{"ANTHROPIC_API_KEY":"` + secret + `",` +
					`"ANTHROPIC_BASE_URL":"https://llm.example.com"}}`,
			})
			save.accept = false
			save.ui.ConfirmResult = true

			results := save.apply(t, acceptAll)

			require.Len(t, results, 1)
			require.Equal(t, learnapply.OutcomeDeclined, results[0].Outcome)
			require.Equal(t, 1, save.prompts, "the new provider is asked for")
			require.Empty(t, save.secrets())
			require.NoFileExists(t, filepath.Join(
				configpaths.ConfigScope{
					Kind: configpaths.ScopePerSlugUser, Dir: save.analysis.Paths.UserSlugConfigDir("proj"),
				}.AgentConfigDir("claude"), "settings.json",
			))
		})
	}
}

func TestStrictSaveWritesANewCodexProviderBesideADeclaredEnvKeyWithItsKey(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	const baseline = `model = "gpt-5"
model_provider = "other"

[model_providers.other]
base_url = "https://llm.other.example/v1"
env_key = "OTHER_KEY"
`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.other]
base_url = "https://llm.other.example/v1"
env_key = "OTHER_KEY"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "` + token + `"
`
	save := newStrictCodexSave(t, baseline, candidate)
	require.NoError(t, envsecret.WriteSecretSpec(
		save.analysis.Paths.UserSlugConfigDir("proj"), "OTHER_KEY",
		envsecret.SecretSpec{
			Value: "other-value", Hosts: []string{"llm.other.example"}, HeaderFields: []string{"authorization"},
		}))
	save.ui.ConfirmResult = true
	save.ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
		return choices[0].Key, nil
	}

	results := save.apply(t, false)

	require.Len(t, results, 1, "%v", save.ui.WarnCalls)
	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0].Note)
	spec := save.secrets()["CORP_API_KEY"]
	require.Equal(t, token, spec.Value)
	require.Equal(t, []string{"llm.corp.example"}, spec.Hosts)
	content, err := os.ReadFile(filepath.Join(save.managedDir(), "config.toml"))
	require.NoError(t, err)
	saved, err := configdecode.Decode(configdecode.FormatTOML, content)
	require.NoError(t, err)
	providers := saved["model_providers"].(map[string]any)
	require.Equal(t, "OTHER_KEY", providers["other"].(map[string]any)["env_key"])
	require.Equal(t, "CORP_API_KEY", providers["corp"].(map[string]any)["env_key"])
}

func TestStrictSaveDeclinesANewCodexProviderBesideADeclaredEnvKeyWithoutWritingSecretOrConfig(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	const baseline = `model = "gpt-5"
model_provider = "other"

[model_providers.other]
base_url = "https://llm.other.example/v1"
env_key = "OTHER_KEY"
`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.other]
base_url = "https://llm.other.example/v1"
env_key = "OTHER_KEY"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "` + token + `"
`
	save := newStrictCodexSave(t, baseline, candidate)
	require.NoError(t, envsecret.WriteSecretSpec(
		save.analysis.Paths.UserSlugConfigDir("proj"), "OTHER_KEY",
		envsecret.SecretSpec{
			Value: "other-value", Hosts: []string{"llm.other.example"}, HeaderFields: []string{"authorization"},
		}))
	save.ui.ConfirmResult = true
	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		if strings.Contains(prompt, "static credential CORP_API_KEY") {
			return choices[0].Key, nil
		}
		return defaultKey, nil
	}

	results := save.apply(t, false)

	require.Len(t, results, 1, "%v", save.ui.WarnCalls)
	require.Equal(t, learnapply.OutcomeDeclined, results[0].Outcome)
	require.NotContains(t, save.secrets(), "CORP_API_KEY", "declining the new provider must not save its token")
	content, err := os.ReadFile(filepath.Join(save.managedDir(), "config.toml"))
	require.NoError(t, err)
	require.Equal(t, baseline, string(content))
}

func TestStrictSaveWritesACodexNewProviderWithItsKey(t *testing.T) {
	const token = "opaque-gateway-value-without-a-shape"
	const baseline = `model = "gpt-5"
`
	const candidate = `model = "gpt-5.6"
model_provider = "corp"

[model_providers.corp]
name = "Corp"
base_url = "https://llm.corp.example/v1"
experimental_bearer_token = "` + token + `"
`
	save := newStrictCodexSave(t, baseline, candidate)
	save.ui.ConfirmResult = true
	save.ui.SelectFn = func(_ string, choices []termio.Choice, _ string) (string, error) {
		return choices[0].Key, nil
	}

	results := save.apply(t, false)

	require.Len(t, results, 1, "%v", save.ui.WarnCalls)
	require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0].Note)
	spec := save.secrets()["CORP_API_KEY"]
	require.Equal(t, token, spec.Value)
	require.Equal(t, []string{"llm.corp.example"}, spec.Hosts)
	require.Equal(t, []string{"authorization"}, spec.HeaderFields)
	content, err := os.ReadFile(filepath.Join(save.managedDir(), "config.toml"))
	require.NoError(t, err)
	require.NotContains(t, string(content), token)
	saved, err := configdecode.Decode(configdecode.FormatTOML, content)
	require.NoError(t, err)
	require.Equal(t, "gpt-5.6", saved["model"])
	providers := saved["model_providers"].(map[string]any)["corp"].(map[string]any)
	require.Equal(t, "CORP_API_KEY", providers["env_key"])
	require.Equal(t, "https://llm.corp.example/v1", providers["base_url"])
}

type strictUnknownSessionCase struct {
	name     string
	fileName string
	newSave  func(t *testing.T) *strictSave
}

func strictUnknownSessions(t *testing.T) []strictUnknownSessionCase {
	t.Helper()
	return []strictUnknownSessionCase{
		{
			name: "opencode2", fileName: "opencode.jsonc",
			newSave: func(t *testing.T) *strictSave {
				return newStrictSave(t, "opencode2", `{}`, map[string]string{
					openCodeJSONC: `{"fooPolicy":{"a":1}}`,
				})
			},
		},
		{
			name: "claude-code", fileName: "settings.json",
			newSave: func(t *testing.T) *strictSave {
				return newStrictSave(t, "claude-code", `{}`, map[string]string{
					claudeConfig: `{"fooPolicy":{"a":1}}`,
				})
			},
		},
		{
			name: "codex", fileName: "config.toml",
			newSave: func(t *testing.T) *strictSave {
				return newStrictCodexSave(t, ``, "[fooPolicy]\na = 1\n")
			},
		},
	}
}

func (save *strictSave) applyWithSelection(t *testing.T, acceptAll bool) []learnapply.ApplyResult {
	t.Helper()
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	//exhaustruct:ignore // a session proposal
	return learnapply.Apply(findings, learnapply.ApplyOptions{
		Paths: save.analysis.Paths, Slug: "proj", Agent: save.analysis.Agent, UI: save.ui, Mode: options.ModeRun,
		SecretValue: save.analysis.SecretValue(), AcceptAll: acceptAll,
		SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
			return selectManagedConfigParts(save.analysis, save.ui, acceptAll, proposal)
		},
	})
}

func (save *strictSave) managedFile(t *testing.T, fileName string) string {
	t.Helper()
	agentDir := save.analysis.Agent
	if agentDir == "claude-code" {
		agentDir = "claude"
	}
	dir := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser, Dir: save.analysis.Paths.UserSlugConfigDir("proj"),
	}.AgentConfigDir(agentDir)
	content, err := os.ReadFile(filepath.Join(dir, fileName))
	if errors.Is(err, fs.ErrNotExist) {
		return ""
	}
	require.NoError(t, err)
	return string(content)
}

func TestStrictSaveOffersUnreviewedSettingsAsChosenLines(t *testing.T) {
	for _, test := range strictUnknownSessions(t) {
		t.Run(test.name+"/save all leaves it out", func(t *testing.T) {
			save := test.newSave(t)
			findings, err := save.analysis.Findings(save.ui)
			require.NoError(t, err)
			require.Len(t, findings, 1, "%v", save.ui.WarnCalls)
			var managed *analyser.ManagedConfigWrite
			for _, write := range findings[0].Writes {
				if managed = write.ManagedConfig(); managed != nil {
					break
				}
			}
			require.NotNil(t, managed)
			require.Len(t, managed.SelectionSettings, 1)
			setting := managed.SelectionSettings[0]
			require.Equal(t, "fooPolicy", setting.Name)
			require.Equal(t, "a table with 1 entry", setting.Shown)
			require.True(t, setting.Asked)
			require.True(t, setting.Selectable)
			require.Contains(t, setting.ConsentDescription, "the agent wrote it")
			require.Contains(t, setting.Value, "a")
			require.True(t, findings[0].AlwaysAsk, "Save all must open the selection for it")

			prompts := 0
			save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
				prompts++
				require.Contains(t, prompt, "fooPolicy")
				require.Contains(t, prompt, "a table with 1 entry")
				require.Contains(t, prompt, "the agent wrote it")
				require.Contains(t, prompt, "Leave out:")
				require.Contains(t, choices, termio.Choice{
					Key: "v", Label: "Show values", Description: "unreviewed ones may contain a password or token",
				})
				return defaultKey, nil
			}

			results := save.applyWithSelection(t, true)

			require.Len(t, results, 1)
			require.Equal(t, learnapply.OutcomeDeclined, results[0].Outcome)
			require.Equal(t, 1, prompts)
			require.Empty(t, save.managedFile(t, test.fileName))
			require.Empty(t, save.secrets())
		})
		t.Run(test.name+"/chosen line is saved", func(t *testing.T) {
			save := test.newSave(t)
			answers := []string{"c", "a"}
			save.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				require.Contains(t, prompt, "fooPolicy")
				answer := answers[0]
				answers = answers[1:]
				return answer, nil
			}
			save.ui.InputFn = func(string, string) (string, error) { return "1", nil }

			results := save.applyWithSelection(t, false)

			require.Len(t, results, 1, "%v", save.ui.WarnCalls)
			require.Equal(t, learnapply.OutcomeApplied, results[0].Outcome, "%+v", results[0])
			saved := save.managedFile(t, test.fileName)
			require.Contains(t, saved, "fooPolicy")
			require.Contains(t, saved, "a")
			require.Empty(t, save.secrets())
		})
		t.Run(test.name+"/decline writes nothing", func(t *testing.T) {
			save := test.newSave(t)
			save.ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				return "n", nil
			}

			results := save.applyWithSelection(t, false)

			require.Len(t, results, 1)
			require.Equal(t, learnapply.OutcomeDeclined, results[0].Outcome)
			require.Empty(t, save.managedFile(t, test.fileName))
			require.Empty(t, save.secrets())
		})
	}
}

// TestStrictSaveLeavesOutAnUnreviewedSettingWhoseSaveWouldLoseATableEntry:
// saving the session's table would drop an entry the per-slug config holds, so
// the setting is not offered: the config keeps its entry, the change is named
// without its value, and no prompt ever prints what only the config holds.
func TestStrictSaveLeavesOutAnUnreviewedSettingWhoseSaveWouldLoseATableEntry(
	t *testing.T,
) {
	const existing = `{"fooPolicy":{"nested":{"kept":"config-held-only"}}}`
	save := newStrictSave(t, "opencode2", existing, map[string]string{
		openCodeJSONC: `{"fooPolicy":{"nested":{"changed":2}}}`,
	})
	require.NoError(t, os.MkdirAll(save.managedDir(), 0o700))
	testutil.WriteFile(t, save.managedDir(), "opencode.jsonc", existing)

	results := save.applyWithSelection(t, false)

	require.Empty(t, results, "%v", save.ui.WarnCalls)
	for _, warning := range save.ui.WarnCalls {
		require.NotContains(t, warning, "config-held-only")
	}
	require.True(t, warnContains(save.ui, "Did not save the changed setting(s) `fooPolicy`"), "%v", save.ui.WarnCalls)
	require.True(t, warnContains(save.ui, "does not save this setting automatically"), "%v", save.ui.WarnCalls)
	require.Empty(t, save.secrets())
	require.JSONEq(t, existing, save.managed(t))
}

func TestStrictSaveShowsAnUnreviewedSettingValueOnlyOnRequest(t *testing.T) {
	save := newStrictSave(t, "opencode2", `{}`, map[string]string{
		openCodeJSONC: `{"fooPolicy":{"a":1}}`,
	})
	answers := []string{"v", "a"}
	var prompts []string
	save.ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		prompts = append(prompts, prompt)
		answer := answers[0]
		answers = answers[1:]
		return answer, nil
	}

	_, _, err := selectManagedConfigParts(save.analysis, save.ui, false, mustManagedConfigFinding(t, save))

	require.NoError(t, err)
	require.Len(t, prompts, 2)
	require.NotContains(t, prompts[0], `"a": 1`)
	require.Contains(t, prompts[1], "Values:")
	require.Contains(t, prompts[1], `fooPolicy = {"a": 1}`)
}

func mustManagedConfigFinding(t *testing.T, save *strictSave) analyser.Finding {
	t.Helper()
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	return findings[0]
}

func TestManagedConfigSelectionSaveAllKeepsAMovedModelOutByDefault(t *testing.T) {
	const baseline = `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o"}`
	save := newStrictSave(t, "opencode2", baseline, map[string]string{
		openCodeJSONC: `{"provider":{"openai":{},"anthropic":{}},"model":"anthropic/claude-fable-5"}`,
	})
	scope := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser, Dir: save.analysis.Paths.UserSlugConfigDir("proj"),
	}
	dir := scope.AgentConfigDir("opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	testutil.WriteFile(t, dir, "opencode.jsonc", baseline)
	findings, err := save.analysis.Findings(save.ui)
	require.NoError(t, err)
	require.Len(t, findings, 1)
	require.True(t, findings[0].AlwaysAsk)

	prompts := 0
	save.ui.SelectFn = func(prompt string, choices []termio.Choice, defaultKey string) (string, error) {
		prompts++
		require.Contains(t, prompt, "moving the model from openai to anthropic")
		require.Contains(t, prompt, "prompts and code then go to anthropic")
		require.Contains(t, prompt, "Leave out:")
		require.NotContains(t, prompt, "Save:")
		require.Equal(t, choices[0].Key, defaultKey)
		return defaultKey, nil
	}

	results := save.applyWithSelection(t, true)

	require.Len(t, results, 1)
	require.Equal(t, learnapply.OutcomeDeclined, results[0].Outcome)
	require.Equal(t, 1, prompts)
	require.JSONEq(t, baseline, save.managed(t))
	require.Empty(t, save.secrets())
}

func TestStrictSaveWritesNothingForAMovedModelInPreviewYesOrWithoutTerminal(t *testing.T) {
	const baseline = `{"provider":{"openai":{},"anthropic":{}},"model":"openai/gpt-4o"}`
	for name, prepare := range map[string]func(*strictSave, *learnapply.ApplyOptions){
		"preview": func(_ *strictSave, opts *learnapply.ApplyOptions) {
			opts.Mode = options.ModePreview
		},
		"assume yes": func(save *strictSave, opts *learnapply.ApplyOptions) {
			save.ui.SetAssumeYes(true)
			save.ui.IsInteractiveResult = false
			opts.UI = save.ui
		},
		"no terminal": func(save *strictSave, opts *learnapply.ApplyOptions) {
			save.ui.IsInteractiveResult = false
			opts.UI = save.ui
		},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", baseline, map[string]string{
				openCodeJSONC: `{"provider":{"openai":{},"anthropic":{}},"model":"anthropic/claude-fable-5"}`,
			})
			scope := configpaths.ConfigScope{
				Kind: configpaths.ScopePerSlugUser, Dir: save.analysis.Paths.UserSlugConfigDir("proj"),
			}
			dir := scope.AgentConfigDir("opencode2")
			require.NoError(t, os.MkdirAll(dir, 0o700))
			testutil.WriteFile(t, dir, "opencode.jsonc", baseline)
			findings, err := save.analysis.Findings(save.ui)
			require.NoError(t, err)
			require.Len(t, findings, 1)
			selected := false
			//exhaustruct:ignore // a session proposal
			opts := learnapply.ApplyOptions{
				Paths: save.analysis.Paths, Slug: "proj", Agent: save.analysis.Agent, UI: save.ui,
				Mode: options.ModeRun, SecretValue: save.analysis.SecretValue(),
				SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
					selected = true
					return proposal, true, nil
				},
			}
			prepare(save, &opts)

			results := learnapply.Apply(findings, opts)

			require.Len(t, results, 1)
			require.Equal(t, learnapply.OutcomeSkipped, results[0].Outcome)
			require.False(t, selected)
			require.JSONEq(t, baseline, save.managed(t))
			require.Empty(t, save.secrets())
		})
	}
}

func TestStrictSaveWritesNothingForAnUnreviewedSettingInPreviewYesOrWithoutTerminal(t *testing.T) {
	for name, prepare := range map[string]func(*strictSave, *learnapply.ApplyOptions){
		"preview": func(save *strictSave, opts *learnapply.ApplyOptions) {
			opts.Mode = options.ModePreview
		},
		"assume yes": func(save *strictSave, opts *learnapply.ApplyOptions) {
			save.ui.SetAssumeYes(true)
			save.ui.IsInteractiveResult = false
			opts.UI = save.ui
		},
		"no terminal": func(save *strictSave, opts *learnapply.ApplyOptions) {
			save.ui.IsInteractiveResult = false
			opts.UI = save.ui
		},
	} {
		t.Run(name, func(t *testing.T) {
			save := newStrictSave(t, "opencode2", `{}`, map[string]string{
				openCodeJSONC: `{"fooPolicy":{"a":1}}`,
			})
			findings, err := save.analysis.Findings(save.ui)
			require.NoError(t, err)
			require.Len(t, findings, 1)
			selected := false
			//exhaustruct:ignore // a session proposal
			opts := learnapply.ApplyOptions{
				Paths: save.analysis.Paths, Slug: "proj", Agent: save.analysis.Agent, UI: save.ui,
				Mode: options.ModeRun, SecretValue: save.analysis.SecretValue(),
				SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
					selected = true
					return proposal, true, nil
				},
			}
			prepare(save, &opts)

			results := learnapply.Apply(findings, opts)

			require.Len(t, results, 1)
			require.Equal(t, learnapply.OutcomeSkipped, results[0].Outcome)
			require.False(t, selected)
			require.Empty(t, save.managedFile(t, "opencode.jsonc"))
			require.Empty(t, save.secrets())
		})
	}
}

func TestStrictSaveRedactsSecretsInsideUnknownTables(t *testing.T) {
	const secret = "sk-ant-api03-hidden-in-unknown-table-123456"
	for _, test := range strictUnknownSessions(t) {
		t.Run(test.name, func(t *testing.T) {
			var save *strictSave
			switch test.name {
			case "opencode2":
				save = newStrictSave(t, "opencode2", `{}`, map[string]string{
					openCodeJSONC: `{"model":"openai/gpt-4o","fooPolicy":{"apiKey":"` + secret + `"}}`,
				})
			case "claude-code":
				save = newStrictSave(t, "claude-code", `{}`, map[string]string{
					claudeConfig: `{"model":"opus","fooPolicy":{"apiKey":"` + secret + `"}}`,
				})
			case "codex":
				save = newStrictCodexSave(t, `model = "gpt-5"`,
					"model = \"gpt-5.6\"\n[fooPolicy]\napi_key = \""+secret+"\"\n")
			}
			findings, err := save.analysis.Findings(save.ui)
			require.NoError(t, err)
			require.Len(t, findings, 1, "%v", save.ui.WarnCalls)
			for _, warning := range save.ui.WarnCalls {
				require.NotContains(t, warning, secret)
			}
			require.Contains(t, strings.Join(save.ui.WarnCalls, "\n"), "fooPolicy")
			managed := findings[0].Writes[len(findings[0].Writes)-1].ManagedConfig()
			require.NotNil(t, managed)
			for _, setting := range managed.SelectionSettings {
				require.NotEqual(t, "fooPolicy", setting.Name)
				require.NotContains(t, setting.Value+setting.Shown, secret)
			}
			require.NotContains(t, string(managed.Content), secret)
		})
	}
}
