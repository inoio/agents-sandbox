package journeys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestStepSeedLearnSessionSeedsIsolatedStateAndPreservesHomeVolume pins the
// seeding step: it records the replay session with the home volume the
// preliminary run left in the isolated state, saves an artefact naming the stub
// host, and confines every write under the journey's home rather than the
// developer's real XDG state.
func TestStepSeedLearnSessionSeedsIsolatedStateAndPreservesHomeVolume(t *testing.T) {
	const agentName = "opencode2"
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
		t.Fatalf("create project dir: %v", err)
	}
	home := t.TempDir()
	ctx := &Context{TB: t, Root: root, Agent: agentName, Home: home, Stub: fakeStubProvider{}}

	identity, err := journeyIdentity(ctx)
	if err != nil {
		t.Fatalf("journeyIdentity: %v", err)
	}
	key := state.Key{Slug: identity.CheckoutSlug, Agent: agentName}

	restore := withJourneyStatePaths(home)
	if err := state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "vol-real"
		return true, nil
	}); err != nil {
		restore()
		t.Fatalf("seed the pre-run home volume: %v", err)
	}
	restore()

	if err := StepSeedLearnSession().Run(ctx); err != nil {
		t.Fatalf("StepSeedLearnSession: %v", err)
	}

	restore = withJourneyStatePaths(home)
	record, ok, err := learn.ReadSession(key)
	restore()
	if err != nil {
		t.Fatalf("ReadLearnSession: %v", err)
	}
	if !ok {
		t.Fatal("ReadLearnSession ok = false, want the seeded session")
	}
	if record.HomeVolume != "vol-real" {
		t.Errorf("recorded HomeVolume = %q, want the pre-run's vol-real", record.HomeVolume)
	}
	if record.ArtefactPath == "" {
		t.Fatal("recorded ArtefactPath is empty, want the saved artefact")
	}
	wantDir := filepath.Join(home, isolatedStateDir, launcherConfigDirName, isolatedLearnDirName, key.Slug)
	if dir := filepath.Dir(record.ArtefactPath); dir != wantDir {
		t.Errorf("artefact dir = %q, want %q", dir, wantDir)
	}
	// Pin the timestamp prefix literally, not via learnArtefactStartedUnix: a
	// symbolic expectation moves with a mutated constant, so it could never fail.
	file := filepath.Base(record.ArtefactPath)
	uniqueSuffix := strings.TrimSuffix(strings.TrimPrefix(file, "1763458200-"), ".json")
	if !strings.HasPrefix(file, "1763458200-") || !strings.HasSuffix(file, ".json") || uniqueSuffix == "" {
		t.Errorf("artefact file = %q, want a unique 1763458200-*.json name", file)
	}
	observation, err := channel.Load(record.ArtefactPath)
	if err != nil {
		t.Fatalf("load the seeded artefact: %v", err)
	}
	if len(observation.Destinations) != 1 || observation.Destinations[0].Host != stubHost {
		t.Fatalf("seeded observation = %+v, want one destination at %q", observation, stubHost)
	}
	if observation.Destinations[0].Count != 1 {
		t.Errorf("seeded destination count = %d, want 1", observation.Destinations[0].Count)
	}
}

// TestStepSeedLearnSessionRequiresThePreRunVolume pins the guard's contract: the
// step copies the HomeVolume the preliminary run recorded, so a state file with
// no home volume — what a run that never reached a VM leaves — fails at the
// missing-volume guard rather than seeding a record the replay would discard. A
// missing state file fails earlier, in state.ReadState.
func TestStepSeedLearnSessionRequiresThePreRunVolume(t *testing.T) {
	const agentName = "opencode2"
	newContext := func(t *testing.T) *Context {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
			t.Fatalf("create project dir: %v", err)
		}
		return &Context{TB: t, Root: root, Agent: agentName, Home: t.TempDir(), Stub: fakeStubProvider{}}
	}

	t.Run("a state file with no home volume fails at the guard", func(t *testing.T) {
		ctx := newContext(t)
		identity, err := journeyIdentity(ctx)
		if err != nil {
			t.Fatalf("journeyIdentity: %v", err)
		}
		key := state.Key{Slug: identity.CheckoutSlug, Agent: agentName}

		restore := withJourneyStatePaths(ctx.Home)
		// Write a state file that exists but records no home volume.
		if err := state.WithHomeState(key, func(_ *state.HomeState, _ bool) (bool, error) {
			return true, nil
		}); err != nil {
			restore()
			t.Fatalf("seed an empty home state: %v", err)
		}
		restore()

		err = StepSeedLearnSession().Run(ctx)
		if err == nil {
			t.Fatal("a state with no home volume: got nil error, want the missing-volume guard")
		}
		if !strings.Contains(err.Error(), "no home volume") {
			t.Errorf("error = %v, want the missing-home-volume guard", err)
		}
	})

	t.Run("a missing state file fails at the read", func(t *testing.T) {
		err := StepSeedLearnSession().Run(newContext(t))
		if err == nil {
			t.Fatal("no state file: got nil error, want a read failure")
		}
		if !errors.Is(err, state.ErrStateNotFound) {
			t.Errorf("error = %v, want a state.ReadState ErrStateNotFound failure", err)
		}
	})

	t.Run("a missing stub provider fails", func(t *testing.T) {
		ctx := newContext(t)
		ctx.Stub = nil
		err := StepSeedLearnSession().Run(ctx)
		if err == nil {
			t.Fatal("no stub provider: got nil error, want the ordering guard")
		}
		if !strings.Contains(err.Error(), "no stub provider") {
			t.Errorf("error = %v, want the missing-stub guard", err)
		}
	})
}

// TestStepAssertLearnArtefactGone pins the deletion assertion: a missing learn
// directory passes, a lingering artefact fails, and an emptied directory passes
// again.
func TestStepAssertLearnArtefactGone(t *testing.T) {
	t.Parallel()
	const agentName = "opencode2"
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
		t.Fatalf("create project dir: %v", err)
	}
	ctx := &Context{TB: t, Root: root, Agent: agentName, Home: t.TempDir()}
	identity, err := journeyIdentity(ctx)
	if err != nil {
		t.Fatalf("journeyIdentity: %v", err)
	}

	if err := StepAssertLearnArtefactGone().Run(ctx); err != nil {
		t.Errorf("a missing learn directory: %v", err)
	}

	dir := filepath.Join(
		ctx.Home, isolatedStateDir, launcherConfigDirName, isolatedLearnDirName, identity.CheckoutSlug,
	)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("create learn dir: %v", err)
	}
	artefact := filepath.Join(dir, "1763458200-random.json")
	if err := os.WriteFile(artefact, []byte("{}"), 0o600); err != nil {
		t.Fatalf("write %s: %v", artefact, err)
	}
	if err := StepAssertLearnArtefactGone().Run(ctx); err == nil {
		t.Error("a lingering artefact: got nil error, want failure")
	}
	if err := os.Remove(artefact); err != nil {
		t.Fatalf("remove %s: %v", artefact, err)
	}
	if err := StepAssertLearnArtefactGone().Run(ctx); err != nil {
		t.Errorf("an emptied learn directory: %v", err)
	}
}

// quitTestContext builds a learn-quit context around a fake launcher whose
// shell client prints a canned process list, recording the step's logs.
func quitTestContext(t *testing.T, ses *driver.Session, tb *recordingTB) *Context {
	t.Helper()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	const shellCommand = "printf 'dev@vm$ '; dd bs=1 count=1 >/dev/null 2>&1; " +
		"printf 'PID PPID STAT WCHAN COMM ARGS\\n123 1 S 0:00 codex /opt/codex\\n'; exit 0"
	launcher := "#!/bin/sh\nif [ \"$1\" = shell ]; then\n  " + shellCommand + "\nfi\nexit 9\n"
	if err := os.WriteFile(binary, []byte(launcher), 0o700); err != nil {
		t.Fatal(err)
	}
	return &Context{
		TB:            tb,
		Root:          root,
		Home:          t.TempDir(),
		Project:       root,
		Binary:        binary,
		Agent:         codexAgentName,
		Spec:          driver.Spec{QuitKey: []byte{driver.CtrlD}},
		TimeoutFactor: 0.02,
		Session:       ses,
	}
}

// TestStepQuitLogsProcessDiagnosticsWhenThePromptNeverAppears pins that a quit
// timeout reports the raw output tail in the step error and logs the VM's
// process list, without replacing the active session.
func TestStepQuitLogsProcessDiagnosticsWhenThePromptNeverAppears(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, "", nil,
		"sh", "-c",
		`stty raw -echo; printf '\033[?1049h\033[2J\033[1;1Hhello\033[2;1Hstub default'; sleep 30`)
	t.Cleanup(ses.Close)
	if err := ses.WaitForMarker("stub default", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	tb := &recordingTB{}
	ctx := quitTestContext(t, ses, tb)

	err := StepQuit().Run(ctx)
	if err == nil {
		t.Fatal("StepQuit = nil error, want the quit timeout")
	}
	for _, want := range []string{"output tail:", "hello", "stub default"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("StepQuit error = %q, want %q", err, want)
		}
	}
	if ctx.Session != ses {
		t.Error("StepQuit diagnostics replaced the journey's active session")
	}
	joined := strings.Join(tb.logs, "\n")
	for _, want := range []string{
		"quit diagnostics",
		"123 1 S 0:00 codex /opt/codex",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("diagnostics logs = %q, want %q", joined, want)
		}
	}
}

