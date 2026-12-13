package journeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/learn"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The launcher's learn exit prompt asks whether to save what the session
// learned; the journey answers it after the harness TUI is gone, so StepQuit
// waits for this line rather than for the process to exit.
const learnExitPromptMarker = "Save what agents-sandbox learned from this session?"

// exitSaveAllKey answers the learn exit prompt with "s" (Save all): the exit
// step takes a plain string, so the key is named here rather than imported from
// learn, whose exit keys are unexported.
const exitSaveAllKey = "s"

// exitNotNowKey answers the learn exit prompt with "n" (Not now): the
// preliminary `config learn` journey run reaches the TUI, quits, and writes
// nothing, leaving the home volume and VM-derived state it created for the
// replay. The key is named here for the same reason as exitSaveAllKey.
const exitNotNowKey = "n"

// The applier's per-finding prompt belongs to analyser's unexported
// applyFindingKey and skipFindingKey, so they are named here like the exit
// keys: applyFindingKey answers one finding's Select with "a" (Apply) and
// skipFindingKey with "s" (Skip).
const (
	applyFindingKey = "a"
	skipFindingKey  = "s"
)

// consentOfferMarker is the wording the write-back's D8 consent prompt carries
// when a provider is new to the managed config. It names no value, so a journey
// can assert the consent was offered without knowing the secret.
const consentOfferMarker = "The provider was not configured in your managed config"

// declareOfferMarker is the first-run offer to authorize paths the reviewed
// transfer policy left unreviewed. Accepting it records the decoded path in
// learn.safe-key-patterns for this checkout.
const declareOfferMarker = "Authorize these paths for this checkout's config transfer?"

// declarePollInterval is how often StepAcceptDeclareOffer checks for the next
// per-level offer while the seed re-walks an accepted path.
const declarePollInterval = 100 * time.Millisecond

// learnArtefactStartedUnix names the seeded artefact: channel.Save keys a
// session's artefact by its start time, and config learn loads it back through
// the recorded path. Any fixed instant works; it only has to be the same one the
// record and the save use.
const learnArtefactStartedUnix = 1763458200

// StepQuit quits the harness and waits for the launcher's learn exit prompt, so
// the journey can answer it in StepChooseExit. The prompt holds the process
// open, so the step does not wait for its exit. The budget scales with the smoke
// timeout factor, like driver.Quit.
func StepQuit() Step {
	return Step{Name: "the user quits the harness and the learn exit prompt appears", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if len(c.Spec.QuitKey) == 0 {
			return errors.New("the harness has no quit key")
		}
		budget := scaled(driver.QuitTimeout)
		return driver.QuitUntilMarker(ses, c.Spec.QuitKey, learnExitPromptMarker, budget)
	}}
}

// exitChoiceLabel names a learn exit prompt key as the prompt shows it.
func exitChoiceLabel(key string) string {
	switch key {
	case exitSaveAllKey:
		return "Save all"
	case exitNotNowKey:
		return "Not now"
	}
	return strconv.Quote(key)
}

// StepChooseExit answers the learn exit prompt with key (the launcher's
// r/s/n choice) and waits for the launcher to exit 0. Answering "Save all" runs
// the analysis/save path before the process exits, so the post-answer wait uses
// the larger ExitSaveTimeout rather than the quit budget.
func StepChooseExit(key string) Step {
	return Step{Name: "the user answers the exit prompt with " + exitChoiceLabel(key), Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err = writeLine(c, key); err != nil {
			return err
		}
		code, err := ses.WaitExit(scaled(driver.ExitSaveTimeout))
		if err != nil {
			return fmt.Errorf("the launcher did not exit after the exit prompt: %w", err)
		}
		if code != 0 {
			return fmt.Errorf("the launcher exited %d, want 0", code)
		}
		return nil
	}}
}

