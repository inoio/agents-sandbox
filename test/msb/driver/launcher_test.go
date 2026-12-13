package driver

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/term"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

// TestQuitIntervalKeepsPairsRapidAndWaitsBetweenThem pins the quit tap cadence:
// the two presses of a pair stay one QuitPressInterval apart (so a repeated-key
// exit chains), and every even press ends a pair and is followed by the longer
// quitRetryInterval, which gives a slow teardown room to finish before the next
// press.
func TestQuitIntervalKeepsPairsRapidAndWaitsBetweenThem(t *testing.T) {
	for _, test := range []struct {
		presses int
		want    time.Duration
	}{
		{presses: 1, want: QuitPressInterval},
		{presses: 2, want: quitRetryInterval},
		{presses: 3, want: QuitPressInterval},
		{presses: 4, want: quitRetryInterval},
	} {
		if got := quitIntervalAfterPress(test.presses); got != test.want {
			t.Errorf("quitIntervalAfterPress(%d) = %s, want %s", test.presses, got, test.want)
		}
	}
	// The pair must stay inside qwen-code's measured chaining window (~1.2s).
	if QuitPressInterval >= quitRetryInterval {
		t.Errorf("QuitPressInterval %s is not shorter than quitRetryInterval %s", QuitPressInterval, quitRetryInterval)
	}
}

// TestExitSaveTimeoutExceedsQuitTimeout pins the invariant the learn-exit wait
// depends on: answering the exit prompt runs the analysis/save path before the
// process exits, so the post-answer budget must be strictly larger than the
// quit budget or a successful run would be reported as a timeout.
func TestExitSaveTimeoutExceedsQuitTimeout(t *testing.T) {
	if ExitSaveTimeout <= QuitTimeout {
		t.Errorf("ExitSaveTimeout %s must exceed QuitTimeout %s", ExitSaveTimeout, QuitTimeout)
	}
}

// TestQuitNamesTheKeyWhenTheWriteStalls pins that a write failure in the quit
// loop reports the key it was pressing, so a stalled pty fails with the step
// named rather than the bare write timeout.
func TestQuitNamesTheKeyWhenTheWriteStalls(t *testing.T) {
	shortenPTYWriteTimeout(t)

	ses := MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "sleep 30")
	defer ses.Close()

	// The quit loop pads while the pty is raw; cooked would drop input instead.
	if _, err := term.MakeRaw(ses.fd); err != nil {
		t.Fatalf("MakeRaw: %v", err)
	}
	fillStalledPTY(t, ses)

	_, err := Quit(ses, Spec{QuitKey: []byte("q")})
	if err == nil {
		t.Fatal("Quit = nil error, want a stalled-write error")
	}
	if !strings.Contains(err.Error(), "0x71") {
		t.Errorf("Quit error %q does not name the quit key", err)
	}
}

func TestImageBuildArgsAddsDockerOnlyWhenAsked(t *testing.T) {
	if got, want := ImageBuildArgs("codex", false), []string{"build", "--agent", "codex"}; !slices.Equal(got, want) {
		t.Errorf("ImageBuildArgs(codex, false) = %v, want %v", got, want)
	}
	if got, want := ImageBuildArgs(
		"opencode",
		true,
	), []string{
		"build",
		"--agent",
		"opencode",
		"--docker",
	}; !slices.Equal(
		got,
		want,
	) {
		t.Errorf("ImageBuildArgs(opencode, true) = %v, want %v", got, want)
	}
}

