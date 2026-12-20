package learn

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/learnapply"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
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
	require.JSONEq(t, `{"share":"manual","compaction":{"buffer":"2%"}}`, string(writes[0].ManagedConfig().Content),
		"without a snippet the write holds the whole checked effect")
	require.Empty(t, ui.WarnCalls)

	require.NoError(t, ClearSession(key))
	writes, ui = analyseWrites()
	require.Empty(t, writes, "no baseline, no strict write-back")
	require.Len(t, ui.WarnCalls, 1)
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