// StepSeedLearnSession seeds the state a `config learn` replay reads: it copies
// the HomeVolume the preliminary run recorded into a fresh LearnSession, saves an
// observation naming the stub host as the session's artefact, and records both
// through the production helpers. The replay then runs as if the owning process
// were gone.
//
// The write goes through an isolated config-path resolver rooted at the
// journey's home (see withJourneyStatePaths), never the developer's real XDG
// state, and the recorded home volume is preserved so the replay does not
// discard the session as volume-recreated.
func StepSeedLearnSession() Step {
	return Step{Name: "a recorded learning session whose launcher is gone", Run: func(c *Context) error {
		if c.Stub == nil {
			return errors.New("no stub provider: StepSeedStub must run before StepSeedLearnSession")
		}
		identity, err := journeyIdentity(c)
		if err != nil {
			return err
		}
		key := state.Key{Slug: identity.CheckoutSlug, Agent: c.Agent}
		observation := channel.Observation{
			Destinations: []channel.Destination{{
				Host:     stubHost,
				Protocol: "http",
				Success:  true,
				Count:    1,
			}},
		}

		journeyStatePathsLock.Lock()
		defer journeyStatePathsLock.Unlock()
		restore := withJourneyStatePaths(c.Home)
		defer restore()

		homeState, err := state.ReadState(key)
		if err != nil {
			return fmt.Errorf("read the pre-run state for %s/%s: %w", key.Slug, key.Agent, err)
		}
		if homeState.HomeVolume == "" {
			return fmt.Errorf("the preliminary run recorded no home volume for %s/%s", key.Slug, key.Agent)
		}
		artefactPath, err := channel.Save(key.Slug, learnArtefactStartedUnix, observation)
		if err != nil {
			return fmt.Errorf("save the seed artefact: %w", err)
		}
		record := state.LearnSession{
			StartedAt:    time.Unix(learnArtefactStartedUnix, 0).UTC(),
			HomeVolume:   homeState.HomeVolume,
			ArtefactPath: artefactPath,
			// An empty manifest makes every provisioned config path "changed"
			// for the replay, so the stub provider's config reaches the
			// managed-config write-back (see configLearnScope). The journey
			// cannot synthesize the run's real baseline, whose hashes live only
			// in the volume.
			Baseline: nil,
			// A verified empty managed baseline is the first-write-back case:
			// the write-back admits the provider and key only through D8's
			// individual consent. The zero value is LearnBaselineMissing, which
			// would refuse the write-back as baseline-missing.
			AgentConfigState: state.LearnBaselineEmpty,
		}
		if err := learn.RecordSession(key, record); err != nil {
			return fmt.Errorf("record the seed session: %w", err)
		}
		return nil
	}}
}

// StepAnswerApplyPrompts answers each of the replay's per-finding apply prompts
// with Apply ("a"), then waits for the process to exit 0. `config learn` runs
// the analysis with AcceptAll off (learn.Analyse), so the applier puts one
// Select per finding — network, secret, the D8 consent, and the managed config —
// and a single written line only answers the first. The step taps the apply key
// on the quit cadence until the process leaves, so the finding count is not a
// constant the journey pins, and the post-answer wait reuses StepChooseExit's
// scaled budget.
func StepAnswerApplyPrompts() Step {
	return StepAnswerApplyPromptsWith(applyFindingKey, "the user applies every proposal")
}

// StepDeclineApplyPrompts answers every replay prompt with Skip ("s"), so the
// run installs no managed config and writes no secret. The per-finding gate — a
// declined consent blocks only its dependent config — is the analyser's
// TestApplyPromptsADeclinedProviderConsentUnderSaveAll, not a step here.
func StepDeclineApplyPrompts() Step {
	return StepAnswerApplyPromptsWith(skipFindingKey, "the user declines every proposal")
}

// StepAnswerApplyPromptsWith answers every per-finding prompt with key and waits
// for the replay to exit 0. The step's name completes "the user ...", so the
// journey's catalogue line states the decision the applier saw.
func StepAnswerApplyPromptsWith(key, name string) Step {
	return Step{Name: name, Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		budget := scaled(driver.ExitSaveTimeout)
		return answerApplyPrompts(ses, key, budget)
	}}
}