//testenv:allow the builder is exercised with a temporary fake launcher
func TestBuildProjectImagePassesItsDockerSetting(t *testing.T) {
	for _, test := range []struct {
		name   string
		docker bool
	}{{name: "without docker"}, {name: "with docker", docker: true}} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			t.Setenv(smokeImageCacheFromEnv, "type=gha,scope=runner")
			t.Setenv(smokeImageCacheToEnv, "type=gha,scope=runner")
			binary := filepath.Join(root, "agents-sandbox")
			if err := os.WriteFile(
				binary,
				[]byte(
					"#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PWD/args\"\nprintf '%s\\n%s\\n' \"$AGENTS_SANDBOX_IMAGE_CACHE_FROM\" \"$AGENTS_SANDBOX_IMAGE_CACHE_TO\" > \"$PWD/cache\"\n",
				),
				0o700,
			); err != nil {
				t.Fatalf("write fake launcher: %v", err)
			}
			project := ProjectDir(root, "project")

			tag, err := BuildProjectImage(root, binary, project, "opencode2", test.docker)
			if err != nil {
				t.Fatalf("BuildProjectImage: %v", err)
			}
			if want, err := RunnerImageTag(root, "project", "opencode2"); err != nil || tag != want {
				t.Errorf("BuildProjectImage tag = %q, want %q (resolve error %v)", tag, want, err)
			}
			arguments, err := os.ReadFile(filepath.Join(project, "args"))
			if err != nil {
				t.Fatalf("read launcher arguments: %v", err)
			}
			want := "build\n--agent\nopencode2\n"
			if test.docker {
				want += "--docker\n"
			}
			if string(arguments) != want {
				t.Errorf("launcher arguments = %q, want %q", arguments, want)
			}
			variant := "opencode2"
			if test.docker {
				variant += "-docker"
			}
			cache, err := os.ReadFile(filepath.Join(project, "cache"))
			if err != nil {
				t.Fatalf("read image cache variables: %v", err)
			}
			wantCache := "type=gha,scope=runner-" + variant + "\n" + "type=gha,scope=runner-" + variant + "\n"
			if string(cache) != wantCache {
				t.Errorf("image cache variables = %q, want %q", cache, wantCache)
			}
		})
	}
}

func TestBuildProjectImageDoesNotFollowASymlinkedProject(t *testing.T) {
	root := t.TempDir()
	projects := filepath.Join(root, projectsDirName)
	if err := os.Mkdir(projects, 0o750); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	project := ProjectDir(root, "linked-project")
	if err := os.Symlink(outside, project); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(root, "agents-sandbox")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ntouch \"$PWD/build-ran\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := BuildProjectImage(root, binary, project, "opencode2", true); err == nil {
		t.Fatal("BuildProjectImage accepted a symlinked project")
	}
	if _, err := os.Stat(filepath.Join(outside, "build-ran")); !os.IsNotExist(err) {
		t.Fatalf("fake build ran before rejecting the project symlink (stat error %v)", err)
	}
}

func TestBuildProjectImageRejectsAProjectOutsideItsSuiteRoot(t *testing.T) {
	root, project := t.TempDir(), t.TempDir()
	binary := filepath.Join(root, "agents-sandbox")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\ntouch \"$PWD/build-ran\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := BuildProjectImage(root, binary, project, "opencode2", true); err == nil {
		t.Fatal("BuildProjectImage accepted a project outside its suite root")
	}
	attemptedProject := ProjectDir(root, filepath.Base(project))
	if _, err := os.Stat(filepath.Join(attemptedProject, "build-ran")); !os.IsNotExist(err) {
		t.Errorf("the build ran for an outside project (stat error %v)", err)
	}
}

func TestBuildProjectImagePreservesMissingSuiteRootCause(t *testing.T) {
	root := filepath.Join(t.TempDir(), "missing")
	_, err := BuildProjectImage(root, "", ProjectDir(root, "project"), "opencode2", true)
	if !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "prepare project dir") {
		t.Errorf("BuildProjectImage error = %v, want the missing-root cause and context", err)
	}
}

func TestBuildProjectImageReportsAnObstructedProjectConfigDir(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "project")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(project, configpaths.ProjectConfigDir),
		[]byte("not a directory\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}

	_, err := BuildProjectImage(root, filepath.Join(root, "unused-launcher"), project, "opencode2", false)
	if err == nil || !strings.Contains(err.Error(), "prepare test project") {
		t.Fatalf("BuildProjectImage = %v, want the fixture error", err)
	}
	requireWrappedCause(t, err)
}