// TestStepQuitLogsNothingWhenTheHarnessQuits pins that a successful quit leaves
// the diagnostics alone.
func TestStepQuitLogsNothingWhenTheHarnessQuits(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, "", nil,
		"sh", "-c",
		`printf READY; stty raw -echo; printf '`+learnExitPromptMarker+`'; sleep 30`)
	t.Cleanup(ses.Close)
	if err := ses.WaitForMarker(learnExitPromptMarker, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	tb := &recordingTB{}
	ctx := quitTestContext(t, ses, tb)

	if err := StepQuit().Run(ctx); err != nil {
		t.Fatalf("StepQuit = %v, want nil", err)
	}
	if joined := strings.Join(tb.logs, "\n"); strings.Contains(joined, "quit diagnostics") {
		t.Errorf("diagnostics logs = %q, want none after a successful quit", joined)
	}
}

// TestStepQuitSkipsDiagnosticsWhenTheSessionExited pins that a session which
// exited before the prompt reports its exit without running the VM diagnostics.
func TestStepQuitSkipsDiagnosticsWhenTheSessionExited(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, "", nil, "sh", "-c", "exit 3")
	t.Cleanup(ses.Close)
	tb := &recordingTB{}
	ctx := quitTestContext(t, ses, tb)

	err := StepQuit().Run(ctx)
	if err == nil || !strings.Contains(err.Error(), "session exited before") {
		t.Fatalf("StepQuit = %v, want the exited-before-prompt error", err)
	}
	if joined := strings.Join(tb.logs, "\n"); strings.Contains(joined, "quit diagnostics") {
		t.Errorf("diagnostics logs = %q, want none for an exited session", joined)
	}
}

func TestExitChoiceLabelNamesThePromptsChoices(t *testing.T) {
	t.Parallel()
	for key, want := range map[string]string{
		exitReviewKey: "Review and save", exitSaveAllKey: "Save all", exitLaterKey: "Later",
		exitDiscardKey: "Discard", "z": `"z"`,
	} {
		if got := exitChoiceLabel(key); got != want {
			t.Errorf("exitChoiceLabel(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestStepAssertLearnSessionPending(t *testing.T) {
	t.Parallel()
	t.Run("a recorded session with baseline and capture passes", func(t *testing.T) {
		t.Parallel()
		c := pendingLearnContext(t)
		capture := filepath.Join(t.TempDir(), "1763458200-capture.json")
		writeTestFile(t, capture, "{}")
		writeLearnSessionState(t, c, &state.LearnSession{
			HomeVolume:   "vol-1",
			ArtefactPath: capture,
			Baseline:     []state.LearnManifestEntry{{Key: ".config/opencode/opencode.json", Hash: "abc"}},
		})
		if err := StepAssertLearnSessionPending().Run(c); err != nil {
			t.Errorf("error = %v", err)
		}
	})

	t.Run("a missing state file is reported", func(t *testing.T) {
		t.Parallel()
		err := StepAssertLearnSessionPending().Run(pendingLearnContext(t))
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("error = %v, want the missing state file", err)
		}
	})

	t.Run("an unreadable state file keeps its cause", func(t *testing.T) {
		t.Parallel()
		c := pendingLearnContext(t)
		path, err := journeyStateFile(c)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
		err = StepAssertLearnSessionPending().Run(c)
		if err == nil || !strings.Contains(err.Error(), "read") || errors.Unwrap(err) == nil {
			t.Errorf("error = %v, want the read failure wrapped", err)
		}
	})

	for name, tc := range map[string]struct {
		mutate func(*state.LearnSession)
		learn  *state.LearnSession
		want   string
	}{
		"no recorded session":    {learn: nil, want: "records no learning session"},
		"no home volume":         {learn: &state.LearnSession{}, want: "names no home volume"},
		"no baseline":            {learn: &state.LearnSession{HomeVolume: "vol-1"}, want: "has no baseline"},
		"no capture path":        {learn: &state.LearnSession{HomeVolume: "vol-1", Baseline: []state.LearnManifestEntry{{Key: "a"}}}, want: "names no capture"},
		"missing capture file":   {mutate: func(s *state.LearnSession) { s.ArtefactPath = filepath.Join(t.TempDir(), "absent.json") }, want: "stat the recorded learning capture"},
		"capture is a directory": {mutate: func(s *state.LearnSession) { s.ArtefactPath = t.TempDir() }, want: "not a regular file"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := pendingLearnContext(t)
			record := tc.learn
			if name != "no recorded session" {
				capture := filepath.Join(t.TempDir(), "capture.json")
				writeTestFile(t, capture, "{}")
				record = &state.LearnSession{
					HomeVolume:   "vol-1",
					ArtefactPath: capture,
					Baseline:     []state.LearnManifestEntry{{Key: "a"}},
				}
				switch name {
				case "no home volume":
					record.HomeVolume = ""
				case "no baseline":
					record.Baseline = nil
				case "no capture path":
					record.ArtefactPath = ""
				default:
					if tc.mutate != nil {
						tc.mutate(record)
					}
				}
			}
			writeLearnSessionState(t, c, record)
			err := StepAssertLearnSessionPending().Run(c)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want %q", err, tc.want)
			}
			if name == "missing capture file" && !errors.Is(err, os.ErrNotExist) {
				t.Errorf("error = %v, want the missing capture cause", err)
			}
		})
	}

	t.Run("a malformed state file is reported", func(t *testing.T) {
		t.Parallel()
		c := pendingLearnContext(t)
		path, err := journeyStateFile(c)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, path, "learn: [\n")
		err = StepAssertLearnSessionPending().Run(c)
		if err == nil || !strings.Contains(err.Error(), "parse") || errors.Unwrap(err) == nil {
			t.Errorf("error = %v, want the parse failure wrapped", err)
		}
	})

	t.Run("a missing project is reported", func(t *testing.T) {
		t.Parallel()
		c := &Context{TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Home: t.TempDir()}
		_, cause := journeyStateFile(c)
		err := StepAssertLearnSessionPending().Run(c)
		if cause == nil || err == nil || err.Error() != cause.Error() {
			t.Errorf("error = %v, want the state-path cause %v", err, cause)
		}
	})
}

func pendingLearnContext(t *testing.T) *Context {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, opencode2AgentName), 0o750); err != nil {
		t.Fatal(err)
	}
	return &Context{TB: t, Root: root, Agent: opencode2AgentName, Home: t.TempDir()}
}

func writeLearnSessionState(t *testing.T, c *Context, record *state.LearnSession) {
	t.Helper()
	path, err := journeyStateFile(c)
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(struct {
		Learn *state.LearnSession `yaml:"learn,omitempty"`
	}{Learn: record})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, path, string(data))
}

func TestAssertNoLearningSessionReview(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, script string, budget time.Duration) error {
		t.Helper()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		return assertNoLearningSessionReview(ses, opencode2AgentName, budget)
	}

	if err := run(t, "printf 'No learning session to review for opencode2.\\n'; exit 0", 5*time.Second); err != nil {
		t.Errorf("a review with no session: %v", err)
	}
	if err := run(t, "printf 'No learning session to review for opencode2.\\n'; exit 3", 5*time.Second); err == nil ||
		!strings.Contains(err.Error(), "exited 3, want 0") {
		t.Errorf("a non-zero review exit: %v", err)
	}
	if err := run(t, "printf 'reviewed opencode2\\n'; exit 0", 5*time.Second); err == nil ||
		!strings.Contains(err.Error(), "did not report") {
		t.Errorf("a review that did not report an empty session: %v", err)
	}
	if err := run(t, "sleep 5", 20*time.Millisecond); err == nil ||
		!strings.Contains(err.Error(), "did not exit") || errors.Unwrap(err) == nil {
		t.Errorf("a review that did not exit: %v", err)
	}

	ses := driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c", "printf 'No learning session to review for opencode2.\\n'; exit 0",
	)
	if err := StepAssertNoLearningSessionToReview().Run(&Context{
		TB: t, Agent: opencode2AgentName, Session: ses,
	}); err != nil {
		t.Errorf("the step on a review with no session: %v", err)
	}

	t.Run("the step reports a failed review", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(
			t, t.TempDir(), nil, "sh", "-c", "printf 'No learning session to review for opencode2.\\n'; exit 3",
		)
		err := StepAssertNoLearningSessionToReview().Run(&Context{
			TB: t, Agent: opencode2AgentName, Session: ses,
		})
		if err == nil || !strings.Contains(err.Error(), "exited 3, want 0") {
			t.Errorf("the step on a failed review: error = %v, want its exit error", err)
		}
	})
}

func TestStepAssertNoLearningSessionToReviewRequiresASession(t *testing.T) {
	t.Parallel()
	err := StepAssertNoLearningSessionToReview().Run(&Context{TB: t, Agent: opencode2AgentName})
	if err == nil || !strings.Contains(err.Error(), "no session") {
		t.Errorf("error = %v, want the missing-session error", err)
	}
}