// answerApplyPrompts writes one answer per prompt until the process exits and
// reports its exit code. It stops on exit rather than on a fixed finding count,
// so an extra buffered answer is harmless and a prompt it has not yet seen is
// still answered. An answer written after the process has exited is not an
// error; one written while it is alive and fails is.
func answerApplyPrompts(ses *driver.Session, key string, budget time.Duration) error {
	answer := []byte(key + "\n")
	answerUntilExit := func() (bool, error) {
		if ses.HasExited() {
			return true, nil
		}
		// gomutants:disable-next-line EXPRESSION_REMOVE,REMOVE_LOGICAL_NOT,BRANCH_IF reason="a write to a live child pty does not fail, and one racing the exit cannot be staged; both cases need a failing write"
		if err := ses.Write(answer); err != nil && !ses.HasExited() {
			// gomutants:disable-next-line RETURN_TRUE,RETURN_ERROR_NIL,ERRORF_WRAP reason="reached only by a failing write to a live child pty, which a test cannot stage"
			return false, fmt.Errorf("write an apply answer: %w", err)
		}
		// The next poll sees the exit.
		return false, nil
	}
	if err := pollUntil(budget, driver.QuitPressInterval, answerUntilExit, func() error {
		// The last answer can end the replay right at the deadline.
		// gomutants:disable-next-line BRANCH_IF reason="an exit landing between the last poll and the deadline is a race a test cannot stage"
		if ses.HasExited() {
			return nil
		}
		return fmt.Errorf("the replay did not exit within %s while answering the apply prompts", budget)
	}); err != nil {
		return err
	}
	code, err := ses.WaitExit(time.Second)
	if err != nil {
		return fmt.Errorf("the replay did not exit after the apply prompts: %w", err)
	}
	if code != 0 {
		return fmt.Errorf("the replay exited %d, want 0", code)
	}
	return nil
}

// StepAcceptDeclareOffer accepts the first-run point-of-refusal offer until the
// seed has nothing left to ask. The offer is per path level: accepting a
// container re-walks it, which can raise its still-unreviewed members as a new
// offer. Every acceptance records the decoded path in learn.safe-key-patterns,
// so the managed copy installs. The step requires at least one offer and stops
// once the harness takes the screen, so a refusal that never asks fails here.
func StepAcceptDeclareOffer() Step {
	return Step{Name: "the user authorizes each path outside the reviewed policy", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		return acceptDeclareOffers(ses, scaled(driver.TuiReadyTimeout))
	}}
}

// acceptDeclareOffers answers every declare offer until the harness takes the
// screen, the launcher exits, or budget elapses.
func acceptDeclareOffers(ses *driver.Session, budget time.Duration) error {
	deadline := time.Now().Add(budget)
	answered := 0
	for {
		var err error
		answered, err = answerOfferedDeclares(ses, answered)
		if err != nil {
			return err
		}
		if driver.TUIStarted(ses.Output()) {
			return nil
		}
		if ses.HasExited() {
			return fmt.Errorf("the launcher exited before the declare offer finished; output: %s",
				ses.OutputTail())
		}
		if !time.Now().Before(deadline) {
			return declareOfferTimeout(answered, budget, ses)
		}
		//testenv:allow polling the launcher output for the next declare offer
		time.Sleep(declarePollInterval)
	}
}

// answerOfferedDeclares answers each declare prompt printed since the last
// answer, so an accepted container's newly raised members are authorized too.
func answerOfferedDeclares(ses *driver.Session, answered int) (int, error) {
	offered := strings.Count(
		driver.MarkerText(string(ses.Output())),
		driver.MarkerText(declareOfferMarker),
	)
	for answered < offered {
		if err := ses.Write([]byte("y\n")); err != nil {
			return answered, fmt.Errorf("answer the declare offer: %w", err)
		}
		answered++
	}
	return answered, nil
}

// declareOfferTimeout names the unanswered offer state.
func declareOfferTimeout(answered int, budget time.Duration, ses *driver.Session) error {
	if answered == 0 {
		return fmt.Errorf("the first-run declare offer was not asked within %s; output: %s",
			budget, ses.OutputTail())
	}
	return fmt.Errorf("the declare offer did not finish within %s; output: %s", budget, ses.OutputTail())
}

// StepAssertOutputContains asserts the active client's output holds marker, so a
// launcher diagnostic a later TUI has already painted over is still checked.
func StepAssertOutputContains(marker string) Step {
	return AsCheck(Step{Name: "the launcher reports " + strconv.Quote(marker), Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if !sessionOutputHas(ses, marker) {
			return fmt.Errorf("the launcher never reported %q; output: %s", marker, ses.OutputTail())
		}
		return nil
	}})
}

// sessionOutputHas reports whether ses has printed marker. It drains the reader
// first: a command's wait can complete before its last output chunk reaches the
// buffer, and WaitForMarker refuses a marker once the process has exited.
func sessionOutputHas(ses *driver.Session, marker string) bool {
	ses.DrainOutput(time.Second)
	return strings.Contains(driver.MarkerText(string(ses.Output())), driver.MarkerText(marker))
}