// TestBuildProjectImageRemovesTheFixtureWhenApprovalFails pins that a per-project
// build leaves no fixture behind when the approval cannot be recorded.
func TestBuildProjectImageRemovesTheFixtureWhenApprovalFails(t *testing.T) {
	root := t.TempDir()
	obstructRootState(t, root)
	project := ProjectDir(root, "project")

	_, err := BuildProjectImage(root, filepath.Join(root, "unused-launcher"), project, "opencode2", false)
	if err == nil || !strings.Contains(err.Error(), "approve test project") {
		t.Fatalf("BuildProjectImage = %v, want the approval error", err)
	}
	requireWrappedCause(t, err)
	if _, statErr := os.Stat(filepath.Join(project, configpaths.ProjectConfigDir)); !os.IsNotExist(statErr) {
		t.Errorf("fixture survived the failed approval (stat error %v)", statErr)
	}
}

// TestBuildHarnessImagesRemovesEveryFixtureWhenALaterProjectFails pins the
// deferred cleanup: a pair that fails after earlier fixtures were written must
// still leave no project Dockerfile behind.
func TestBuildHarnessImagesRemovesEveryFixtureWhenALaterProjectFails(t *testing.T) {
	root := t.TempDir()

	err := BuildHarnessImages(t, root, []ProjectAgent{
		{Project: "first", Agent: "opencode2"},
		{Project: "second", Agent: "opencode2"},
		{Project: "..", Agent: "opencode2"},
	})
	if err == nil || !strings.Contains(err.Error(), "create project dir for ..") {
		t.Fatalf("BuildHarnessImages = %v, want the invalid project name's error", err)
	}
	for _, name := range []string{"first", "second"} {
		configDir := filepath.Join(ProjectDir(root, name), configpaths.ProjectConfigDir)
		if _, statErr := os.Stat(configDir); !os.IsNotExist(statErr) {
			t.Errorf("the %s fixture survived the failed prebuild (stat error %v)", name, statErr)
		}
	}
}

// TestBuildHarnessImagesReportsAnObstructedProjectConfigDir pins that a project
// whose config dir cannot be created fails the prebuild instead of building from
// an unmarked image.
func TestBuildHarnessImagesReportsAnObstructedProjectConfigDir(t *testing.T) {
	root := t.TempDir()
	project := ProjectDir(root, "project")
	if err := os.MkdirAll(project, 0o750); err != nil {
		t.Fatal(err)
	}
	obstruction := filepath.Join(project, configpaths.ProjectConfigDir)
	if err := os.WriteFile(obstruction, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := BuildHarnessImages(t, root, []ProjectAgent{{Project: "project", Agent: "opencode2"}})
	if err == nil || !strings.Contains(err.Error(), "prepare test project project") {
		t.Fatalf("BuildHarnessImages = %v, want the fixture error", err)
	}
	requireWrappedCause(t, err)
	if data, readErr := os.ReadFile(obstruction); readErr != nil || string(data) != "not a directory\n" {
		t.Errorf("obstruction = %q/%v, want it preserved", data, readErr)
	}
}

// TestBuildHarnessImagesRemovesTheFixtureWhenApprovalFails pins that the written
// fixture is cleaned up on the approval return path too.
func TestBuildHarnessImagesRemovesTheFixtureWhenApprovalFails(t *testing.T) {
	root := t.TempDir()
	obstructRootState(t, root)

	err := BuildHarnessImages(t, root, []ProjectAgent{{Project: "project", Agent: "opencode2"}})
	if err == nil || !strings.Contains(err.Error(), "approve test project project") {
		t.Fatalf("BuildHarnessImages = %v, want the approval error", err)
	}
	requireWrappedCause(t, err)
	if _, statErr := os.Stat(projectFixturePath(ProjectDir(root, "project"))); !os.IsNotExist(statErr) {
		t.Errorf("fixture survived the failed approval (stat error %v)", statErr)
	}
}

// obstructRootState makes the suite's root-state writes fail by putting a regular
// file where the launcher's state directory belongs.
func obstructRootState(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, stateDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(root, stateDirName, launcherStateDirName),
		[]byte("not a directory\n"),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
}

// promptUnlessTapped prints the launcher's prompt unless a key arrives within a
// second, which a tap after the harness left would be.
const promptUnlessTapped = `stty raw -echo min 0 time 10; ` +
	`[ -z "$(dd bs=1 count=1 2>/dev/null)" ] && printf 'SAVE_%s' PROMPT && sleep 30`

// TestQuitUntilMarkerStopsTappingOnceTheHarnessLeft pins that no quit key is
// written after the harness left, however it shows that: there the key would end
// the launcher before its prompt.
func TestQuitUntilMarkerStopsTappingOnceTheHarnessLeft(t *testing.T) {
	t.Parallel()
	// These prove a dwell, but the two dwells are independent: overlap them so
	// the second prompt's second does not serialize behind the first.
	for name, script := range map[string]string{
		"terminal restored": `printf READY; old=$(stty -g); stty raw -echo; dd bs=1 count=1 >/dev/null 2>&1; ` +
			`stty "$old"; sleep 0.3; ` + promptUnlessTapped,
		"alternate screen left": `printf READY; stty raw -echo; dd bs=1 count=1 >/dev/null 2>&1; ` +
			`printf '\033[?1049l'; ` + promptUnlessTapped,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ses := startRawSession(t, script)
			if err := QuitUntilMarker(ses, []byte{CtrlC}, "SAVE_PROMPT", 10*time.Second); err != nil {
				t.Fatalf("QuitUntilMarker: %v", err)
			}
		})
	}
}

