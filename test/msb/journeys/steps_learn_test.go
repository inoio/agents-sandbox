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
	defer restore()
	if err := state.WithHomeState(key, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "vol-real"
		return true, nil
	}); err != nil {
		t.Fatalf("seed the pre-run home volume: %v", err)
	}

	if err := StepSeedLearnSession().Run(ctx); err != nil {
		t.Fatalf("StepSeedLearnSession: %v", err)
	}

	record, ok, err := learn.ReadSession(key)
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
		defer restore()
		// Write a state file that exists but records no home volume.
		if err := state.WithHomeState(key, func(_ *state.HomeState, _ bool) (bool, error) {
			return true, nil
		}); err != nil {
			t.Fatalf("seed an empty home state: %v", err)
		}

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

func TestExitChoiceLabelNamesThePromptsChoices(t *testing.T) {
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
	t.Run("a recorded session with baseline and capture passes", func(t *testing.T) {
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
		err := StepAssertLearnSessionPending().Run(pendingLearnContext(t))
		if !errors.Is(err, os.ErrNotExist) {
			t.Errorf("error = %v, want the missing state file", err)
		}
	})

	t.Run("an unreadable state file keeps its cause", func(t *testing.T) {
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
	for _, entry := range []struct {
		name, content, wantError string
	}{
		{"placeholder", `{"OPENAI_API_KEY":"${OPENAI_API_KEY}"}`, ""},
		{"plain-text key", `{"OPENAI_API_KEY":"` + exposedLoginKeyValue + `"}`, "still holds the plain-text key"},
		{"no placeholder", `{}`, "does not hold the"},
	} {
		t.Run(entry.name, func(t *testing.T) {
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

func TestAnswerApplyPromptsAnswersUntilTheProcessExits(t *testing.T) {
	ses := driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c", "printf 'Apply this change?\\n'; read first; read second; exit 0",
	)

	if err := answerApplyPrompts(ses, 10*time.Second); err != nil {
		t.Fatalf("answerApplyPrompts: %v", err)
	}
}

func TestStepChooseExitWithSaveSelectionSwitchesBeforeAccepting(t *testing.T) {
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
	script := "printf 'Apply this change?\\n'; read proposal; " +
		"printf \"Save the session's changes to config\\nmodel\\n\"; read selection; exit 0"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
	ctx := &Context{TB: t, Session: ses}
	step := StepAcceptAllProposalsWithSaveSelection("model")

	if err := step.Run(ctx); err != nil {
		t.Fatalf("StepAcceptAllProposalsWithSaveSelection: %v", err)
	}
}

func TestAnswerApplyPromptsRequiresAnApplyPrompt(t *testing.T) {
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "printf 'done\\n'; exit 0")

	err := answerApplyPrompts(ses, 10*time.Second)

	if err == nil || !strings.Contains(err.Error(), `without showing "Apply this change?"`) {
		t.Fatalf("answerApplyPrompts = %v, want the missing-apply-prompt error", err)
	}
}

func TestAnswerApplyPromptsReportsAReplayThatDoesNotExit(t *testing.T) {
	ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "while read line; do :; done")

	err := answerApplyPrompts(ses, time.Second)

	if err == nil || !strings.Contains(err.Error(), "while answering the apply prompts") {
		t.Fatalf("answerApplyPrompts = %v, want the answering budget to run out", err)
	}
}

func TestAnswerApplyPromptsReportsANonZeroExit(t *testing.T) {
	ses := driver.MustStartUnderPTY(
		t, t.TempDir(), nil, "sh", "-c", "printf 'Apply this change?\\n'; read answer; exit 3",
	)

	err := answerApplyPrompts(ses, 10*time.Second)

	if err == nil || !strings.Contains(err.Error(), "exited 3") {
		t.Fatalf("answerApplyPrompts = %v, want the non-zero exit", err)
	}
}

func TestWaitForSaveSelectionWaitsForPromptOccurrenceAndExpectedText(t *testing.T) {
	t.Run("exits before prompt", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
		err := waitForSaveSelection(ses, 1, nil, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "exited before the managed-config selection") {
			t.Fatalf("err = %v, want the exited-before-selection failure", err)
		}
	})

	t.Run("no prompt times out", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
		err := waitForSaveSelection(ses, 1, nil, 100*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the missing-prompt timeout", err)
		}
	})

	t.Run("waits for the second occurrence", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"printf "+shellQuote(saveSelectionPromptMarker+" config\n")+"; sleep 5")
		err := waitForSaveSelection(ses, 2, nil, 100*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the second-occurrence timeout", err)
		}
	})

	t.Run("missing expected text", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"printf '%s\\n' "+shellQuote(saveSelectionPromptMarker+" config")+" model; sleep 5")
		err := waitForSaveSelection(ses, 1, []string{"model", "missing"}, 100*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not show") {
			t.Fatalf("err = %v, want the missing-expected failure", err)
		}
	})

	t.Run("expected text shown", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c",
			"printf '%s\\n' "+shellQuote(saveSelectionPromptMarker+" config")+" model; sleep 5")
		if err := waitForSaveSelection(ses, 1, []string{"model"}, 3*time.Second); err != nil {
			t.Fatalf("waitForSaveSelection: %v", err)
		}
	})
}

