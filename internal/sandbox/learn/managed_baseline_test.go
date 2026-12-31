package learn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/hostlock"
	"github.com/inoio/agents-sandbox/internal/keypattern"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// testBaseline is the baseline of a unit whose effect is content.
func testBaseline(t *testing.T, content string) transfer.EffectFingerprint {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	fingerprint, err := transfer.FingerprintEffect(opencode2WriteBack(t), document)
	require.NoError(t, err)
	return fingerprint
}

func TestManagedBaselineRoundTrips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	baseline := testBaseline(t, `{"share":"manual"}`)

	require.NoError(t, recordBaseline(k, baseline))
	got, err := ReadManagedBaseline(k)

	require.NoError(t, err)
	require.Equal(t, baseline, got)
	info, err := os.Stat(filepath.Join(state.KeyDir(k), managedBaselineFile))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestManagedBaselineRoundTripsAnEmptyEffect(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}

	require.NoError(t, recordBaseline(k, transfer.EffectFingerprint{}))
	got, err := ReadManagedBaseline(k)

	require.NoError(t, err)
	require.Empty(t, got)
}

func TestReadManagedBaselineRefusesAMissingOrForeignSidecar(t *testing.T) {
	for name, content := range map[string]string{
		"missing":                          "",
		"a later version":                  `{"version":3,"generation":7,"effect":{}}`,
		"the format before the held paths": `{"version":1,"generation":7,"effect":{}}`,
		"malformed":                        `{"version":`,
		"no effect":                        `{"version":2,"generation":7}`,
		"no generation":                    `{"version":2,"effect":{}}`,
		"an earlier provisioning's":        `{"version":2,"generation":6,"effect":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			writeGeneration(t, k, "7")
			if content != "" {
				require.NoError(t, os.MkdirAll(state.KeyDir(k), 0o700))
				require.NoError(t, os.WriteFile(
					filepath.Join(state.KeyDir(k), managedBaselineFile), []byte(content), 0o600))
			}

			_, err := ReadManagedBaseline(k)

			require.ErrorIs(t, err, ErrManagedBaselineMissing)
		})
	}
}

func TestClearSessionRemovesTheManagedBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, RecordSession(k, state.LearnSession{HomeVolume: "vol-1"}))
	require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))

	require.NoError(t, ClearSession(k))

	_, err := ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestClearSessionRemovesAManagedBaselineWithoutASession(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))

	require.NoError(t, ClearSession(k))

	_, err := ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

const (
	provisionedPath      = "/home/dev/.config/opencode/opencode.jsonc"
	codexProvisionedPath = "/home/dev/.codex/config.toml"
)

func testCodexBaseline(t *testing.T, content string) transfer.EffectFingerprint {
	t.Helper()
	policy, ok := transfer.WriteBackPolicyFor("codex")
	require.True(t, ok)
	effect, refusal := transfer.UnitEffect(policy, []transfer.UnitFile{{
		Path: ".codex/config.toml", Content: []byte(content),
	}})
	require.Nil(t, refusal)
	fingerprint, err := transfer.FingerprintEffect(policy, effect)
	require.NoError(t, err)
	return fingerprint
}

func TestRunRecordsTheProvisionedConfigAsTheManagedBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	require.NoError(t, run.RecordManagedBaseline(k, map[string][]byte{
		provisionedPath: []byte("{\n  // provisioned\n  \"share\": \"manual\"\n}\n"),
	}, true, drawGeneration(t, k), opencode2WriteBack(t), nil))

	got, err := ReadManagedBaseline(k)
	require.NoError(t, err)
	require.Equal(t, testBaseline(t, `{"share":"manual"}`), got)
}

func TestRunRecordsAnEmptyBaselineWhenNothingWasProvisioned(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	require.NoError(
		t,
		run.RecordManagedBaseline(k, map[string][]byte{}, true, drawGeneration(t, k), opencode2WriteBack(t), nil),
	)

	got, err := ReadManagedBaseline(k)
	require.NoError(t, err)
	require.Equal(t, testBaseline(t, `{}`), got)
}

func TestRunRecordsCodexBaselineWithoutCodexOwnedState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "codex"}
	policy, ok := transfer.WriteBackPolicyFor("codex")
	require.True(t, ok)
	content := `model = "gpt-5"
[projects."/workspace"]
trust_level = "trusted"
[notice]
hide_full_access_warning = true
[tui.model_availability_nux]
gpt_5 = 1
[hooks.state."/workspace:session_start:0:0"]
trusted_hash = "sha256:abc"
`
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	require.NoError(t, run.RecordManagedBaseline(k, map[string][]byte{
		codexProvisionedPath: []byte(content),
	}, true, drawGeneration(t, k), policy, nil))

	got, err := ReadManagedBaseline(k)
	require.NoError(t, err)
	require.Equal(t, testCodexBaseline(t, `model = "gpt-5"`), got)
	require.False(t, got.Holds([]string{"projects"}))
	require.False(t, got.Holds([]string{"notice"}))
	require.False(t, got.Holds([]string{"tui", "model_availability_nux"}))
	require.False(t, got.Holds([]string{"hooks"}))
}

// TestRunRecordsEveryProvisionedUnitMember pins that a member the launcher
// writes beside the main config, such as a home: file, is part of the
// baseline, and that a file outside the unit is not.
func TestRunRecordsEveryProvisionedUnitMember(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	require.NoError(t, run.RecordManagedBaseline(k, map[string][]byte{
		provisionedPath: []byte(`{"share":"manual"}`),
		"/home/dev/.config/opencode/opencode.json": []byte(`{"lsp":false}`),
		"/home/dev/.config/opencode/notes.json":    []byte(`{"theme":"dark"}`),
	}, true, drawGeneration(t, k), opencode2WriteBack(t), nil))

	got, err := ReadManagedBaseline(k)
	require.NoError(t, err)
	require.Equal(t, testBaseline(t, `{"lsp":false,"share":"manual"}`), got)
}

func TestRunKeepsTheBaselineOfTheSessionItContinues(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	earlier := testBaseline(t, `{"share":"manual"}`)
	require.NoError(t, recordBaseline(k, earlier))
	generation, err := GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{ "share": "manual" }`, true))
	require.NoError(t, err)
	//exhaustruct:ignore // a run that continued an unfinished session
	run := &Run{continuedFrom: time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)}

	require.NoError(t, run.RecordManagedBaseline(
		k,
		map[string][]byte{
			provisionedPath: []byte(`{ "share": "auto" }`),
		},
		true,
		generation,
		opencode2WriteBack(t),
		nil,
	))

	got, err := ReadManagedBaseline(k)
	require.NoError(t, err)
	require.Equal(t, earlier, got)
}