// StepAssertConsentOffered asserts the write-back offered its D8 consent for the
// new provider, so the applied config is a granted individual consent rather
// than a silently written first baseline.
func StepAssertConsentOffered() Step {
	return AsCheck(Step{Name: "the write-back asks for individual consent", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if !sessionOutputHas(ses, consentOfferMarker) {
			return fmt.Errorf("the write-back did not offer provider consent; output: %s", ses.OutputTail())
		}
		return nil
	}})
}

// StepAssertDeclaredPattern asserts the per-slug user config learned the
// user-approved path as pattern, so the acceptance is recorded rather than only
// applied for this run.
func StepAssertDeclaredPattern(pattern string) Step {
	return AsCheck(Step{Name: "the per-slug config records the declared path", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		path, _, found, err := configdecode.FindFile(dir)
		if err != nil {
			return fmt.Errorf("find the per-slug config: %w", err)
		}
		if !found {
			return fmt.Errorf("the per-slug config in %s was not written", dir)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read the per-slug config %s: %w", path, err)
		}
		if !strings.Contains(string(data), pattern) {
			return fmt.Errorf("the per-slug config in %s does not record %q:\n%s", path, pattern, data)
		}
		return nil
	}})
}

// StepAssertScopeNotWritten asserts a replay that declined every proposal wrote
// nothing: no secret declaration and no managed agent config in the per-slug
// scope.
func StepAssertScopeNotWritten() Step {
	return AsCheck(Step{Name: "the per-slug scope holds nothing", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		secretPath := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}.EnvSecretYAMLFile()
		_, statErr := os.Stat(secretPath)
		if statErr == nil {
			return fmt.Errorf("the declined replay wrote the secret declaration %s", secretPath)
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return fmt.Errorf("stat %s: %w", secretPath, statErr)
		}
		files, err := managedConfigFiles(dir, c.Agent)
		if err != nil {
			return err
		}
		if len(files) > 0 {
			return fmt.Errorf("the declined replay wrote a managed agent config: %v", slices.Sorted(maps.Keys(files)))
		}
		return nil
	}})
}

// StepAssertLearnArtefactGone asserts the isolated learn-artefact directory
// holds no artefact, so a consumed replay deleted the capture it loaded. An
// absent directory passes: a replay that never saved one leaves none, and the
// deletion is a no-op on a missing path.
func StepAssertLearnArtefactGone() Step {
	return AsCheck(Step{Name: "the learn artefact is deleted", Run: func(c *Context) error {
		identity, err := journeyIdentity(c)
		if err != nil {
			return err
		}
		dir := filepath.Join(
			c.Home, isolatedStateDir, launcherConfigDirName, isolatedLearnDirName, identity.CheckoutSlug,
		)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", dir, err)
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				return fmt.Errorf("the replay left the learn artefact %s behind", filepath.Join(dir, entry.Name()))
			}
		}
		return nil
	}})
}

// StepAssertSessionCleared asserts the project's state file records no learning
// session, so an owning-process-free replay cleared its record after analysis.
func StepAssertSessionCleared() Step {
	return AsCheck(Step{Name: "the learn session record is cleared", Run: func(c *Context) error {
		path, err := journeyStateFile(c)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		var document struct {
			Learn *struct{} `yaml:"learn"`
		}
		if err := yaml.Unmarshal(data, &document); err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}
		if document.Learn != nil {
			return fmt.Errorf("the learn session record is still present in %s", path)
		}
		return nil
	}})
}

// StepAssertStubObserved checks that a saved learn artefact under the
// journey's isolated state names the stub's advertised host, so the turn went
// through the learn observation proxy. It reads the artefact while the exit
// prompt holds the launcher open (the after-run deletes it once answered), and
// names every host it saw, so a route the proxy sees under another name is
// diagnosable.
func StepAssertStubObserved() Step {
	return AsCheck(Step{Name: "the learn proxy observed the stub's host", Run: func(c *Context) error {
		host, err := contextStubHost(c)
		if err != nil {
			return err
		}
		return observedHostProblem(journeyLearnDir(c), host)
	}})
}