// TestQuitUntilMarkerTapsAgain pins that a harness which needs its key twice gets
// the second press, one pair interval later, even if the alternate screen was
// left before the quit.
func TestQuitUntilMarkerTapsAgain(t *testing.T) {
	ses := startRawSession(t,
		`printf '\033[?1049lREADY'; stty raw -echo; dd bs=1 count=2 >/dev/null 2>&1; printf 'SAVE_%s' PROMPT; sleep 30`)
	start := time.Now()
	if err := QuitUntilMarker(ses, []byte{CtrlC}, "SAVE_PROMPT", 10*time.Second); err != nil {
		t.Fatalf("QuitUntilMarker: %v", err)
	}
	if took := time.Since(start); took < QuitPressInterval || took >= quitRetryInterval {
		t.Errorf("the second press came after %s, want the pair's interval %s", took, QuitPressInterval)
	}
}

// TestQuitUntilMarkerNamesTheKeyWhenTheWriteStalls pins that a stalled terminal
// is reported instead of waited out.
func TestQuitUntilMarkerNamesTheKeyWhenTheWriteStalls(t *testing.T) {
	shortenPTYWriteTimeout(t)

	ses := MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", "sleep 30")
	defer ses.Close()
	if _, err := term.MakeRaw(ses.fd); err != nil {
		t.Fatalf("MakeRaw: %v", err)
	}
	fillStalledPTY(t, ses)

	err := QuitUntilMarker(ses, []byte("q"), "SAVE_PROMPT", 10*time.Second)
	if errors.Unwrap(err) == nil || !strings.Contains(err.Error(), "press 0x71: ") {
		t.Errorf("QuitUntilMarker = %v, want the stalled write's error, naming the quit key", err)
	}
}

// TestQuitUntilMarkerReportsWhyItStopped pins the failures of a harness that
// ignores its key and of a launcher that exits without its prompt.
func TestQuitUntilMarkerReportsWhyItStopped(t *testing.T) {
	for name, tc := range map[string]struct {
		script, want string
		budget       time.Duration
	}{
		"ignored key": {
			`printf READY; stty raw -echo; sleep 30`,
			`"SAVE_PROMPT" never appeared within 300ms \(presses of 0x03: [1-9]\d*, harness left: false\)`,
			300 * time.Millisecond,
		},
		"early exit": {
			`printf READY; stty raw -echo; dd bs=1 count=1 >/dev/null 2>&1`,
			`session exited before "SAVE_PROMPT" appeared \(presses of 0x03: [1-9]`,
			10 * time.Second,
		},
	} {
		t.Run(name, func(t *testing.T) {
			ses := startRawSession(t, tc.script)
			err := QuitUntilMarker(ses, []byte{CtrlC}, "SAVE_PROMPT", tc.budget)
			if err == nil || !regexp.MustCompile(tc.want).MatchString(err.Error()) {
				t.Errorf("QuitUntilMarker = %v, want %q", err, tc.want)
			}
		})
	}
}