func TestObservedHostProblemFindsTheStubsHost(t *testing.T) {
	home := t.TempDir()
	learnDir := filepath.Join(home, isolatedStateDir, launcherConfigDirName, "learn")
	if err := observedHostProblem(
		learnDir,
		"stub.test",
	); err == nil ||
		!strings.Contains(err.Error(), "no learn artefact") {
		t.Errorf("no artefact: err = %v, want the missing artefact named", err)
	}

	restore := withJourneyStatePaths(home)
	defer restore()
	observation := channel.Observation{Destinations: []channel.Destination{{Host: "other.test"}}}
	if _, err := channel.Save("slug", 1, observation); err != nil {
		t.Fatalf("save observation: %v", err)
	}
	if err := observedHostProblem(learnDir, "stub.test"); err == nil || !strings.Contains(err.Error(), "other.test") {
		t.Errorf("another host only: err = %v, want the hosts it saw named", err)
	}
	for name, destination := range map[string]channel.Destination{
		"a tunnel only": {Host: "stub.test", Protocol: channel.ConnectProtocol, Success: true},
		"a denied dial": {Host: "stub.test", Protocol: "http", Denied: true},
		"both":          {Host: "stub.test", Protocol: "http", Success: true, Denied: true},
		"no answer":     {Host: "stub.test", Protocol: "http"},
		"another host":  {Host: "other.test", Protocol: "http", Success: true},
	} {
		unanswered := channel.Observation{Destinations: []channel.Destination{destination}}
		if _, err := channel.Save("slug", 1, unanswered); err != nil {
			t.Fatalf("save observation: %v", err)
		}
		if err := observedHostProblem(
			learnDir,
			"stub.test",
		); err == nil ||
			!strings.Contains(err.Error(), "no answered request") {
			t.Errorf("%s: err = %v, want no answered request", name, err)
		}
	}
	observation.Destinations = append(
		observation.Destinations,
		channel.Destination{Host: "stub.test", Protocol: "http", Success: true},
	)
	if _, err := channel.Save("slug", 2, observation); err != nil {
		t.Fatalf("save observation: %v", err)
	}
	if err := observedHostProblem(learnDir, "stub.test"); err != nil {
		t.Errorf("the stub's host observed: err = %v", err)
	}
}

func TestAttributionProblemNeedsTheRealCredentialAtTheHost(t *testing.T) {
	home := t.TempDir()
	learnDir := journeyLearnDir(&Context{Home: home})
	if err := attributionProblem(
		learnDir,
		"stub.test",
		"TOKEN",
	); err == nil ||
		!strings.Contains(err.Error(), "no learn artefact") {
		t.Errorf("no artefact: err = %v, want the missing artefact named", err)
	}
	restore := withJourneyStatePaths(home)
	defer restore()
	save := func(entries ...channel.Attribution) {
		t.Helper()
		if err := os.RemoveAll(learnDir); err != nil {
			t.Fatal(err)
		}
		if _, err := channel.Save("slug", 1, channel.Observation{Attribution: entries}); err != nil {
			t.Fatalf("save observation: %v", err)
		}
	}
	other := channel.Attribution{Host: "other.test", Credential: "TOKEN", SawReal: true}
	for name, entry := range map[string]channel.Attribution{
		"another host":       other,
		"another credential": {Host: "stub.test", Credential: "OTHER", SawReal: true},
		"a placeholder only": {Host: "stub.test", Credential: "TOKEN", SawPlaceholder: true},
	} {
		save(entry)
		if err := attributionProblem(
			learnDir,
			"stub.test",
			"TOKEN",
		); err == nil ||
			!strings.Contains(err.Error(), entry.Host) {
			t.Errorf("%s: err = %v, want the entry it saw named", name, err)
		}
	}
	save(other, channel.Attribution{Host: "stub.test", Credential: "TOKEN", SawReal: true})
	if err := attributionProblem(learnDir, "stub.test", "TOKEN"); err != nil {
		t.Errorf("the pair was observed: err = %v", err)
	}
}

func TestStepSeedStubSecretConfiguresTheHarnesssKeyForTheStub(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir()}
	if err := StepSeedStubSecret().Run(c); err == nil || !strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("no stub: err = %v", err)
	}
	c.Stub = fakeStubProvider{}
	if err := StepSeedStubSecret().Run(c); err != nil {
		t.Fatal(err)
	}
	host := "stub.invalid"
	data, err := os.ReadFile(filepath.Join(c.Home, "config", "agents-sandbox", "env.secret.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var secrets map[string]envsecret.SecretSpec
	if err := yaml.Unmarshal(data, &secrets); err != nil {
		t.Fatal(err)
	}
	secret := secrets[stubCredentialEnvVar]
	if len(secrets) != 1 || secret.Value != stubProviderAPIKey || cmp.Diff([]string{host}, secret.Hosts) != "" ||
		len(secret.HeaderFields) != 0 {
		t.Errorf("secrets = %+v, want the stub's key for %s in any header", secrets, host)
	}
	c.Harness.Learn = nil
	for _, step := range []Step{StepSeedStubSecret(), StepAssertCredentialAttributed()} {
		if err := step.Run(c); err == nil || !strings.Contains(err.Error(), "learn facts") {
			t.Errorf("%s without learn facts: err = %v", step.Name, err)
		}
	}
}

// TestStepRemoveStubSecretDropsTheDeclaration pins that the step clears the
// host declaration the session started with, leaving the run's loaded secret
// alone, so the after-run learns a new binding.
func TestStepRemoveStubSecretDropsTheDeclaration(t *testing.T) {
	t.Parallel()
	c := &Context{
		TB:      t,
		Agent:   opencode2AgentName,
		Harness: opencode2Harness,
		Home:    t.TempDir(),
		Stub:    fakeStubProvider{},
	}
	if err := StepSeedStubSecret().Run(c); err != nil {
		t.Fatal(err)
	}
	if err := StepRemoveStubSecret().Run(c); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(c.Home, "config", "agents-sandbox", "env.secret.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var secrets map[string]envsecret.SecretSpec
	if err := yaml.Unmarshal(data, &secrets); err != nil {
		t.Fatal(err)
	}
	if _, declared := secrets[stubCredentialEnvVar]; declared {
		t.Errorf("secrets = %+v, want no %s declaration", secrets, stubCredentialEnvVar)
	}
	c.Harness.Learn = nil
	if err := StepRemoveStubSecret().Run(c); err == nil || !strings.Contains(err.Error(), "learn facts") {
		t.Errorf("without learn facts: err = %v", err)
	}
}

func TestContextStubHost(t *testing.T) {
	t.Parallel()
	for name, stub := range map[string]StubProvider{"no stub": nil, "no host": hostlessStub{}, "unparsable": unparsableStub{}} {
		c := &Context{Stub: stub, Harness: opencode2Harness}
		if host, err := contextStubHost(c); err == nil {
			t.Errorf("%s: host = %q, want an error", name, host)
		}
		for _, step := range []Step{StepAssertStubObserved(), StepAssertCredentialAttributed()} {
			if err := step.Run(c); err == nil || !strings.Contains(err.Error(), "stub") {
				t.Errorf("%s: %s: err = %v, want the stub named", name, step.Name, err)
			}
		}
	}
}

func TestPlaceholderNotKey(t *testing.T) {
	t.Parallel()
	store := exposedLoginKeys[codexAgentName]
	if err := placeholderNotKey(`{"OPENAI_API_KEY":"${OPENAI_API_KEY}"}`, store); err != nil {
		t.Errorf("the placeholdered store: %v", err)
	}
	for name, text := range map[string]string{
		"the key":                 `{"OPENAI_API_KEY":"` + exposedLoginKeyValue + `"}`,
		"the key and placeholder": `{"a":"${OPENAI_API_KEY}","b":"` + exposedLoginKeyValue + `"}`,
		"no placeholder":          `{"OPENAI_API_KEY":"$MSB_OPENAI_API_KEY"}`,
	} {
		if placeholderNotKey(text, store) == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestProvisionedStoreDeclared(t *testing.T) {
	t.Parallel()
	const declaredConfig = "home:\n  .codex/auth.json:\n    source: home/codex-auth.json\n    keep-login: true\n"
	const placeholderStore = `{"OPENAI_API_KEY":"${OPENAI_API_KEY}"}`
	for _, entry := range []struct {
		name, config, content string
		copies                int
		wantError             string
	}{
		{"valid declaration", declaredConfig, placeholderStore, 1, ""},
		{"missing config", "", placeholderStore, 1, "read the per-slug config"},
		{"wrong target", strings.Replace(declaredConfig, ".codex/auth.json:", ".other/auth.json:", 1), placeholderStore, 1, "does not provision"},
		{"missing keep-login", "home:\n  .codex/auth.json: home/codex-auth.json\n", placeholderStore, 1, "with keep-login"},
		{"no source", declaredConfig, placeholderStore, 0, "want one provisioned store"},
		{"multiple sources", declaredConfig, placeholderStore, 2, "want one provisioned store"},
		{"plain-text key", declaredConfig, `{"OPENAI_API_KEY":"` + exposedLoginKeyValue + `"}`, 1, "still holds the plain-text key"},
		{"no placeholder", declaredConfig, `{}`, 1, "does not hold the"},
	} {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if entry.config != "" {
				writeTestFile(t, filepath.Join(dir, "config.yaml"), entry.config)
			}
			for index := range entry.copies {
				name := "codex-auth.json"
				if index > 0 {
					name = fmt.Sprintf("extra-auth-%d.json", index)
				}
				writeTestFile(t, filepath.Join(dir, "home", name), entry.content)
			}
			err := provisionedStoreDeclared(dir, exposedLoginKeys[codexAgentName])
			if entry.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), entry.wantError) {
				t.Fatalf("got %v, want %q", err, entry.wantError)
			}
			if entry.config == "" && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("missing config lost its filesystem cause: %v", err)
			}
		})
	}
}