// provisioning is a provision step that wrote content as the main config,
// completely or not.
func provisioning(content string, complete bool) func() ProvisionReport {
	return func() ProvisionReport {
		return ProvisionReport{
			LauncherFiles:      map[string][]byte{provisionedPath: []byte(content)},
			Complete:           complete,
			RefusedBeforeWrite: false,
		}
	}
}

// refusedProvisioning is a provision step that failed before its first write,
// so it wrote nothing.
func refusedProvisioning() func() ProvisionReport {
	return func() ProvisionReport {
		return ProvisionReport{LauncherFiles: nil, Complete: false, RefusedBeforeWrite: true}
	}
}

// TestGuardProvisioningDropsABaselineTheProvisioningNoLongerMatches pins that
// a host config changed after the session started, or a home the run did not
// provision completely, is not taken for the session's change: every run that
// provisions the home drops the baseline.
func TestGuardProvisioningDropsABaselineTheProvisioningNoLongerMatches(t *testing.T) {
	for name, tc := range map[string]struct {
		provisioned string
		complete    bool
		want        error
	}{
		"a changed unit":             {provisioned: `{"share":"auto"}`, complete: true, want: ErrManagedBaselineChanged},
		"an incomplete provisioning": {provisioned: `{"share":"manual"}`, complete: false, want: ErrHomeNotProvisioned},
		"a unit it cannot compare": {
			provisioned: `{"share":"manual","share":"auto"}`, complete: true, want: ErrManagedBaselineChanged,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			require.NoError(t, recordBaseline(k, testBaseline(t, `{"share":"manual"}`)))

			_, err := GuardProvisioning(k, opencode2WriteBack(t), provisioning(tc.provisioned, tc.complete))

			require.ErrorIs(t, err, tc.want)
			_, err = ReadManagedBaseline(k)
			require.ErrorIs(t, err, ErrManagedBaselineMissing)
		})
	}
}

// TestGuardProvisioningDrawsTheGenerationBeforeItProvisions pins that a
// provisioning interrupted before its check leaves no baseline: its partly
// written home is not the baseline's provisioning.
func TestGuardProvisioningDrawsTheGenerationBeforeItProvisions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	baseline := testBaseline(t, `{"share":"manual"}`)
	require.NoError(t, recordBaseline(k, baseline))

	generation, err := GuardProvisioning(k, opencode2WriteBack(t), func() ProvisionReport {
		_, readErr := ReadManagedBaseline(k)
		require.ErrorIs(t, readErr, ErrManagedBaselineMissing, "the baseline is readable during provisioning")
		return ProvisionReport{
			LauncherFiles:      map[string][]byte{provisionedPath: []byte(`{"share":"manual"}`)},
			Complete:           true,
			RefusedBeforeWrite: false,
		}
	})

	require.NoError(t, err)
	current, err := provisioningGeneration(k)
	require.NoError(t, err)
	require.Equal(t, current, generation)
	kept, err := ReadManagedBaseline(k)
	require.NoError(t, err)
	require.Equal(t, baseline, kept, "a matching provisioning rebinds the baseline")
}