func TestWaitForLauncherExitReportsTimeoutAndNonZeroExit(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "sleep 5")
		err := waitForLauncherExit(ses, 50*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), "did not exit after managed-config selection") {
			t.Fatalf("err = %v, want the exit timeout failure", err)
		}
		if errors.Unwrap(err) == nil {
			t.Error("the exit timeout error does not preserve its cause")
		}
	})
	t.Run("non-zero exit", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 3")
		err := waitForLauncherExit(ses, 3*time.Second)
		if err == nil || !strings.Contains(err.Error(), "exited 3 after managed-config selection, want 0") {
			t.Fatalf("err = %v, want the non-zero exit failure", err)
		}
	})
	t.Run("zero exit", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "exit 0")
		if err := waitForLauncherExit(ses, 3*time.Second); err != nil {
			t.Fatalf("waitForLauncherExit: %v", err)
		}
	})
}

func TestStepChooseExitWithSaveSelectionFailsWithoutSessionOrSelection(t *testing.T) {
	t.Run("no session", func(t *testing.T) {
		err := StepChooseExitWithSaveSelection(exitSaveAllKey, "").Run(&Context{TB: t})
		if err == nil || !strings.Contains(err.Error(), "no session") {
			t.Fatalf("err = %v, want the missing-session failure", err)
		}
	})
	t.Run("exits before selection", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "read choice; exit 0")
		err := StepChooseExitWithSaveSelection(exitSaveAllKey, "").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "exited before the managed-config selection") {
			t.Fatalf("err = %v, want the exited-before-selection failure", err)
		}
	})
	t.Run("switch failure", func(t *testing.T) {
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
	t.Run("no session", func(t *testing.T) {
		err := StepAcceptAllProposalsWithSaveSelection("model").Run(&Context{TB: t})
		if err == nil || !strings.Contains(err.Error(), "no session") {
			t.Fatalf("err = %v, want the missing-session failure", err)
		}
	})
	t.Run("missing selection marker", func(t *testing.T) {
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", "read answer; exit 0")
		err := StepAcceptAllProposalsWithSaveSelection("model").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), "without showing") {
			t.Fatalf("err = %v, want the missing-selection-marker failure", err)
		}
	})
	t.Run("missing expected text", func(t *testing.T) {
		script := "printf 'Apply this change?\\n'; read proposal; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config\nmodel\n") + "; read selection; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAcceptAllProposalsWithSaveSelection("missing").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), `did not show "missing"`) {
			t.Fatalf("err = %v, want the missing-expected-text failure", err)
		}
	})
	t.Run("expected text only after the accept answer", func(t *testing.T) {
		script := "printf 'Apply this change?\\n'; read proposal; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config\n"+
			"  a) Accept (default) - save the selected settings\n"+
			"  n) Save nothing - leave the managed config unchanged\n") +
			"; read selection; " +
			"printf 'model\\n'; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAcceptAllProposalsWithSaveSelection("model").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), `did not show "model"`) {
			t.Fatalf("err = %v, want the post-accept-text failure", err)
		}
	})
	t.Run("expected text only before the heading", func(t *testing.T) {
		script := "printf 'Apply this change?\\n'; read proposal; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config provider.acme\n") +
			"; read selection; " +
			"printf " + shellQuote(saveSelectionPromptMarker+" config model\n") + "; read accept; exit 0"
		ses := driver.MustStartUnderPTY(t, t.TempDir(), nil, "sh", "-c", script)
		err := StepAcceptAllProposalsWithSaveSelection("provider.acme").Run(&Context{TB: t, Session: ses})
		if err == nil || !strings.Contains(err.Error(), `did not show "provider.acme"`) {
			t.Fatalf("err = %v, want the text-before-the-heading failure", err)
		}
	})
}