func TestHoldsPlaceholderNotKeyReadsTheStore(t *testing.T) {
	t.Parallel()
	for _, entry := range []struct {
		name, content, wantError string
	}{
		{"placeholder", `{"OPENAI_API_KEY":"${OPENAI_API_KEY}"}`, ""},
		{"plain-text key", `{"OPENAI_API_KEY":"` + exposedLoginKeyValue + `"}`, "still holds the plain-text key"},
		{"no placeholder", `{}`, "does not hold the"},
	} {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "auth.json")
			writeTestFile(t, path, entry.content)
			err := holdsPlaceholderNotKey(path, exposedLoginKeys[codexAgentName])
			if entry.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), entry.wantError) {
				t.Fatalf("got %v, want %q", err, entry.wantError)
			}
		})
	}
	t.Run("missing store", func(t *testing.T) {
		t.Parallel()
		err := holdsPlaceholderNotKey(filepath.Join(t.TempDir(), "missing.json"), exposedLoginKeys[codexAgentName])
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("missing store: got %v, want the filesystem cause", err)
		}
	})
}

// writeTestFile writes content to path, creating its directory.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// completeApplyPrompt is the full select prompt a finding is accepted through,
// ending in the answer suffix its default line writes before it reads input.
const completeApplyPrompt = "Apply this change?\n  a) Apply - write the proposed change\n" +
	"  s) Skip (default) - leave it unchanged\n  default [s]\n"

func TestAnswerApplyPromptsAnswersUntilTheProcessExits(t *testing.T) {
	t.Parallel()
	script := "printf '%s' " + shellQuote(completeApplyPrompt) +
		"; read first && [ \"$first\" = a ] || exit 4; " +
		"printf '%s' " + shellQuote(completeApplyPrompt) +
		"; read second && [ \"$second\" = a ] || exit 5; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	if err := answerApplyPrompts(ses, 10*time.Second, stubHost, shortQuitPollInterval); err != nil {
		t.Fatalf("answerApplyPrompts: %v", err)
	}
}

func TestStepChooseExitWithSaveSelectionSwitchesBeforeAccepting(t *testing.T) {
	t.Parallel()
	script := "printf 'exit prompt\\n'; read exit; [ \"$exit\" = s ] || exit 4; " +
		"printf '%s\\n' \"Save the session's changes to config\" 'Leave out:' plugin; " +
		"read change; [ \"$change\" = c ] || exit 5; " +
		"printf 'Numbers to switch\\n'; read numbers; [ \"$numbers\" = 2 ] || exit 6; " +
		"printf '%s\\n' \"Save the session's changes to config\" 'Leave out:' plugin; " +
		"read accept; [ \"$accept\" = a ] || exit 7; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	ctx := &Context{TB: t, Session: ses}
	step := StepChooseExitWithSaveSelection(exitSaveAllKey, "2", "Leave out:", "plugin")

	if err := step.Run(ctx); err != nil {
		t.Fatalf("StepChooseExitWithSaveSelection: %v", err)
	}
}

func TestStepAcceptAllProposalsWithSaveSelectionWaitsForExitAndRequiresTheSelection(t *testing.T) {
	t.Parallel()
	script := "printf 'Apply this change?\\n'; read proposal; " +
		"printf \"Save the session's changes to config\\nmodel\\n\"; read selection; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	ctx := &Context{TB: t, Session: ses, QuitPollInterval: shortQuitPollInterval}
	step := StepAcceptAllProposalsWithSaveSelection("model")

	if err := step.Run(ctx); err != nil {
		t.Fatalf("StepAcceptAllProposalsWithSaveSelection: %v", err)
	}
}

func TestAnswerApplyPromptsRequiresAnApplyPrompt(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "printf 'done\\n'; exit 0")

	err := answerApplyPrompts(ses, 10*time.Second, stubHost, shortQuitPollInterval)

	if err == nil || !strings.Contains(err.Error(), "without showing an apply prompt") {
		t.Fatalf("answerApplyPrompts = %v, want the missing-apply-prompt error", err)
	}
}

func TestAnswerApplyPromptsReportsAReplayThatDoesNotExit(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "while read line; do :; done")

	err := answerApplyPrompts(ses, 100*time.Millisecond, stubHost, shortQuitPollInterval)

	if err == nil || !strings.Contains(err.Error(), "while answering the apply prompts") {
		t.Fatalf("answerApplyPrompts = %v, want the answering budget to run out", err)
	}
}

func TestAnswerApplyPromptsReportsANonZeroExit(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c",
		"printf '%s' "+shellQuote(completeApplyPrompt)+"; read answer; exit 3",
	)

	err := answerApplyPrompts(ses, 10*time.Second, stubHost, shortQuitPollInterval)

	if err == nil || !strings.Contains(err.Error(), "exited 3") {
		t.Fatalf("answerApplyPrompts = %v, want the non-zero exit", err)
	}
}

func TestWaitForSaveSelectionWaitsForPromptOccurrenceAndExpectedText(t *testing.T) {
	t.Parallel()
	t.Run("exits before prompt", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
		err := waitForSaveSelection(ses, 1, nil, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "exited before the managed-config selection") {
			t.Fatalf("err = %v, want the exited-before-selection failure", err)
		}
	})

	t.Run("no prompt times out", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
		err := waitForSaveSelection(ses, 1, nil, 10*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the missing-prompt timeout", err)
		}
	})

	t.Run("waits for the second occurrence", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"printf "+shellQuote(saveSelectionPromptMarker+" config\n")+"; sleep 5")
		err := waitForSaveSelection(ses, 2, nil, 10*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the second-occurrence timeout", err)
		}
	})

	t.Run("missing expected text", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"printf '%s\\n' "+shellQuote(saveSelectionPromptMarker+" config")+" model; sleep 5")
		err := waitForSaveSelection(ses, 1, []string{"model", "missing"}, 10*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the missing-expected failure", err)
		}
	})

	t.Run("expected text shown", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"printf '%s\\n' "+shellQuote(saveSelectionPromptMarker+" config")+" model; sleep 5")
		if err := waitForSaveSelection(ses, 1, []string{"model"}, 3*time.Second); err != nil {
			t.Fatalf("waitForSaveSelection: %v", err)
		}
	})

	t.Run("finds the prompt behind the reap", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"trap '' HUP; ( sleep 0.1; printf '%s\\n' "+shellQuote(saveSelectionPromptMarker+" config")+" ) & exit 0")
		if err := waitForSaveSelection(ses, 1, nil, 5*time.Second); err != nil {
			t.Errorf("waitForSaveSelection: %v; want the prompt the reap nearly hid", err)
		}
	})
}

func TestWaitForLauncherExitReportsTimeoutAndNonZeroExit(t *testing.T) {
	t.Parallel()
	t.Run("timeout", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
		err := waitForLauncherExit(ses, 20*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not exit after managed-config selection") {
			t.Fatalf("err = %v, want the exit timeout failure", err)
		}
		if errors.Unwrap(err) == nil {
			t.Error("the exit timeout error does not preserve its cause")
		}
	})
	t.Run("non-zero exit", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 3")
		err := waitForLauncherExit(ses, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "exited 3 after managed-config selection, want 0") {
			t.Fatalf("err = %v, want the non-zero exit failure", err)
		}
	})
	t.Run("zero exit", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
		if err := waitForLauncherExit(ses, 3*time.Second); err != nil {
			t.Fatalf("waitForLauncherExit: %v", err)
		}
	})
}

func TestStepChooseExitWithSaveSelectionFailsWithoutSessionOrSelection(t *testing.T) {
	t.Parallel()
	t.Run("no session", func(t *testing.T) {
		t.Parallel()
		err := StepChooseExitWithSaveSelection(exitSaveAllKey, "").Run(&Context{TB: t})
		if err == nil || !strings.Contains(err.Error(), "no session") {
			t.Fatalf("err = %v, want the missing-session failure", err)
		}
	})
	t.Run("exits before selection", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "read choice; exit 0")
		err := StepChooseExitWithSaveSelection(exitSaveAllKey, "").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "exited before the managed-config selection") {
			t.Fatalf("err = %v, want the exited-before-selection failure", err)
		}
	})
	t.Run("switch failure", func(t *testing.T) {
		t.Parallel()
		script := "printf " + shellQuote(saveSelectionPromptMarker+" config\n") +
			"; read choice; read change; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepChooseExitWithSaveSelection(exitSaveAllKey, "2").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "did not ask for numbers to switch") {
			t.Fatalf("err = %v, want the missing-numbers-prompt failure", err)
		}
		if errors.Unwrap(err) == nil {
			t.Error("the missing-numbers-prompt error does not preserve its cause")
		}
	})
	t.Run("switch waits for the second selection", func(t *testing.T) {
		t.Parallel()
		script := "printf '%s\\n' " + shellQuote(saveSelectionPromptMarker+" config model") +
			"; read change; [ \"$change\" = c ] || exit 4; printf '" + saveSelectionNumbersMarker +
			"\\n'; read numbers; sleep 5"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := switchManagedConfigSelection(
			&Context{TB: t, Session: ses}, ses, "2", []string{"model"}, 100*time.Millisecond,
		)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the second-selection timeout", err)
		}
	})
	t.Run("non-zero exit", func(t *testing.T) {
		t.Parallel()
		script := "printf " + shellQuote(saveSelectionPromptMarker+" config\n") +
			"; read choice; [ \"$choice\" = " + exitSaveAllKey + " ] || exit 4" +
			"; read accept; [ \"$accept\" = " + saveSelectionAcceptKey + " ] || exit 5; exit 3"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepChooseExitWithSaveSelection(exitSaveAllKey, "").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "exited 3 after managed-config selection, want 0") {
			t.Fatalf("err = %v, want the non-zero exit failure", err)
		}
	})
}