// TestFinishHarnessImageBuildsPrimesTheCacheAfterSuccessfulBuilds pins that the
// prebuild pays the one-time image-cache refresh once every image loaded, so the
// first harness start does not run the multi-GB refresh inside its readiness
// budget.
func TestFinishHarnessImageBuildsPrimesTheCacheAfterSuccessfulBuilds(t *testing.T) {
	var primed []string
	restore := swapPrimeSuiteImageCache(func(_ TB, root string) error {
		primed = append(primed, root)
		return nil
	})
	defer restore()

	if err := finishHarnessImageBuilds(t, "suite-root", make([]error, 3)); err != nil {
		t.Fatalf("finishHarnessImageBuilds: %v", err)
	}
	if !slices.Equal(primed, []string{"suite-root"}) {
		t.Errorf("primed %v, want [suite-root]", primed)
	}
}

// TestFinishHarnessImageBuildsSkipsThePrimeWhenABuildFails pins that a failed
// image build short-circuits the prebuild before it primes: the cache would be
// primed against an incomplete image set, and the build failure is the report.
func TestFinishHarnessImageBuildsSkipsThePrimeWhenABuildFails(t *testing.T) {
	var primed []string
	restore := swapPrimeSuiteImageCache(func(_ TB, root string) error {
		primed = append(primed, root)
		return nil
	})
	defer restore()

	buildErr := errors.New("build failed")
	err := finishHarnessImageBuilds(t, "suite-root", []error{nil, buildErr})
	if !errors.Is(err, buildErr) {
		t.Fatalf("finishHarnessImageBuilds = %v, want %v", err, buildErr)
	}
	if len(primed) != 0 {
		t.Errorf("primed %v, want nothing when a build failed", primed)
	}
}

// TestSuiteRuntimeHomeMatchesTheIsolatedDataDir pins that the primed home is the
// one every harness's launcher resolves (configpaths.MSBHome under the isolated
// XDG data dir); a drift would prime a different cache than the one the
// harnesses read, leaving the first-start refresh in place.
func TestSuiteRuntimeHomeMatchesTheIsolatedDataDir(t *testing.T) {
	root := "/srv/smoke"
	dataHome := envValue(IsolatedEnv(root, root, nil), "XDG_DATA_HOME")
	want := filepath.Join(dataHome, "agents-sandbox", "msb")
	if got := suiteRuntimeHome(root); got != want {
		t.Errorf("suiteRuntimeHome(%q) = %q, want %q", root, got, want)
	}
}

// swapPrimeSuiteImageCache replaces the prebuild's prime seam and returns the
// restore.
func swapPrimeSuiteImageCache(fn func(TB, string) error) func() {
	previous := primeSuiteImageCache
	primeSuiteImageCache = fn
	return func() { primeSuiteImageCache = previous }
}

// startRawSession starts script and waits until it printed READY and made its
// terminal raw.
func startRawSession(t *testing.T, script string) *Session {
	t.Helper()
	ses := MustStartUnderPTY(t, "", nil, "/bin/sh", "-c", script)
	t.Cleanup(func() { ses.Close() })
	if err := ses.WaitForMarker("READY", 5*time.Second); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !ses.inRawMode() {
		if !time.Now().Before(deadline) {
			t.Fatal("the pty never became raw")
		}
		time.Sleep(ptyPollInterval) //testenv:allow polls a live pty
	}
	return ses
}

// TestPrebuildImageTimeoutIsThirtyMinutes pins the literal budget: the
// behavioral test below overrides the variable with a millisecond deadline, so
// nothing else observes the default, and an off-by-one-minute change is not
// observable through a fake binary that has to be waited out either. Thirty
// minutes is ~1.5× the worst cold image measured in-sandbox.
func TestPrebuildImageTimeoutIsThirtyMinutes(t *testing.T) {
	if prebuildImageTimeout != 30*time.Minute {
		t.Errorf("prebuildImageTimeout = %v, want 30m", prebuildImageTimeout)
	}
}