// TestGuardProvisioningKeepsNoBaselineAnInterruptedProvisioningOutdated pins
// that a baseline whose provisioning another one followed without confirming
// it stays outdated, also through the next matching provisioning.
func TestGuardProvisioningKeepsNoBaselineAnInterruptedProvisioningOutdated(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, testBaseline(t, `{"share":"manual"}`)))
	_, err := advanceProvisioningGeneration(k)
	require.NoError(t, err)

	_, err = GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{"share":"manual"}`, true))

	require.Equal(t, ErrManagedBaselineMissing.Error(), err.Error(), "a missing baseline is the whole report")
	_, err = ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

// TestGuardProvisioningKeepsTheBaselineOfARefusalBeforeAnyWrite pins that a
// provisioning refused before its first write keeps the recorded baseline:
// nothing was written, so the home still holds what it describes, and it is
// rebound to the new generation like a matching provisioning's.
func TestGuardProvisioningKeepsTheBaselineOfARefusalBeforeAnyWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	pattern, err := keypattern.Compile("compaction.**")
	require.NoError(t, err)
	require.NoError(t, (&Run{}).RecordManagedBaseline(k, map[string][]byte{
		provisionedPath: []byte(`{"compaction":{"auto":true},"share":"manual"}`),
	}, true, drawGeneration(t, k), opencode2WriteBack(t), []keypattern.Pattern{pattern}))
	recorded, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.NotEmpty(t, recorded.Held)

	generation, err := GuardProvisioning(k, opencode2WriteBack(t), refusedProvisioning())

	require.NoError(t, err, "a refusal before the first write keeps the baseline")
	current, err := provisioningGeneration(k)
	require.NoError(t, err)
	require.Equal(t, current, generation, "the keep rebinds to the generation this provisioning drew")
	rebound, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.Equal(t, testBaseline(t, `{"compaction":{"auto":true},"share":"manual"}`), *rebound.Effect,
		"the kept baseline's fingerprint is the provisioned one")
	require.Equal(t, recorded.Members, rebound.Members, "the kept baseline's members survive")
	require.Equal(t, recorded.Held, rebound.Held, "the kept baseline's held paths survive")
	require.Equal(t, generation, rebound.Generation)
}

// TestGuardProvisioningKeepsNoBaselineARefusalCouldNotRestore pins the keep's
// fail-closed bound: a refusal rebinds only a baseline the current generation
// still owns. None exists yet, and an earlier provisioning's sidecar stay
// missing instead of being revived.
func TestGuardProvisioningKeepsNoBaselineARefusalCouldNotRestore(t *testing.T) {
	for name, seed := range map[string]struct {
		take     func(t *testing.T, k state.Key)
		wantFile bool
	}{
		"no recorded baseline": {
			take: func(t *testing.T, k state.Key) { t.Helper() },
		},
		"an earlier provisioning's sidecar": {
			take: func(t *testing.T, k state.Key) {
				t.Helper()
				require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))
				// A second draw fences the sidecar off the current generation
				// before the refused provisioning runs.
				_, err := advanceProvisioningGeneration(k)
				require.NoError(t, err)
			},
			wantFile: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			seed.take(t, k)
			if seed.wantFile {
				require.FileExists(t, managedBaselinePath(k))
			}
			before, err := provisioningGeneration(k)
			require.NoError(t, err)

			_, guardErr := GuardProvisioning(k, opencode2WriteBack(t), refusedProvisioning())

			require.ErrorIs(t, guardErr, ErrManagedBaselineMissing)
			after, err := provisioningGeneration(k)
			require.NoError(t, err)
			require.NotEqual(t, before, after, "the refusal drew a generation before it kept")
			_, readErr := ReadManagedBaseline(k)
			require.ErrorIs(t, readErr, ErrManagedBaselineMissing)
			if seed.wantFile {
				require.FileExists(t, managedBaselinePath(k), "the stale sidecar stays, still no baseline")
			} else {
				require.NoFileExists(t, managedBaselinePath(k), "no refused provisioning recorded one")
			}
		})
	}
}

func TestGuardProvisioningReportsABaselineItCannotRebind(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, testBaseline(t, `{"share":"manual"}`)))

	_, err := GuardProvisioning(k, opencode2WriteBack(t), func() ProvisionReport {
		require.NoError(t, os.Remove(managedBaselinePath(k)))
		blockPath(t, managedBaselinePath(k))
		return ProvisionReport{
			LauncherFiles:      map[string][]byte{provisionedPath: []byte(`{"share":"manual"}`)},
			Complete:           true,
			RefusedBeforeWrite: false,
		}
	})

	require.ErrorContains(t, err, "write the managed config baseline")
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
}

func TestManagedBaselineReportsAGenerationItCannotRead(t *testing.T) {
	for name, block := range map[string]func(t *testing.T, k state.Key){
		"an unreadable generation": func(t *testing.T, k state.Key) {
			t.Helper()
			require.NoError(t, os.Remove(provisioningGenerationPath(k)))
			blockPath(t, provisioningGenerationPath(k))
		},
		"a malformed generation": func(t *testing.T, k state.Key) {
			t.Helper()
			writeGeneration(t, k, "not a number")
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))
			block(t, k)
			//exhaustruct:ignore // a run that has not continued a session
			run := &Run{}

			_, readErr := ReadManagedBaseline(k)
			recordErr := run.RecordManagedBaseline(k, map[string][]byte{provisionedPath: []byte(`{}`)}, true, 7,
				opencode2WriteBack(t), nil)

			for _, err := range []error{readErr, recordErr} {
				require.ErrorContains(t, err, "read the provisioning generation")
				require.NotErrorIs(t, err, ErrManagedBaselineMissing)
				var cause syscall.Errno
				require.Equal(t, name == "an unreadable generation", errors.As(err, &cause),
					"the read's cause stays inspectable")
				var parseErr *strconv.NumError
				require.Equal(t, name == "a malformed generation", errors.As(err, &parseErr),
					"the parse's cause stays inspectable")
			}
		})
	}
}

// drawGeneration draws the key's next provisioning generation, as a
// provisioning does.
func drawGeneration(t *testing.T, k state.Key) uint64 {
	t.Helper()
	generation, err := advanceProvisioningGeneration(k)
	require.NoError(t, err)
	return generation
}

// TestManagedBaselineIsBoundToADrawnGeneration pins that a key no
// provisioning drew a generation for has no baseline, and records none.
func TestManagedBaselineIsBoundToADrawnGeneration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, deleteManagedBaseline(k), "removing no baseline is not an error")
	require.NoError(t, os.MkdirAll(state.KeyDir(k), 0o700))
	require.NoError(t, os.WriteFile(managedBaselinePath(k), []byte(`{"version":1,"effect":{}}`), 0o600))
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	_, readErr := ReadManagedBaseline(k)
	recordErr := run.RecordManagedBaseline(k, map[string][]byte{provisionedPath: []byte(`{}`)}, true, 0,
		opencode2WriteBack(t), nil)

	require.ErrorIs(t, readErr, ErrManagedBaselineMissing)
	require.ErrorIs(t, recordErr, ErrManagedBaselineChanged)
}

// holdBaselineLockElsewhere takes the key's baseline lock on another open
// file, as another run would, and returns its release.
func holdBaselineLockElsewhere(t *testing.T, k state.Key) func() {
	t.Helper()
	release, err := hostlock.AcquireExclusive(state.ProjectVMLockDir(k), managedBaselineLockName)
	require.NoError(t, err)
	return release
}

func TestRetireManagedBaselineDoesNotWaitForTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))
	release := holdBaselineLockElsewhere(t, k)

	retireManagedBaseline(k)

	require.FileExists(t, managedBaselinePath(k), "a busy lock leaves the baseline")
	release()
	retireManagedBaseline(k)
	require.NoFileExists(t, managedBaselinePath(k))
}

func TestAcquireManagedBaselineLockWaitsOnlyWhileTheContextLasts(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := acquireManagedBaselineLock(cancelled, k)
	require.ErrorIs(t, err, context.Canceled, "a cancelled wait does not take even a free lock")

	release := holdBaselineLockElsewhere(t, k)
	waiting, stop := context.WithTimeout(context.Background(), 3*baselineLockPoll)
	defer stop()
	_, err = acquireManagedBaselineLock(waiting, k)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorContains(t, err, "lock the managed config baseline")

	time.AfterFunc(baselineLockPoll, release)
	held, err := acquireManagedBaselineLock(context.Background(), k)
	require.NoError(t, err, "the wait takes the lock once its holder releases it")
	held()
}

// writeGeneration stores content as the key's provisioning generation.
func writeGeneration(t *testing.T, k state.Key, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(state.ProjectVMLockDir(k), 0o700))
	require.NoError(t, os.WriteFile(provisioningGenerationPath(k), []byte(content), 0o600))
}

func TestGuardProvisioningReportsAMissingBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}

	_, err := GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{}`, true))

	require.Equal(t, ErrManagedBaselineMissing.Error(), err.Error(), "a missing baseline is the whole report")
}