func TestStepAcceptAllProposalsWithSaveSelectionFailsWithoutSessionOrSelection(t *testing.T) {
	t.Parallel()
	t.Run("no session", func(t *testing.T) {
		t.Parallel()
		err := StepAcceptAllProposalsWithSaveSelection("model").Run(&Context{TB: t})
		if err == nil || !strings.Contains(err.Error(), "no session") {
			t.Fatalf("err = %v, want the missing-session failure", err)
		}
	})
	t.Run("missing selection marker", func(t *testing.T) {
		t.Parallel()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "read answer; exit 0")
		err := StepAcceptAllProposalsWithSaveSelection(
			"model",
		).Run(&Context{TB: t, Session: ses, QuitPollInterval: shortQuitPollInterval})
		if err == nil || !strings.Contains(err.Error(), "without showing") {
			t.Fatalf("err = %v, want the missing-selection-marker failure", err)
		}
	})
	t.Run("missing expected text", func(t *testing.T) {
		t.Parallel()
		script := "printf 'Apply this change?\\n'; read proposal; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config\nmodel\n") + "; read selection; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAcceptAllProposalsWithSaveSelection(
			"missing",
		).Run(&Context{TB: t, Session: ses, QuitPollInterval: shortQuitPollInterval})
		if err == nil || !strings.Contains(err.Error(), `did not show "missing"`) {
			t.Fatalf("err = %v, want the missing-expected-text failure", err)
		}
	})
	t.Run("expected text only after the accept answer", func(t *testing.T) {
		t.Parallel()
		script := "printf 'Apply this change?\\n'; read proposal; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config\n"+
			"  a) Accept (default) - save the selected settings\n"+
			"  n) Save nothing - leave the managed config unchanged\n") +
			"; read selection; " +
			"printf 'model\\n'; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAcceptAllProposalsWithSaveSelection(
			"model",
		).Run(&Context{TB: t, Session: ses, QuitPollInterval: shortQuitPollInterval})
		if err == nil || !strings.Contains(err.Error(), `did not show "model"`) {
			t.Fatalf("err = %v, want the post-accept-text failure", err)
		}
	})
	t.Run("expected text only before the heading", func(t *testing.T) {
		t.Parallel()
		script := "printf 'Apply this change?\\n'; read proposal; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config provider.acme\n") +
			"; read selection; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config model\n") + "; read accept; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAcceptAllProposalsWithSaveSelection(
			"provider.acme",
		).Run(&Context{TB: t, Session: ses, QuitPollInterval: shortQuitPollInterval})
		if err == nil || !strings.Contains(err.Error(), `did not show "provider.acme"`) {
			t.Fatalf("err = %v, want the text-before-the-heading failure", err)
		}
	})
}

type stubHostStub struct{ fakeStubProvider }

func (stubHostStub) Addr() string { return "http://" + stubHost }

func stubHostContext(t *testing.T, ses *driver.Session) *Context {
	t.Helper()
	return &Context{
		TB: t, Session: ses, Stub: stubHostStub{},
		QuitPollInterval: shortQuitPollInterval,
	}
}

func secretHostQuestionLine(host string) string {
	return `Store the secret "STUB_API_KEY" for "` + host + `"? That host is neither the catalogue host of its ` +
		`provider nor an endpoint the session was started with. [y/N]: `
}

func TestRequireSecretHostQuestionNamesStubHost(t *testing.T) {
	t.Parallel()
	if err := requireSecretHostQuestionNamesStubHost("before "+secretHostQuestionLine(stubHost), stubHost); err != nil {
		t.Errorf("a question naming the stub host: %v", err)
	}
	if err := requireSecretHostQuestionNamesStubHost(
		secretHostQuestionMarker+`"STUB_API_KEY" for "`+stubHost+`"`, stubHost); err != nil {
		t.Errorf("a question without a question mark: %v", err)
	}
	if err := requireSecretHostQuestionNamesStubHost("no question here", stubHost); err == nil ||
		!strings.Contains(err.Error(), "no secret host question") {
		t.Errorf("no question: err = %v, want the missing-question error", err)
	}
	if err := requireSecretHostQuestionNamesStubHost(secretHostQuestionLine("other.example"), stubHost); err == nil ||
		!strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("another host: err = %v, want the wrong-host error", err)
	}
	if err := requireSecretHostQuestionNamesStubHost(
		secretHostQuestionMarker+"?"+stubHost, stubHost,
	); err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("a host after the question mark: err = %v, want the wrong-host error", err)
	}
	if err := requireSecretHostQuestionNamesStubHost(
		secretHostQuestionLine(stubHost)+secretHostQuestionLine("other.example"), stubHost,
	); err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("one question misnamed: err = %v, want the wrong-host error", err)
	}
	if !secretHostQuestionShown(secretHostQuestionLine(stubHost)) {
		t.Error("the secret host question was not recognised")
	}
	if secretHostQuestionShown("only an apply prompt") {
		t.Error("plain output was taken for the secret host question")
	}
}

func TestStepAssertSecretHostQuestionShown(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+secretHostQuestionLine(stubHost)+"'; exit 0")
	if _, err := ses.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	ses.DrainOutput(time.Second)
	if err := StepAssertSecretHostQuestionShown().Run(stubHostContext(t, ses)); err != nil {
		t.Errorf("a named question: %v", err)
	}
	if err := StepAssertSecretHostQuestionShown().Run(&Context{TB: t}); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Errorf("without a session: err = %v, want the missing-session error", err)
	}
	if err := StepAssertSecretHostQuestionShown().Run(&Context{TB: t, Session: ses}); err == nil ||
		!strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("without a stub: err = %v, want the missing-stub error", err)
	}
	noQuestion := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
	if _, err := noQuestion.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	noQuestion.DrainOutput(time.Second)
	if err := StepAssertSecretHostQuestionShown().Run(stubHostContext(t, noQuestion)); err == nil ||
		!strings.Contains(err.Error(), "no secret host question") {
		t.Errorf("without a question: err = %v, want the missing-question error", err)
	}
	wrongHost := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+secretHostQuestionLine("other.example")+"'; exit 0")
	if _, err := wrongHost.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	wrongHost.DrainOutput(time.Second)
	err := StepAssertSecretHostQuestionShown().Run(stubHostContext(t, wrongHost))
	if err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("a misnamed question: err = %v, want the wrong-host error", err)
	}
	if err != nil && errors.Unwrap(err) == nil {
		t.Errorf("the step error does not wrap its cause: %v", err)
	}
}

// TestStepAssertNoSecretHostQuestionShown pins the copy-off save's negative
// side: a launcher that trusts its own provisioned endpoint (#1525's copy-off
// route) saves the learned secret without the #1550 host question, and a
// partly read question is not yet an ask.
func TestStepAssertNoSecretHostQuestionShown(t *testing.T) {
	t.Parallel()
	silent := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf 'agents-sandbox learned: 1 services reached, 1 keys used.'; exit 0")
	if _, err := silent.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	silent.DrainOutput(time.Second)
	if err := StepAssertNoSecretHostQuestionShown().Run(stubHostContext(t, silent)); err != nil {
		t.Errorf("a save without a question: %v", err)
	}
	asked := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+secretHostQuestionLine(stubHost)+"'; exit 0")
	if _, err := asked.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	asked.DrainOutput(time.Second)
	if err := StepAssertNoSecretHostQuestionShown().Run(stubHostContext(t, asked)); err == nil ||
		!strings.Contains(err.Error(), "asked a secret host question") {
		t.Errorf("an asked save: err = %v, want the asked-question failure", err)
	}
	partial := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '%s' '"+strings.TrimSuffix(secretHostQuestionLine(stubHost), "[y/N]: ")+"'; exit 0")
	if err := StepAssertNoSecretHostQuestionShown().Run(stubHostContext(t, partial)); err != nil {
		t.Errorf("a partly read question judged as an ask: %v", err)
	}
	if err := StepAssertNoSecretHostQuestionShown().Run(&Context{TB: t}); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Errorf("without a session: err = %v, want the missing-session error", err)
	}
}