// StepAssertCredentialAttributed checks that a saved learn artefact names the
// harness's credential as the one whose real value the stub's host received. It
// must run before the exit prompt is answered, which deletes the artefact.
func StepAssertCredentialAttributed() Step {
	return AsCheck(
		Step{Name: "the learn proxy attributed the real credential to the stub's host", Run: func(c *Context) error {
			host, err := contextStubHost(c)
			if err != nil {
				return err
			}
			learn, err := learnFacts(c)
			if err != nil {
				return err
			}
			return attributionProblem(journeyLearnDir(c), host, learn.CredentialEnvVar)
		}},
	)
}

// attributionProblem reports why no learn artefact under learnDir attributes
// envVar's real value to host.
func attributionProblem(learnDir, host, envVar string) error {
	observations, err := learnObservations(learnDir)
	if err != nil {
		return err
	}
	var attributed []channel.Attribution
	for _, observation := range observations {
		for _, entry := range observation.Attribution {
			if entry.Host == host && entry.Credential == envVar && entry.SawReal {
				return nil
			}
			attributed = append(attributed, entry)
		}
	}
	return fmt.Errorf("no attribution of %s's real value to %q (saw %+v)", envVar, host, attributed)
}

// StepSeedStubSecret configures the stub's key as a host secret the stub may
// receive. The harness's own config in the VM holds the same key in plain text,
// as it does before a learned secret replaces it, so the real value crosses the
// observation proxy and matches a secret the session ran with.
func StepSeedStubSecret() Step {
	return Step{Name: "the host configures the harness's key as a secret for the stub", Run: func(c *Context) error {
		host, err := contextStubHost(c)
		if err != nil {
			return err
		}
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		return envsecret.WriteSecretSpec(
			filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName),
			learn.CredentialEnvVar,
			envsecret.SecretSpec{Value: stubProviderAPIKey, Hosts: []string{host}},
		)
	}}
}

// StepRemoveStubSecret removes the host declaration StepSeedStubSecret wrote,
// after the session has started with it. The run keeps the secret it loaded,
// but the after-run decides the learned binding against the host state at apply
// time: an identical declaration is reused and a different one refused, so the
// journey clears it to learn the observed binding as a new secret.
func StepRemoveStubSecret() Step {
	return Step{Name: "the host removes the secret declaration the session started with", Run: func(c *Context) error {
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		return envsecret.RemoveSecretSpec(
			filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName),
			learn.CredentialEnvVar,
		)
	}}
}

// contextStubHost is the host the journey's stub advertises.
func contextStubHost(c *Context) (string, error) {
	if c.Stub == nil {
		return "", errors.New("no stub provider on the context; seed it first")
	}
	addr, err := url.Parse(c.Stub.Addr())
	if err != nil || addr.Hostname() == "" {
		return "", fmt.Errorf("stub address %q is not a URL with a host", c.Stub.Addr())
	}
	return addr.Hostname(), nil
}

// journeyLearnDir holds the learn artefacts of the journey's isolated state.
func journeyLearnDir(c *Context) string {
	return filepath.Join(c.Home, isolatedStateDir, launcherConfigDirName, isolatedLearnDirName)
}

// observedHostProblem reports why no learn artefact under learnDir holds an
// answered request to host. An accepted CONNECT tunnel is none: the proxy records
// it before it dials and without seeing what it carries.
func observedHostProblem(learnDir, host string) error {
	observations, err := learnObservations(learnDir)
	if err != nil {
		return err
	}
	var observed []channel.Destination
	for _, observation := range observations {
		for _, destination := range observation.Destinations {
			if destination.Host == host && destination.Protocol != channel.ConnectProtocol &&
				destination.Success && !destination.Denied {
				return nil
			}
			observed = append(observed, destination)
		}
	}
	return fmt.Errorf("the saved observation names no answered request to %q (saw %+v)", host, observed)
}

// learnObservations loads the learn artefacts under learnDir, of which there
// must be at least one.
func learnObservations(learnDir string) ([]channel.Observation, error) {
	artefacts, err := filepath.Glob(filepath.Join(learnDir, "*", "*.json"))
	if err != nil {
		return nil, fmt.Errorf("glob learn artefacts under %s: %w", learnDir, err)
	}
	if len(artefacts) == 0 {
		return nil, fmt.Errorf("the run saved no learn artefact under %s", learnDir)
	}
	var observations []channel.Observation
	for _, path := range artefacts {
		observation, err := channel.Load(path)
		if err != nil {
			return nil, fmt.Errorf("load observation %s: %w", path, err)
		}
		observations = append(observations, observation)
	}
	return observations, nil
}