// TestGuardProvisioningHoldsTheLockWhileItProvisions pins the ordering: a
// baseline is recorded either before a provisioning, which then judges it, or
// after, never between the provisioning and its check.
func TestGuardProvisioningHoldsTheLockWhileItProvisions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}

	_, err := GuardProvisioning(k, opencode2WriteBack(t), func() ProvisionReport {
		lockFile, openErr := os.Open(filepath.Join(state.ProjectVMLockDir(k), managedBaselineLockName))
		require.NoError(t, openErr)
		defer lockFile.Close()
		require.True(t, hostlock.IsContention(hostlock.ExclusiveNonBlocking(lockFile)),
			"the baseline lock is free during provisioning")
		return ProvisionReport{
			LauncherFiles:      map[string][]byte{provisionedPath: []byte(`{}`)},
			Complete:           true,
			RefusedBeforeWrite: false,
		}
	})

	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

// TestRunRecordsNoBaselineOfAHomeAnotherRunProvisionedSince pins the
// generation: a learning run whose provisioning another run's followed
// records nothing, since the home may hold that run's config.
func TestRunRecordsNoBaselineOfAHomeAnotherRunProvisionedSince(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	policy := opencode2WriteBack(t)
	generation, err := GuardProvisioning(k, policy, provisioning(`{"share":"manual"}`, true))
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
	_, err = GuardProvisioning(k, policy, provisioning(`{"share":"auto"}`, true))
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	err = run.RecordManagedBaseline(k, map[string][]byte{provisionedPath: []byte(`{"share":"manual"}`)}, true,
		generation, policy, nil)

	require.ErrorIs(t, err, ErrManagedBaselineChanged)
	_, err = ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestGuardProvisioningStillProvisionsWithoutTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))
	lockPath := filepath.Join(state.ProjectVMLockDir(k), managedBaselineLockName)
	require.NoError(t, os.Remove(lockPath))
	require.NoError(t, os.MkdirAll(filepath.Join(lockPath, "blocked"), 0o700))
	provisioned := false
	before, err := provisioningGeneration(k)
	require.NoError(t, err)

	generation, err := GuardProvisioning(k, opencode2WriteBack(t), func() ProvisionReport {
		provisioned = true
		drawn, readErr := provisioningGeneration(k)
		require.NoError(t, readErr)
		require.NotEqual(t, before, drawn, "a generation is drawn before provisioning")
		require.NoFileExists(t, managedBaselinePath(k), "the baseline is removed before provisioning")
		return ProvisionReport{LauncherFiles: nil, Complete: true, RefusedBeforeWrite: false}
	})

	require.ErrorContains(t, err, "lock the managed config baseline")
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
	require.Zero(t, generation)
	require.True(t, provisioned)
	_, err = ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing, "a baseline it could not check is dropped")
}