func TestStepChooseExitAnsweringSecretHostQuestion(t *testing.T) {
	t.Parallel()
	script := `read choice && [ "$choice" = s ] || exit 3; ` +
		`printf '` + secretHostQuestionLine(stubHost) + `'; ` +
		`read answer && [ "$answer" = y ] || exit 4; exit 0`
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		stubHostContext(t, ses),
	); err != nil {
		t.Fatalf("StepChooseExitAnsweringSecretHostQuestion: %v", err)
	}

	twoQuestions := `read choice && [ "$choice" = s ] || exit 3; ` +
		`printf '` + secretHostQuestionLine(stubHost) + `'; ` +
		`read first && [ "$first" = y ] || exit 4; ` +
		`printf '` + secretHostQuestionLine(stubHost) + `'; ` +
		`read second && [ "$second" = y ] || exit 5; exit 0`
	second := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", twoQuestions)
	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		stubHostContext(t, second),
	); err != nil {
		t.Fatalf("two host questions: %v", err)
	}

	noQuestion := driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c", `read choice && [ "$choice" = s ] || exit 3; exit 0`,
	)
	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		stubHostContext(t, noQuestion),
	); err != nil {
		t.Fatalf("without a host question: %v", err)
	}

	nonZero := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", `read choice; exit 3`)
	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		stubHostContext(t, nonZero),
	); err == nil || !strings.Contains(err.Error(), "exited 3, want 0") {
		t.Errorf("non-zero exit: err = %v, want the exit error", err)
	}

	wrongHost := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		`read choice; printf '`+secretHostQuestionLine("other.example")+`'; read answer; exit 0`)
	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		stubHostContext(t, wrongHost),
	); err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("wrong host: err = %v, want the wrong-host error", err)
	}

	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		&Context{TB: t},
	); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Errorf("without a session: err = %v, want the missing-session error", err)
	}
	if err := StepChooseExitAnsweringSecretHostQuestion(exitSaveAllKey).Run(
		&Context{TB: t, Session: ses},
	); err == nil || !strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("without a stub: err = %v, want the missing-stub error", err)
	}
}

func TestChooseExitAnsweringSecretHostQuestionExitErrors(t *testing.T) {
	t.Parallel()
	closed := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
	closed.Close()
	if err := chooseExitAnsweringSecretHostQuestion(
		closed, exitSaveAllKey, time.Second, stubHost, shortQuitPollInterval, 100*time.Millisecond,
	); err == nil || !strings.Contains(err.Error(), "use of closed file") {
		t.Errorf("a closed session: err = %v, want the write error", err)
	}

	slow := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 30")
	if err := chooseExitAnsweringSecretHostQuestion(
		slow, exitSaveAllKey, 100*time.Millisecond, stubHost, shortQuitPollInterval, 100*time.Millisecond,
	); err == nil || !strings.Contains(err.Error(), "the launcher did not exit within 100ms after the exit prompt") {
		t.Errorf("a run that does not exit: err = %v, want the timeout", err)
	}

	alive := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 30")
	start := time.Now()
	err := waitLauncherExit(alive, 100*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not exit") || time.Since(start) < 90*time.Millisecond {
		t.Errorf("waitLauncherExit on a running child: err = %v after %s, want its timeout", err, time.Since(start))
	}
	if err != nil && errors.Unwrap(err) == nil {
		t.Errorf("waitLauncherExit does not wrap its cause: %v", err)
	}
}

func TestAnswerSecretHostQuestionTickReportsMisnamedQuestionAndExit(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		"printf '"+secretHostQuestionLine("other.example")+"'; sleep 5")
	if err := ses.WaitForMarker(secretHostQuestionLine("other.example"), 5*time.Second); err != nil {
		t.Fatal(err)
	}
	offset := 0
	if done, err := answerSecretHostQuestionTick(ses, &offset, stubHost); done ||
		err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("tick on a misnamed question = %v, %v; want the wrong-host error", done, err)
	}

	sleeping := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
	if done, err := answerSecretHostQuestionTick(sleeping, &offset, stubHost); done || err != nil {
		t.Errorf("tick without a question = %v, %v; want to wait", done, err)
	}
	exited := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
	if _, err := exited.WaitExit(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if done, err := answerSecretHostQuestionTick(exited, &offset, stubHost); !done || err != nil {
		t.Errorf("tick on an exited session = %v, %v; want done", done, err)
	}
	if done, err := answerApplyPromptTick(exited, &offset, stubHost); !done || err != nil {
		t.Errorf("apply tick on an exited session = %v, %v; want done", done, err)
	}
}

func TestCompleteLearnPromptRequiresTheAnswerSuffixOfBothPromptKinds(t *testing.T) {
	t.Parallel()
	partialHost := strings.TrimSuffix(secretHostQuestionLine(stubHost), "[y/N]: ")
	partialApply := strings.TrimSuffix(completeApplyPrompt, "  default [s]\n")
	if _, ok := completeLearnPrompt(partialHost, []learnPrompt{secretHostPrompt}); ok {
		t.Error("a host question without its suffix was complete")
	}
	if _, ok := completeLearnPrompt(partialApply, []learnPrompt{applyChangePrompt}); ok {
		t.Error("an apply prompt without its suffix was complete")
	}
	if _, ok := completeLearnPrompt(
		partialHost+"\n"+completeApplyPrompt, []learnPrompt{secretHostPrompt, applyChangePrompt},
	); ok {
		t.Error("a later complete prompt was read past a partly read earlier one")
	}
	if got, ok := completeLearnPrompt(
		secretHostQuestionLine(stubHost), []learnPrompt{secretHostPrompt, applyChangePrompt},
	); !ok || !got.hostQuestion {
		t.Errorf("host prompt = %+v, %v; want the complete host question", got, ok)
	}
	if got, ok := completeLearnPrompt(
		completeApplyPrompt, []learnPrompt{secretHostPrompt, applyChangePrompt},
	); !ok || got.hostQuestion || string(got.answer) != applyFindingKey+"\n" {
		t.Errorf("apply prompt = %+v, %v; want the complete apply prompt", got, ok)
	}
	if got, ok := completeLearnPrompt(
		completeApplyPrompt+secretHostQuestionLine(stubHost),
		[]learnPrompt{secretHostPrompt, applyChangePrompt},
	); !ok || got.hostQuestion {
		t.Errorf("both prompts = %+v, %v; want the earliest complete prompt", got, ok)
	}
}

func TestAnswerPromptTickWritesNothingWhileThePromptIsIncomplete(t *testing.T) {
	t.Parallel()
	partialHost := strings.TrimSuffix(secretHostQuestionLine(stubHost), "[y/N]: ")
	release := filepath.Join(t.TempDir(), "release")
	script := `printf '%s' ` + shellQuote(partialHost) + `; ` +
		`while [ ! -e ` + shellQuote(release) + ` ]; do sleep 0.02; done; printf '[y/N]: '; ` +
		`read answer && [ "$answer" = y ] || exit 7; exit 0`
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := ses.WaitForMarker(partialHost, 5*time.Second); err != nil {
		t.Fatal(err)
	}
	offset := 0
	if done, err := answerApplyPromptTick(ses, &offset, stubHost); done || err != nil {
		t.Errorf("tick on a partial prompt = %v, %v; want to wait", done, err)
	}
	if offset != 0 {
		t.Errorf("tick on a partial prompt moved the offset to %d", offset)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ses.WaitForMarker("[y/N]: ", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	if done, err := answerApplyPromptTick(ses, &offset, stubHost); done || err != nil {
		t.Errorf("tick on the completed prompt = %v, %v; want to answer", done, err)
	}
	if code, waitErr := ses.WaitExit(5 * time.Second); waitErr != nil || code != 0 {
		t.Errorf("after the completed prompt: exit %d, %v; want 0", code, waitErr)
	}
}

func TestStepAnswerApplyPromptsNeedsSessionAndStub(t *testing.T) {
	t.Parallel()
	if err := StepAnswerApplyPrompts().Run(&Context{TB: t}); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Errorf("without a session: err = %v, want the missing-session error", err)
	}
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
	if err := StepAnswerApplyPrompts().Run(&Context{TB: t, Session: ses}); err == nil ||
		!strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("without a stub: err = %v, want the missing-stub error", err)
	}
}

func TestAnswerApplyPromptsAnswersHostQuestionThenApplyPrompt(t *testing.T) {
	t.Parallel()
	script := `printf '` + secretHostQuestionLine(stubHost) + `'; ` +
		`read answer && [ "$answer" = y ] || exit 4; ` +
		`printf '%s' ` + shellQuote(completeApplyPrompt) + `; ` +
		`read second && [ "$second" = a ] || exit 5; exit 0`
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)

	if err := answerApplyPrompts(ses, 2*time.Second, stubHost, shortQuitPollInterval); err != nil {
		t.Fatalf("answerApplyPrompts: %v", err)
	}
}