// StepSeedExposedLoginKey stores a plain-text key in the harness's login store,
// over the stub seeds: it adds the key field to the seeded file (claude-code's
// ~/.claude.json carries its onboarding state) or starts the file with it.
func StepSeedExposedLoginKey() Step {
	return Step{Name: "the harness's login store holds a plain-text API key", Run: func(c *Context) error {
		store, ok := exposedLoginKeys[c.Agent]
		if !ok {
			return fmt.Errorf("no exposed login key store is recorded for %s", c.Agent)
		}
		seeds := stubSeeds(c)
		document := map[string]any{}
		if seeded, ok := seeds.HomeManifest[store.path]; ok {
			if err := json.Unmarshal([]byte(seeded), &document); err != nil {
				return fmt.Errorf("parse the seeded %s: %w", store.path, err)
			}
		}
		document[store.field] = exposedLoginKeyValue
		seeds = seeds.Merge(driver.Seeds{HomeManifest: map[string]string{store.path: mustJSON(document)}})
		return seeds.Apply(c.Home, "")
	}}
}

// StepAssertExposedLoginKeyMoved checks that the saved proposal moved the key
// into the per-slug scope: an env secret for the provider's host and, where
// the harness reads the key from its store, a keep-login home: entry that
// provisions the store with the secret's placeholder.
func StepAssertExposedLoginKeyMoved() Step {
	return AsCheck(Step{Name: "the per-slug scope holds the key as a secret", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		store := exposedLoginKeys[c.Agent]
		if err := assertSecretScope(dir, scopeExpectation{
			envVar: store.envVar, hosts: []string{store.host}, configKeys: nil, placeholder: false,
		}); err != nil {
			return err
		}
		if !store.provisioned {
			return nil
		}
		return provisionedStoreDeclared(dir, store)
	}})
}

// provisionedStoreDeclared checks dir's config for the store's keep-login home:
// entry and its host copy for the secret's placeholder, without the key.
func provisionedStoreDeclared(dir string, store exposedLoginKey) error {
	config, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		return fmt.Errorf("read the per-slug config: %w", err)
	}
	if !strings.Contains(string(config), store.path) || !strings.Contains(string(config), "keep-login: true") {
		return fmt.Errorf("the per-slug config does not provision %s with keep-login:\n%s", store.path, config)
	}
	// The pattern is a fixed, valid glob, so Glob cannot fail on it.
	copies, _ := filepath.Glob(filepath.Join(dir, "home", "*"))
	if len(copies) != 1 {
		return fmt.Errorf("want one provisioned store under %s/home, got %v", dir, copies)
	}
	return holdsPlaceholderNotKey(copies[0], store)
}

// holdsPlaceholderNotKey checks that the file at path holds the secret's
// placeholder and not the plain-text key.
func holdsPlaceholderNotKey(path string, store exposedLoginKey) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return placeholderNotKey(string(content), store)
}

// placeholderNotKey checks text for the secret's placeholder and against the key.
func placeholderNotKey(text string, store exposedLoginKey) error {
	if strings.Contains(text, exposedLoginKeyValue) {
		return fmt.Errorf("the store still holds the plain-text key: %s", text)
	}
	if !strings.Contains(text, "${"+store.envVar+"}") {
		return fmt.Errorf("the store does not hold the ${%s} placeholder: %s", store.envVar, text)
	}
	return nil
}

// StepAssertProvisionedLoginStore checks, in the VM, that the launcher now
// provisions the store with the placeholder in place of the plain-text key: a
// shell client provisions the home on connecting. A harness that reads the key
// from its environment has no store to check.
func StepAssertProvisionedLoginStore() Step {
	return AsCheck(Step{Name: "the VM's login store holds the placeholder, not the key", Run: func(c *Context) error {
		store := exposedLoginKeys[c.Agent]
		if !store.provisioned {
			return nil
		}
		code, ses, err := runInShell(c, "cat ~/"+store.path)
		if err != nil || code != 0 {
			return fmt.Errorf("read ~/%s in the VM (exit %d): %w", store.path, code, err)
		}
		return placeholderNotKey(driver.StripANSI(ses.Output()), store)
	}})
}