// TestGuardProvisioningRetiresTheGenerationWhenItCannotDrawOne pins that a
// learner holding the previous generation cannot record against a home a
// provisioning wrote without drawing a new one.
func TestGuardProvisioningRetiresTheGenerationWhenItCannotDrawOne(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	previous := drawGeneration(t, k)
	require.NoError(t, os.Remove(provisioningGenerationPath(k)))
	require.NoError(t, os.Mkdir(provisioningGenerationPath(k), 0o700))

	_, err := GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{}`, true))

	require.ErrorContains(t, err, "record the provisioning generation")
	require.NotContains(t, err.Error(), "retire")
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
	require.NoFileExists(t, provisioningGenerationPath(k))
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}
	err = run.RecordManagedBaseline(k, map[string][]byte{provisionedPath: []byte(`{}`)}, true, previous,
		opencode2WriteBack(t), nil)
	require.ErrorIs(t, err, ErrManagedBaselineChanged)
}

func TestGuardProvisioningRetiresTheGenerationWithoutTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	previous := drawGeneration(t, k)
	require.NoError(t, os.Remove(provisioningGenerationPath(k)))
	require.NoError(t, os.Mkdir(provisioningGenerationPath(k), 0o700))
	blockPath(t, filepath.Join(state.ProjectVMLockDir(k), managedBaselineLockName))

	_, err := GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{}`, true))

	require.ErrorContains(t, err, "record the provisioning generation")
	require.NoFileExists(t, provisioningGenerationPath(k))
	current, err := provisioningGeneration(k)
	require.NoError(t, err)
	require.NotEqual(t, previous, current)
}