func TestVerifyApplyPromptsOutputChecksTheHostQuestion(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, script string) error {
		t.Helper()
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		if _, err := ses.WaitExit(5 * time.Second); err != nil {
			t.Fatal(err)
		}
		ses.DrainOutput(time.Second)
		return verifyApplyPromptsOutput(ses, stubHost)
	}
	if err := run(t, `printf 'Apply this change?\n'`); err != nil {
		t.Errorf("apply prompt without a host question: %v", err)
	}
	if err := run(t, `printf '`+secretHostQuestionLine(stubHost)+`\nApply this change?\n'`); err != nil {
		t.Errorf("named host question: %v", err)
	}
	err := run(t, `printf '`+secretHostQuestionLine("other.example")+`\nApply this change?\n'`)
	if err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("misnamed host question: err = %v, want the wrong-host error", err)
	}
	if err != nil && errors.Unwrap(err) == nil {
		t.Errorf("the output error does not wrap its cause: %v", err)
	}
	if err := run(t, `printf 'done\n'`); err == nil ||
		!strings.Contains(err.Error(), "without showing an apply prompt") {
		t.Errorf("no apply prompt: err = %v, want the missing-prompt error", err)
	}
}

func TestAnswerApplyPromptsAnswersSecretHostQuestionWithYes(t *testing.T) {
	t.Parallel()
	script := `printf '` + secretHostQuestionLine(stubHost) + `'; ` +
		`read answer && [ "$answer" = y ] || exit 4; ` +
		`printf '%s' ` + shellQuote(completeApplyPrompt) + `; ` +
		`read second && [ "$second" = a ] || exit 5; exit 0`
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := answerApplyPrompts(ses, 10*time.Second, stubHost, shortQuitPollInterval); err != nil {
		t.Fatalf("answerApplyPrompts: %v", err)
	}

	wrongHost := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
		`printf '`+secretHostQuestionLine("other.example")+`'; read answer; exit 3`)
	err := answerApplyPrompts(wrongHost, 5*time.Second, stubHost, shortQuitPollInterval)
	if err == nil || !strings.Contains(err.Error(), "did not name the stub host") {
		t.Errorf("wrong host: answerApplyPrompts = %v, want the wrong-host error", err)
	}
}

// TestAnswerApplyPromptsWaitsForAFullyReadPromptAfterAnAnswer pins that a partly
// printed host question after the first answer is not mistaken for an apply
// prompt: the step waits for the host question's answer suffix and sends no
// Apply answer into it.
func TestAnswerApplyPromptsWaitsForAFullyReadPromptAfterAnAnswer(t *testing.T) {
	t.Parallel()
	partialHost := strings.TrimSuffix(secretHostQuestionLine(stubHost), "[y/N]: ")
	script := `printf '%s' ` + shellQuote(completeApplyPrompt) + `; ` +
		`read first && [ "$first" = a ] || exit 4; ` +
		`printf '%s' ` + shellQuote(partialHost) + `; ` +
		`sleep 0.05; ` +
		`printf '[y/N]: '; ` +
		`read second && [ "$second" = y ] || exit 5; exit 0`
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := answerApplyPrompts(ses, 5*time.Second, stubHost, shortQuitPollInterval); err != nil {
		t.Fatalf("answerApplyPrompts: %v", err)
	}
}

func TestSecretHostQuestionIsJudgedOnlyWhenCompleteAndByTheExactHost(t *testing.T) {
	t.Parallel()
	line := secretHostQuestionLine("stub.example")

	if secretHostQuestionShown(strings.TrimSuffix(line, "[y/N]: ")) || !secretHostQuestionShown(line) {
		t.Error("the question is shown exactly when its answer suffix is read")
	}
	if err := requireSecretHostQuestionNamesStubHost(line, "stub.example"); err != nil {
		t.Errorf("the stub host = %v, want it accepted", err)
	}
	other := secretHostQuestionLine("stub.example.evil")
	if err := requireSecretHostQuestionNamesStubHost(other, "stub.example"); err == nil {
		t.Error("a host that only starts with the stub host was accepted")
	}
}

// TestStepAnswerHomeVolumeOfferDeclinesAskedOffer pins the answering step's
// happy path: the launcher asks (the run switched the raw host-config copy
// off), the step answers no so the volume the previous launch of the shared
// project created is kept, and it only returns after the launcher reports the
// volume settled.
func TestStepAnswerHomeVolumeOfferDeclinesAskedOffer(t *testing.T) {
	t.Parallel()
	script := "echo 'provision-host-config is off, but home volume \"vol-real\" may hold a copy of " +
		"your host config from before, credentials included.'; " +
		"echo 'Start with a new home volume? A stopped project VM, if present, will be removed with anything installed in it. [y/N]: '; " +
		"read choice && [ \"$choice\" = n ] || exit 7; " +
		"echo 'Keeping home volume \"vol-real\". starts a new one later.'; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	step := StepAnswerHomeVolumeOffer()
	if err := step.Run(&Context{TB: t, Session: ses, Spec: driver.Spec{ReadyMarker: "📁 /workspace"}}); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	if step.Name != "the user declines a new home volume, if the launcher offers one" {
		t.Errorf("step name = %q, want the declining step's name", step.Name)
	}
	code, err := ses.WaitExit(2 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("child exited %d (%v), want 0 (the n answer refused or the settle marker never showed)", code, err)
	}
}

// TestStepAnswerHomeVolumeOfferDoesNothingWhenNotAsked pins that a launch whose
// launcher shows the readiness marker before any offer is left alone: the step
// races the question against the progress signals, so a question that arrives
// after a progress signal wins is never the step's to answer — the launcher's
// later stage prints its own prompt and never took the step's input.
func TestStepAnswerHomeVolumeOfferDoesNothingWhenNotAsked(t *testing.T) {
	t.Parallel()
	script := "echo '📁 /workspace something the editor drew'; read marker; exit 5"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t, Session: ses, Spec: driver.Spec{ReadyMarker: "📁 /workspace"}}); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	if ses.HasExited() {
		t.Fatalf("child exited although the step raced the readiness marker and wrote nothing")
	}
}

// shortStepBudget is the timeout factor host-side tests set on their Context:
// a step's launcher is a shell child whose markers are immediate, so a failing
// wait must surface quickly instead of waiting out the VM suite's minutes.
func shortStepBudget(t *testing.T) float64 {
	t.Helper()
	return 0.02
}

// shortQuitPollInterval is the quit/apply-key poll cadence host-side tests pass
// on their Context: a shell child answers immediately, while the real VM suite
// keeps driver.QuitPressInterval.
const shortQuitPollInterval = 5 * time.Millisecond

func TestLauncherExitWaitDefaultsToOneSecond(t *testing.T) {
	t.Parallel()
	if launcherExitTimeout != time.Second {
		t.Fatalf("launcherExitTimeout = %s, want 1s", launcherExitTimeout)
	}
	if got := (&Context{}).launcherExitWait(); got != time.Second {
		t.Fatalf("launcherExitWait() = %s, want 1s", got)
	}
}

// TestStepAnswerHomeVolumeOfferRacesTheTUIWhenMarkerless pins the no-marker
// shape (opencode2 and pi's specs name no readiness marker and take over the
// screen): the step treats the launcher's drawn TUI as the launcher's progress
// past the offer window, so a launch that never asks is answered by no one. The
// script draws the sequence with printf's octal escape: the CI runner's sh is
// dash, whose printf prints a \xHH escape literally.
func TestStepAnswerHomeVolumeOfferRacesTheTUIWhenMarkerless(t *testing.T) {
	t.Parallel()
	script := "printf 'launcher output\\n\\033[?1049h tui\\n'; read marker; exit 5"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	c := &Context{TB: t, Session: ses, Spec: driver.Spec{}, TimeoutFactor: shortStepBudget(t)}
	if err := StepAnswerHomeVolumeOffer().Run(c); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	if code, err := ses.WaitExit(100 * time.Millisecond); err == nil || code != 0 {
		t.Fatalf("child exited %d (%v). the step must have let the read it never answered block", code, err)
	}
}

// TestStepAnswerHomeVolumeOfferWaitsForTheDrawnTUIWhenMarkerless pins the
// no-marker shape against a launch whose TUI takes a moment: the step waits
// until the launcher drew its screen, so a launcher whose first poll showed
// neither the offer nor the TUI was never answered for.
func TestStepAnswerHomeVolumeOfferWaitsForTheDrawnTUIWhenMarkerless(t *testing.T) {
	t.Parallel()
	script := "sleep 0.02; printf 'launcher output\\n\\033[?1049h drawn tui\\n'; read marker; exit 5"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	c := &Context{TB: t, Session: ses, Spec: driver.Spec{}, TimeoutFactor: shortStepBudget(t)}
	if err := StepAnswerHomeVolumeOffer().Run(c); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	if !strings.Contains(driver.StripANSI(ses.Output()), "drawn tui") {
		t.Fatalf("the step returned before the launcher's drawn TUI:\n%s", driver.StripANSI(ses.Output()))
	}
}

// TestStepAnswerHomeVolumeOfferWaitsForADeferredQuestion pins that the step
// keeps polling past an output that shows neither the question nor progress:
// the child withholds both for a moment, and the step only answers once the
// question arrives.
func TestStepAnswerHomeVolumeOfferWaitsForADeferredQuestion(t *testing.T) {
	t.Parallel()
	script := "sleep 0.02; echo 'Start with a new home volume? [y/N]: '; read choice && [ \"$choice\" = n ] || exit 7; " +
		"echo 'Keeping home volume \"vol-real\".'; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t, Session: ses, Spec: driver.Spec{}}); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	code, err := ses.WaitExit(2 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("child exited %d (%v). the step must answer after the deferred question", code, err)
	}
}