// TestBuildHarnessImagesPerImageDeadline pins that the prebuild's deadline is
// per image: one slow image must time out alone, while its siblings still build
// and the error names only the slow image. A shared context would fail them all.
func TestBuildHarnessImagesPerImageDeadline(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "invocation log")
	script := filepath.Join(t.TempDir(), "fake-build")
	source := "#!/bin/sh\n" +
		"printf '%s\\n' \"$3\" >> " + shellQuote(logPath) + "\n" +
		"if [ \"$3\" = slow ]; then sleep 1; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(source), 0o755); err != nil {
		t.Fatalf("write fake build: %v", err)
	}

	previousBinary := smokeBinary
	smokeBinary = script
	t.Cleanup(func() { smokeBinary = previousBinary })

	t.Cleanup(swapPrimeSuiteImageCache(func(TB, string) error { return nil }))

	previousTimeout := prebuildImageTimeout
	prebuildImageTimeout = 100 * time.Millisecond
	t.Cleanup(func() { prebuildImageTimeout = previousTimeout })

	err := BuildHarnessImages(t, t.TempDir(), []ProjectAgent{
		{Project: "fast", Agent: "fast"},
		{Project: "slow", Agent: "slow"},
	})
	if err == nil {
		t.Fatal("BuildHarnessImages = nil, want the slow image's deadline error")
	}
	if !strings.Contains(err.Error(), "slow") {
		t.Errorf("error does not name the slow image: %v", err)
	}
	if strings.Contains(err.Error(), "fast") {
		t.Errorf("error also names the fast image, so the deadline was shared: %v", err)
	}

	invocations, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("read invocations: %v", readErr)
	}
	for _, agent := range []string{"fast", "slow"} {
		if !strings.Contains(string(invocations), agent) {
			t.Errorf("agent %q was never invoked; log:\n%s", agent, invocations)
		}
	}
}

// TestBuildHarnessImagesKeepsQueuedBuildsWithinTheirOwnDeadline pins that a
// build waiting for a concurrency slot is bounded by its own deadline, not by
// the run's makespan. Eight builds at two at a time outlast one 350ms budget
// together, so a deadline shared across the prebuild would expire on the last
// wave; each image's own 350ms covers its 100ms build with room to spare.
func TestBuildHarnessImagesKeepsQueuedBuildsWithinTheirOwnDeadline(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "invocation log")
	script := filepath.Join(t.TempDir(), "fake-build")
	source := "#!/bin/sh\n" +
		"printf '%s\\n' \"$3\" >> " + shellQuote(logPath) + "\n" +
		"sleep 0.1\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(source), 0o755); err != nil {
		t.Fatalf("write fake build: %v", err)
	}

	previousBinary := smokeBinary
	smokeBinary = script
	t.Cleanup(func() { smokeBinary = previousBinary })

	t.Cleanup(swapPrimeSuiteImageCache(func(TB, string) error { return nil }))

	previousTimeout := prebuildImageTimeout
	prebuildImageTimeout = 350 * time.Millisecond
	t.Cleanup(func() { prebuildImageTimeout = previousTimeout })

	pairs := make([]ProjectAgent, 8)
	for index := range pairs {
		pairs[index] = ProjectAgent{Project: "project-" + string(rune('a'+index)), Agent: "agent"}
	}
	if err := BuildHarnessImages(t, t.TempDir(), pairs); err != nil {
		t.Fatalf("BuildHarnessImages = %v, want every queued build to keep its own deadline", err)
	}

	invocations, readErr := os.ReadFile(logPath)
	if readErr != nil {
		t.Fatalf("read invocations: %v", readErr)
	}
	if got := strings.Count(string(invocations), "agent\n"); got != len(pairs) {
		t.Errorf("%d builds ran, want %d; log:\n%s", got, len(pairs), invocations)
	}
}

// shellQuote returns s as a single-quoted shell word, so a temporary path with
// spaces or quotes still reads as one argument in a fake build script.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