func TestRetireProvisioningGeneration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, retireProvisioningGeneration(k), "retiring no generation is not an error")
	drawGeneration(t, k)
	require.NoError(t, retireProvisioningGeneration(k))
	require.NoFileExists(t, provisioningGenerationPath(k))

	blockPath(t, provisioningGenerationPath(k))
	err := retireProvisioningGeneration(k)

	require.ErrorContains(t, err, "retire the provisioning generation")
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
}

func TestGuardProvisioningDropsTheBaselineWhenItCannotCountTheProvisioning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))
	require.NoError(t, os.Remove(provisioningGenerationPath(k)))
	blockPath(t, provisioningGenerationPath(k))

	provisioned := false

	generation, err := GuardProvisioning(k, opencode2WriteBack(t), func() ProvisionReport {
		provisioned = true
		require.NoFileExists(t, managedBaselinePath(k), "the baseline is removed before provisioning")
		return ProvisionReport{
			LauncherFiles:      map[string][]byte{provisionedPath: []byte(`{}`)},
			Complete:           true,
			RefusedBeforeWrite: false,
		}
	})

	require.ErrorContains(t, err, "record the provisioning generation")
	require.ErrorContains(t, err, "retire the provisioning generation")
	require.Zero(t, generation)
	var cause syscall.Errno
	require.ErrorAs(t, err, &cause)
	require.True(t, provisioned)
}

func TestRunRecordsNoBaselineForAnIncompleteProvisioning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	err := run.RecordManagedBaseline(
		k,
		map[string][]byte{provisionedPath: []byte(`{}`)},
		false,
		0,
		opencode2WriteBack(t),
		nil,
	)

	require.ErrorIs(t, err, ErrHomeNotProvisioned)
	_, err = ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestRunRecordsNoBaselineForAConfigItCannotCompare(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	err := run.RecordManagedBaseline(
		k,
		map[string][]byte{
			provisionedPath: []byte(`{"share":"manual","share":"auto"}`),
		},
		true,
		drawGeneration(t, k),
		opencode2WriteBack(t),
		nil,
	)

	require.ErrorContains(t, err, ".config/opencode/opencode.jsonc: ambiguous-document")
	_, err = ReadManagedBaseline(k)
	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestRunExplainsAnOverlappingConfigSettingWithoutPrintingValues(t *testing.T) {
	for name, tc := range map[string]struct {
		firstFile   string
		first       string
		second      string
		setting     string
		configValue string
	}{
		"same setting": {
			firstFile:   "/home/dev/.config/opencode/opencode.json",
			first:       `{"share":"manual"}`,
			second:      `{"share":"auto"}`,
			setting:     "`share`",
			configValue: "manual",
		},
		"same provider setting": {
			firstFile:   "/home/dev/.config/opencode/opencode.json",
			first:       `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1"}}}}`,
			second:      `{"provider":{"openai":{"options":{"baseURL":"https://api.openai.com/v1"}}}}`,
			setting:     "`provider`",
			configValue: "https://api.openai.com/v1",
		},
		"secret value used as a provider map key": {
			firstFile:   "/home/dev/.config/opencode/opencode.json",
			first:       `{"provider":{"quiet-river-amber":{"name":"first"}}}`,
			second:      `{"provider":{"quiet-river-amber":{"name":"second"}}}`,
			setting:     "`provider`",
			configValue: "quiet-river-amber",
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			//exhaustruct:ignore // a run that has not continued a session
			run := &Run{}

			err := run.RecordManagedBaseline(k, map[string][]byte{
				tc.firstFile:    []byte(tc.first),
				provisionedPath: []byte(tc.second),
			}, true, drawGeneration(t, k), opencode2WriteBack(t), nil)

			require.Error(t, err)
			require.Contains(t, err.Error(), tc.setting)
			require.Contains(t, err.Error(), ".config/opencode/opencode.json` and `.config/opencode/opencode.jsonc")
			require.Contains(t, err.Error(), "set in more than one config file")
			require.Contains(t, err.Error(), "Keep it (under either spelling) in only one of the config files")
			require.Contains(t, err.Error(), "start a new learning session to record a baseline")
			require.NotContains(t, err.Error(), "warning")
			require.NotContains(t, err.Error(), "ambiguous-document")
			require.NotContains(t, err.Error(), tc.configValue)
			_, err = ReadManagedBaseline(k)
			require.ErrorIs(t, err, ErrManagedBaselineMissing)
		})
	}
}

func opencode2WriteBack(t *testing.T) transfer.WriteBackPolicy {
	t.Helper()
	policy, ok := transfer.WriteBackPolicyFor("opencode2")
	require.True(t, ok)
	return policy
}

// blockPath puts a non-empty directory at path, which no file write, rename,
// or remove there gets past, also for root.
func blockPath(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Join(path, "blocked"), 0o700))
}