// TestStepAnswerHomeVolumeOfferFindsTheSettleMarkerBehindTheReap pins the
// settle wait against a reap that lands before the pty read loop has taken the
// launcher's last output: the waiting poll then sees the exited child and
// still-empty output, which a CI runner whose reader lagged turned into
// `the session exited before any of ["Keeping home volume"]`. The fake's
// settle marker is printed by a grandchild that outlives the launcher, so the
// exit is already reaped while the marker is still pending, and the wait must
// drain it before reporting the exit. The HUP ignore precedes the fork, so
// the subshell survives the pty session leader's exit deterministically.
func TestStepAnswerHomeVolumeOfferFindsTheSettleMarkerBehindTheReap(t *testing.T) {
	t.Parallel()
	script := "trap '' HUP; echo 'Start with a new home volume? [y/N]: '; read choice && [ \"$choice\" = n ] || exit 7; " +
		"( sleep 0.1; echo 'Keeping home volume \"vol-real\".' ) & exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t, Session: ses, Spec: driver.Spec{}}); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	code, err := ses.WaitExit(2 * time.Second)
	if err != nil || code != 0 {
		t.Fatalf("child exited %d (%v). the step must see the settle marker the reap nearly hid", code, err)
	}
}

// TestWaitOfferProgressFindsTheOfferQuestionBehindTheReap pins the race wait
// the same way: a launcher that dies immediately while its offer question is
// still pending in the pty looks like an early exit, but the question is
// evidence the launcher asked, so the wait drains before it reports an exit.
// The HUP ignore precedes the fork, so the grandchild survives the pty
// session leader's exit deterministically.
func TestWaitOfferProgressFindsTheOfferQuestionBehindTheReap(t *testing.T) {
	t.Parallel()
	script := "trap '' HUP; ( sleep 0.1; echo 'Start with a new home volume? [y/N]: ' ) & exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	winner, err := waitOfferProgress(ses, &Context{TB: t, Session: ses, Spec: driver.Spec{}}, 5*time.Second)
	if err != nil || winner != 0 {
		t.Fatalf("waitOfferProgress = winner %d, err %v; want the deferred question found", winner, err)
	}
}

// TestStepAnswerHomeVolumeOfferSurfacesAWriteFailure pins the answering step's
// own write failure: a closed session refuses the write, and the step names the
// failed answer with its cause rather than falling through to a wait the
// launcher cannot answer.
func TestStepAnswerHomeVolumeOfferSurfacesAWriteFailure(t *testing.T) {
	t.Parallel()
	script := "echo 'Start with a new home volume? [y/N]: '; sleep 10"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(driver.StripANSI(ses.Output()), "Start with a new home volume?") {
			break
		}
		time.Sleep(10 * time.Millisecond) //testenv:allow the write-failure unit waits for a live PTY child's output
	}
	ses.Close()
	err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t, Session: ses, Spec: driver.Spec{ReadyMarker: "📁 /workspace"}})
	if err == nil || !strings.Contains(err.Error(), "answer the new-home-volume question") {
		t.Fatalf("err = %v, want the answered-question failure", err)
	}
	if errors.Unwrap(err) == nil {
		t.Fatalf("err = %v, want the write failure as its cause", err)
	}
}

// TestStepAnswerHomeVolumeOfferReportsANoSettleLauncher pins the settle wait's
// failure: the launcher took the answer and left before the settle notice, so
// the step reports the ask rather than promising a kept volume it cannot see.
func TestStepAnswerHomeVolumeOfferReportsANoSettleLauncher(t *testing.T) {
	t.Parallel()
	script := "echo 'Start with a new home volume? [y/N]: '; read choice && [ \"$choice\" = n ] || exit 7; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	if err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t, Session: ses, Spec: driver.Spec{}}); err == nil ||
		!strings.Contains(err.Error(), "Keeping home volume") {
		t.Fatalf("err = %v, want the settle-marker failure", err)
	}
}

// TestStepAnswerHomeVolumeOfferRacesTheTUIPastADelayedReadinessMarker pins the
// marker-set shape against a launcher that draws its full-screen TUI first: a
// spec with a readiness marker keeps waiting for it, so the step returns only
// after the marker the launcher printed behind its TUI, never at the TUI.
func TestStepAnswerHomeVolumeOfferRacesTheTUIPastADelayedReadinessMarker(t *testing.T) {
	t.Parallel()
	script := "printf 'launcher output\\n\\033[?1049h tui\\n'; sleep 0.3; echo '📁 /workspace something the editor drew'; " +
		"read marker; exit 5"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	spec := driver.Spec{ReadyMarker: "📁 /workspace"}
	c := &Context{TB: t, Session: ses, Spec: spec, TimeoutFactor: shortStepBudget(t)}
	if err := StepAnswerHomeVolumeOffer().Run(c); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	output := driver.StripANSI(ses.Output())
	if !strings.Contains(output, "📁 /workspace") {
		t.Fatalf("the step returned before the readiness marker it races:\n%s", output)
	}
}

// TestStepAnswerHomeVolumeOfferWaitsPastTheEnvKeyDialog pins the imported-key
// shape: claude-code no longer asks about the key agents-sandbox pre-approved,
// so the question's marker is not among the race markers and the step keeps
// waiting for the harness's own readiness signal before it resolves.
func TestStepAnswerHomeVolumeOfferWaitsPastTheEnvKeyDialog(t *testing.T) {
	t.Parallel()
	script := "echo 'Detected a custom API key in your environment'; sleep 0.15; echo '📁 /workspace'; read marker; exit 5"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	c := &Context{
		TB:            t,
		Session:       ses,
		Agent:         claudeCodeAgentName,
		Harness:       Harnesses[claudeCodeAgentName],
		Spec:          driver.Spec{ReadyMarker: "📁 /workspace"},
		TimeoutFactor: shortStepBudget(t),
	}
	if err := StepAnswerHomeVolumeOffer().Run(c); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	if !strings.Contains(driver.StripANSI(ses.Output()), "📁 /workspace") {
		t.Fatalf(
			"the step returned at the env-key question instead of the harness marker:\n%s",
			driver.StripANSI(ses.Output()),
		)
	}
}

// TestStepAnswerHomeVolumeOfferRacesTheSetupScreenMarker pins the setup-screen
// marker in the race: a harness with a first-start setup screen must leave the
// step at that screen (the launcher reached its setup), never at the offer
// question a launcher that later asks would print — the offer precedes the
// setup screen, so a winner at the screen's marker proves the volume was
// settled rather than asked.
func TestStepAnswerHomeVolumeOfferRacesTheSetupScreenMarker(t *testing.T) {
	t.Parallel()
	script := "echo 'Ctrl+C exit setup'; sleep 0.15; echo 'Start with a new home volume? [y/N]: '; read marker; exit 5"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	c := &Context{
		TB: t, Session: ses, Spec: driver.Spec{ReadyMarker: "ready"},
		Harness: Harness{Drive: Driving{Setup: &SetupScreen{Marker: "Ctrl+C exit setup", ExitKeys: []byte{9}}}},
	}
	if err := StepAnswerHomeVolumeOffer().Run(c); err != nil {
		t.Fatalf("StepAnswerHomeVolumeOffer: %v", err)
	}
	if strings.Contains(driver.StripANSI(ses.Output()), newHomeVolumeQuestion) {
		t.Fatalf("the step raced past the setup screen to the offer question:\n%s", driver.StripANSI(ses.Output()))
	}
}

// TestStepAnswerHomeVolumeOfferReportsAnEarlyExitAfterTheTUI pins that a
// launcher that draws its screen and leaves is reported as an exit: the drawn
// TUI is progress only while the launcher is alive, and the exit's own error
// names it.
func TestStepAnswerHomeVolumeOfferReportsAnEarlyExitAfterTheTUI(t *testing.T) {
	t.Parallel()
	script := "printf 'launcher output\\n\\033[?1049h drawn tui\\n'; exit 4"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	// A drawn TUI counts as progress while the launcher runs, so the exit must
	// be observed before the step looks.
	require.Eventually(t, ses.HasExited, 10*time.Second, time.Millisecond)
	c := &Context{TB: t, Session: ses, Spec: driver.Spec{}, TimeoutFactor: shortStepBudget(t)}
	if err := StepAnswerHomeVolumeOffer().Run(c); err == nil ||
		!strings.Contains(err.Error(), "exited before") {
		t.Fatalf("err = %v, want the exited-before-any-progress failure", err)
	}
}

// TestStepAnswerHomeVolumeOfferReportsAnExitedLauncher pins the failure when the
// launcher leaves before any race marker appears: the step's wait reports the
// exit rather than answering a question that no longer exists.
func TestStepAnswerHomeVolumeOfferReportsAnExitedLauncher(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
	if err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t, Session: ses, Spec: driver.Spec{ReadyMarker: "📁 /workspace"}}); err == nil ||
		!strings.Contains(err.Error(), "exited before") {
		t.Fatalf("err = %v, want the exited-before-any-marker failure", err)
	}
}

func TestStepAnswerHomeVolumeOfferNeedsASession(t *testing.T) {
	t.Parallel()
	if err := StepAnswerHomeVolumeOffer().Run(&Context{TB: t}); err == nil ||
		!strings.Contains(err.Error(), "no session") {
		t.Fatalf("StepAnswerHomeVolumeOffer without a session = %v, want the missing-session error", err)
	}
}