func TestManagedBaselineReportsWhatItCannotChange(t *testing.T) {
	for name, tc := range map[string]struct {
		block  func(k state.Key) string
		change func(k state.Key) error
		want   string
	}{
		"a lock it cannot take": {
			block:  func(k state.Key) string { return filepath.Join(state.ProjectVMLockDir(k), managedBaselineLockName) },
			change: func(k state.Key) error { return recordBaseline(k, transfer.EffectFingerprint{}) },
			want:   "lock the managed config baseline",
		},
		"a state directory it cannot create": {
			block: state.KeyDir,
			change: func(k state.Key) error {
				require.NoError(t, os.RemoveAll(state.KeyDir(k)))
				require.NoError(t, os.MkdirAll(filepath.Dir(state.KeyDir(k)), 0o700))
				require.NoError(t, os.WriteFile(state.KeyDir(k), nil, 0o600))
				return recordBaseline(k, transfer.EffectFingerprint{})
			},
			want: "create the state directory",
		},
		"a baseline it cannot write": {
			block:  managedBaselinePath,
			change: func(k state.Key) error { return recordBaseline(k, transfer.EffectFingerprint{}) },
			want:   "write the managed config baseline",
		},
		"a baseline it cannot remove": {
			block:  managedBaselinePath,
			change: deleteManagedBaseline,
			want:   "remove the managed config baseline",
		},
		"a baseline it cannot read": {
			block:  managedBaselinePath,
			change: func(k state.Key) error { _, err := ReadManagedBaseline(k); return err },
			want:   "read the managed config baseline",
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			blockPath(t, tc.block(k))

			err := tc.change(k)

			require.ErrorContains(t, err, tc.want)
			var cause syscall.Errno
			require.ErrorAs(t, err, &cause, "the cause stays inspectable")
		})
	}
}

// recordBaseline writes fingerprint as the key's baseline, as a learning
// session's start does.
// It binds the baseline to the key's provisioning generation, drawing one
// when the key has none.
func recordBaseline(k state.Key, fingerprint transfer.EffectFingerprint) error {
	return withManagedBaselineLock(k, func() error {
		generation, err := provisioningGeneration(k)
		if err == nil && generation == 0 {
			generation, err = advanceProvisioningGeneration(k)
		}
		if err != nil {
			return err
		}
		return writeManagedBaseline(
			k,
			generation,
			provisionedBaseline{fingerprint: fingerprint, members: nil, held: nil},
		)
	})
}

func TestReadManagedBaselineReadsACurrentVersionSidecar(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	writeGeneration(t, k, "7")
	require.NoError(t, os.MkdirAll(state.KeyDir(k), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(state.KeyDir(k), managedBaselineFile),
		[]byte(`{"version":2,"generation":7,"effect":{"p":{"value":"v"}}}`), 0o600))

	got, err := ReadManagedBaseline(k)

	require.NoError(t, err)
	require.Equal(t, transfer.EffectFingerprint{"p": {Value: "v", Fixed: false}}, got)
}

func TestRecordedBaselineIsOwnerOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}

	require.NoError(t, recordBaseline(k, transfer.EffectFingerprint{}))
	_, err := GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{}`, true))
	require.ErrorIs(t, err, ErrManagedBaselineChanged)

	for path, want := range map[string]os.FileMode{
		state.KeyDir(k):               0o700,
		provisioningGenerationPath(k): 0o600,
	} {
		info, statErr := os.Stat(path)
		require.NoError(t, statErr)
		require.Equal(t, want, info.Mode().Perm(), path)
	}
}

// TestGuardProvisioningDrawsAFreshGeneration pins the generation a run records
// its baseline at: a new non-zero one, written in decimal, whatever the key
// held before.
func TestGuardProvisioningDrawsAFreshGeneration(t *testing.T) {
	for _, stored := range []string{"", "10", "not a number"} {
		t.Run(stored, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			k := state.Key{Slug: "proj", Agent: "opencode2"}
			if stored != "" {
				writeGeneration(t, k, stored)
			}
			policy := opencode2WriteBack(t)

			generation, err := GuardProvisioning(k, policy, provisioning(`{"share":"manual"}`, true))

			require.NotZero(t, generation)
			require.NotEqual(t, stored, strconv.FormatUint(generation, 10))
			written, readErr := os.ReadFile(provisioningGenerationPath(k))
			require.NoError(t, readErr)
			require.Equal(t, strconv.FormatUint(generation, 10), string(written))
			if stored != "not a number" {
				require.ErrorIs(t, err, ErrManagedBaselineMissing)
			}
			//exhaustruct:ignore // a run that has not continued a session
			run := &Run{}
			require.NoError(t, run.RecordManagedBaseline(k,
				map[string][]byte{provisionedPath: []byte(`{"share":"manual"}`)}, true, generation, policy, nil),
				"a run records the baseline of its own provisioning")
			_, err = ReadManagedBaseline(k)
			require.NoError(t, err)
		})
	}
}

func TestGuardProvisioningDropsAnEmptyBaselineItCannotCompare(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	require.NoError(t, recordBaseline(k, transfer.EffectFingerprint{}))

	_, err := GuardProvisioning(k, opencode2WriteBack(t),
		provisioning(`{"share":"manual","share":"auto"}`, true))

	require.ErrorIs(t, err, ErrManagedBaselineChanged)
}

func TestGuardProvisioningReportsAMissingBaselineOfAnEmptyProvisioning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}

	_, err := GuardProvisioning(k, opencode2WriteBack(t),
		func() ProvisionReport {
			return ProvisionReport{LauncherFiles: nil, Complete: true, RefusedBeforeWrite: false}
		})

	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestRunRecordsTheProvisionedMembersWithTheBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}

	require.NoError(t, run.RecordManagedBaseline(k, map[string][]byte{
		"/home/dev/.config/opencode/opencode.json":  []byte(`{"share":"manual"}`),
		"/home/dev/.config/opencode/opencode.jsonc": []byte(`{}`),
		"/home/dev/unrelated.json":                  []byte(`{}`),
	}, true, drawGeneration(t, k), opencode2WriteBack(t), nil))

	sidecar, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.ElementsMatch(t,
		[]string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"}, sidecar.Members)
}

// A recorded empty unit and a sidecar that records no members differ: only the
// first says that the launcher provisioned none.
func TestManagedBaselineSidecarTellsNoProvisionedMemberFromNoRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	//exhaustruct:ignore // a run that has not continued a session
	run := &Run{}
	require.NoError(t, run.RecordManagedBaseline(k, nil, true, drawGeneration(t, k), opencode2WriteBack(t), nil))

	sidecar, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.NotNil(t, sidecar.Members)
	require.Empty(t, sidecar.Members)

	require.NoError(t, recordBaseline(k, testBaseline(t, `{}`)))
	sidecar, err = readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.Nil(t, sidecar.Members)
}

func TestManagedBaselineSidecarRefusesAMissingBaselineWithItsMembers(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	_, err := readManagedBaselineSidecar(state.Key{Slug: "proj", Agent: "opencode2"})

	require.ErrorIs(t, err, ErrManagedBaselineMissing)
}

func TestRecordManagedBaselineRecordsThePathsTheUserPatternsHold(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	run := &Run{}
	pattern, err := keypattern.Compile("compaction.**")
	require.NoError(t, err)

	require.NoError(t, run.RecordManagedBaseline(k, map[string][]byte{
		provisionedPath: []byte(`{"compaction":{"auto":true,"buffer":"2%"},"share":"manual"}`),
	}, true, drawGeneration(t, k), opencode2WriteBack(t), []keypattern.Pattern{pattern}))

	sidecar, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.Len(t, sidecar.Held, 3) // compaction, compaction.auto, compaction.buffer
}

func TestGuardProvisioningKeepsTheMembersAndHeldPathsOfTheRecordedBaseline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	pattern, err := keypattern.Compile("compaction.**")
	require.NoError(t, err)
	require.NoError(t, (&Run{}).RecordManagedBaseline(k, map[string][]byte{
		provisionedPath: []byte(`{"compaction":{"auto":true}}`),
	}, true, drawGeneration(t, k), opencode2WriteBack(t), []keypattern.Pattern{pattern}))
	recorded, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)

	_, err = GuardProvisioning(k, opencode2WriteBack(t), provisioning(`{"compaction":{"auto":true}}`, true))

	require.NoError(t, err)
	rebound, err := readManagedBaselineSidecar(k)
	require.NoError(t, err)
	require.NotEmpty(t, recorded.Held)
	require.Equal(t, recorded.Held, rebound.Held)
	require.Equal(t, recorded.Members, rebound.Members)
}

func TestLacksUnitFile(t *testing.T) {
	policy, _ := transfer.WriteBackPolicyFor("opencode2")
	for name, tc := range map[string]struct {
		unapplied []string
		want      bool
	}{
		"none":        {},
		"other file":  {unapplied: []string{"/home/dev/.gitconfig"}},
		"unit member": {unapplied: []string{"/home/dev/.config/opencode/opencode.json"}, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			if got := LacksUnitFile(policy, tc.unapplied); got != tc.want {
				t.Errorf("LacksUnitFile = %v, want %v", got, tc.want)
			}
		})
	}
}
