package driver

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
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
	if _, err := term.MakeRaw(int(ses.master.Fd())); err != nil {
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

func TestBuildProjectImageReportsBuildFailure(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "agents-sandbox")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 'build failed' >&2\nexit 23\n"), 0o700); err != nil {
		t.Fatalf("write fake launcher: %v", err)
	}
	project := ProjectDir(root, "project")

	_, err := BuildProjectImage(root, binary, project, "opencode2", false)
	if err == nil || !strings.Contains(err.Error(), "build opencode2 image") ||
		!strings.Contains(err.Error(), "build failed") {
		t.Fatalf("BuildProjectImage error = %v, want the build failure with output", err)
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
	if _, err := term.MakeRaw(int(ses.master.Fd())); err != nil {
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

// TestQuitUntilMarkerTimeoutQuotesTheRawOutputTail pins the timeout diagnostic:
// the error carries the last stretch of the raw output, ANSI stripped, past the
// short tail every other error quotes, so a TUI that ignored the quit keys is
// visible as it was printed.
func TestQuitUntilMarkerTimeoutQuotesTheRawOutputTail(t *testing.T) {
	t.Parallel()
	// The filler puts the screen's last line beyond the short tail's reach: a
	// timeout quoting the short tail would have cut the filler's start away.
	filler := strings.Repeat("x", 1200)
	ses := startRawSession(t,
		`printf READY; stty raw -echo; `+
			`printf '\033[?1049h`+filler+`\033[2Jtail-of-the-screen'; sleep 30`)
	if err := ses.WaitForMarker("tail-of-the-screen", 5*time.Second); err != nil {
		t.Fatal(err)
	}

	err := QuitUntilMarker(ses, []byte{CtrlD}, "SAVE_PROMPT", 300*time.Millisecond)
	if err == nil {
		t.Fatal("QuitUntilMarker = nil error, want a timeout")
	}
	message := err.Error()
	for _, want := range []string{
		"output tail:",
		filler,
		"tail-of-the-screen",
	} {
		if !strings.Contains(message, want) {
			t.Errorf("QuitUntilMarker error = %q, want %q", message, want)
		}
	}
	if strings.Contains(message, "\x1b") {
		t.Errorf("QuitUntilMarker error = %q, want no escape sequences in the quoted tail", message)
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
	if diff := cmp.Diff([]string{"suite-root"}, primed); diff != "" {
		t.Errorf("primed (-want +got):\n%s", diff)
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
		"if [ \"$3\" = slow ]; then exec sleep 30; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(source), 0o755); err != nil {
		t.Fatalf("write fake build: %v", err)
	}

	previousBinary := smokeBinary
	smokeBinary = script
	t.Cleanup(func() { smokeBinary = previousBinary })

	t.Cleanup(swapPrimeSuiteImageCache(func(TB, string) error { return nil }))

	previousTimeout := prebuildImageTimeout
	prebuildImageTimeout = 500 * time.Millisecond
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
// the run's makespan. Eight builds at two at a time make four 200ms waves, an
// ~800ms makespan that outlasts one 600ms budget, so a deadline shared across
// the prebuild would expire on the last wave; each image's own 600ms covers its
// 200ms build with room to spare.
func TestBuildHarnessImagesKeepsQueuedBuildsWithinTheirOwnDeadline(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "invocation log")
	script := filepath.Join(t.TempDir(), "fake-build")
	source := "#!/bin/sh\n" +
		"printf '%s\\n' \"$3\" >> " + shellQuote(logPath) + "\n" +
		"sleep 0.2\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(source), 0o755); err != nil {
		t.Fatalf("write fake build: %v", err)
	}

	previousBinary := smokeBinary
	smokeBinary = script
	t.Cleanup(func() { smokeBinary = previousBinary })

	t.Cleanup(swapPrimeSuiteImageCache(func(TB, string) error { return nil }))

	previousTimeout := prebuildImageTimeout
	prebuildImageTimeout = 600 * time.Millisecond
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

// TestBuildHarnessImagesLogsThePrebuildTimingOnlyOnSuccess pins that the
// prebuild timing line names only a built image: the journeys report parses
// `prebuilt ... in ...` as the image's build duration, so a failed build must
// not log it — a failure logged as a timing would render as build time the
// image never spent.
func TestBuildHarnessImagesLogsThePrebuildTimingOnlyOnSuccess(t *testing.T) {
	script := filepath.Join(t.TempDir(), "fake-build")
	source := "#!/bin/sh\n" +
		"if [ \"$3\" = broken ]; then printf 'boom\\n' >&2; exit 1; fi\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(source), 0o755); err != nil {
		t.Fatalf("write fake build: %v", err)
	}

	previousBinary := smokeBinary
	smokeBinary = script
	t.Cleanup(func() { smokeBinary = previousBinary })

	t.Cleanup(swapPrimeSuiteImageCache(func(TB, string) error { return nil }))

	recorder := &syncRecordingTB{TB: t}
	err := BuildHarnessImages(recorder, t.TempDir(), []ProjectAgent{
		{Project: "good", Agent: "good"},
		{Project: "broken", Agent: "broken"},
	})
	if err == nil {
		t.Fatal("BuildHarnessImages = nil, want the broken image's build error")
	}
	var prebuilt []string
	for _, logged := range recorder.logs {
		if strings.HasPrefix(logged, "prebuilt ") {
			prebuilt = append(prebuilt, logged)
		}
	}
	if len(prebuilt) != 1 {
		t.Fatalf("prebuild timing lines = %q, want exactly one, for the successful image", prebuilt)
	}
	if !strings.HasPrefix(prebuilt[0], "prebuilt good image for project good in ") {
		t.Errorf("prebuild timing line = %q, want the successful image's", prebuilt[0])
	}
}

// syncRecordingTB captures Logf calls from BuildHarnessImages' build goroutines;
// the prebuild logs from those goroutines, so recording must be mutex-guarded.
type syncRecordingTB struct {
	testing.TB

	mutex sync.Mutex
	logs  []string
}

func (r *syncRecordingTB) Logf(format string, args ...any) {
	r.mutex.Lock()
	defer r.mutex.Unlock()
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// TestSweepSandboxesReportsAFailedStartListing pins the sweep's first gate: a
// listing that cannot run leaves the sweep unable to prove the root idle, so it
// stops before removing anything and reports why.
func TestSweepSandboxesReportsAFailedStartListing(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	failedOnce := filepath.Join(t.TempDir(), "failed-once")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"sandbox list -q --include-tasks")
  if [ -e '`+failedOnce+`' ]; then exit 0; fi
  : > '`+failedOnce+`'
  printf 'sandbox-list-broke\n' >&2
  exit 3
  ;;
esac
exit 0
`)

	recorder := &recordingTB{TB: t}
	if clean := SweepSandboxes(recorder, root, binary, "start"); clean {
		t.Error("SweepSandboxes = true, want false when the start listing fails")
	}
	logs := strings.Join(recorder.logs, "\n")
	if !strings.Contains(logs, "list sandboxes") || !strings.Contains(logs, "sandbox-list-broke") {
		t.Errorf("logs = %q, want one report of the failed start listing", recorder.logs)
	}
}

// TestSweepSandboxesStopsAfterAFailedRemoval pins the sweep's short-circuit: a
// sandbox whose removal failed is reported, and the sweep does not spend a
// verification listing on a root it already knows is not idle.
func TestSweepSandboxesStopsAfterAFailedRemoval(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"sandbox list -q --include-tasks")
  printf 'project-1\n'
  ;;
"sandbox remove --force --yes project-1")
  printf 'remove-broke\n' >&2
  exit 4
  ;;
esac
exit 0
`)

	recorder := &recordingTB{TB: t}
	if clean := SweepSandboxes(recorder, root, binary, "start"); clean {
		t.Error("SweepSandboxes = true, want false when a removal fails")
	}
	logs := strings.Join(recorder.logs, "\n")
	if !strings.Contains(logs, "remove sandbox project-1") || !strings.Contains(logs, "remove-broke") {
		t.Errorf("logs = %q, want the failed removal with the child's output", recorder.logs)
	}
	if strings.Contains(logs, "sandboxes remain") {
		t.Errorf("logs = %q, want no verification listing after a failed removal", recorder.logs)
	}
	// The start round lists once; running the verification round too would
	// double the count.
	if listings := callArgs(readCalls(t, log), "sandbox list"); len(listings) != 1 {
		t.Errorf("listing calls = %v, want only the start round's listing", listings)
	}
}

// TestSweepSandboxesReportsAFailedVerificationListing pins the second gate: the
// post-sweep listing is what proves the root idle, so when it cannot run the
// sweep reports the root as unconfirmed rather than trusting its own removals.
func TestSweepSandboxesReportsAFailedVerificationListing(t *testing.T) {
	root := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	listedOnce := filepath.Join(t.TempDir(), "listed-once")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"sandbox list -q --include-tasks")
  if [ -e '`+listedOnce+`' ]; then
    printf 'verify-list-broke\n' >&2
    exit 5
  fi
  : > '`+listedOnce+`'
  ;;
esac
exit 0
`)

	recorder := &recordingTB{TB: t}
	if clean := SweepSandboxes(recorder, root, binary, "start"); clean {
		t.Error("SweepSandboxes = true, want false when the verification listing fails")
	}
	logs := strings.Join(recorder.logs, "\n")
	if !strings.Contains(logs, "list sandboxes") || !strings.Contains(logs, "verify-list-broke") {
		t.Errorf("logs = %q, want one report of the failed verification listing", recorder.logs)
	}
}

// TestSweepSandboxesDestroysProjectAndTaskSandboxes pins the listing's reach: the
// single `--include-tasks` listing returns the project VM and the task names a
// sweep must not miss — a type-labelled worker, a legacy-marker-only one, and a
// pre-label one with no labels at all — and the sweep removes all of them before
// reporting the root idle. The listing does not classify by label, so naming them
// is all the fixture has to do.
func TestSweepSandboxesDestroysProjectAndTaskSandboxes(t *testing.T) {
	const (
		project    = "proj-1mjusbm3wikhb0-opencode"
		typedTask  = "prefill-1mjusbm3wikhb0-opencode-1729000000000000000"
		legacyTask = "legacy-1mjusbm3wikhb0-pi-1729000000000000000"
		plainTask  = "unlabelled-1mjusbm3wikhb0-codex-1729000000000000000"
	)
	root := t.TempDir()
	log := filepath.Join(t.TempDir(), "calls")
	removedMarker := filepath.Join(t.TempDir(), "removed")
	binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"sandbox list -q --include-tasks")
  [ -e '`+removedMarker+`' ] || printf '`+project+`\n`+typedTask+`\n`+legacyTask+`\n`+plainTask+`\n'
  ;;
"sandbox remove --force --yes "*)
  : > '`+removedMarker+`'
  ;;
esac
exit 0
`)

	if clean := SweepSandboxes(t, root, binary, "test"); !clean {
		t.Error("SweepSandboxes = false, want a clean sweep of every sandbox kind")
	}
	want := []string{
		"--force --yes " + project,
		"--force --yes " + typedTask,
		"--force --yes " + legacyTask,
		"--force --yes " + plainTask,
	}
	if removed := callArgs(readCalls(t, log), "sandbox remove"); !slices.Equal(removed, want) {
		t.Errorf("removed = %v, want %v", removed, want)
	}
}

// TestSweepSandboxesReportsALeftoverTaskSandbox pins the idle report: a task
// sandbox the listing still returns after its removal keeps the root from being
// reported idle, which is what withholds the budget reset.
func TestSweepSandboxesReportsALeftoverTaskSandbox(t *testing.T) {
	for _, test := range []struct {
		name      string
		removes   bool
		wantClean bool
	}{
		{name: "removed", removes: true, wantClean: true},
		{name: "left behind", removes: false, wantClean: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			const task = "proj-1mjusbm3wikhb0-opencode-1729000000000000000"
			root := t.TempDir()
			log := filepath.Join(t.TempDir(), "calls")
			goneMarker := filepath.Join(t.TempDir(), "gone")
			removeBody := ":"
			if test.removes {
				removeBody = ": > '" + goneMarker + "'"
			}
			binary := writeFakeLauncher(t, `#!/bin/sh
printf '%s\n' "$*" >> '`+log+`'
case "$*" in
"sandbox list -q --include-tasks")
  [ -e '`+goneMarker+`' ] || printf '`+task+`\n'
  ;;
"sandbox remove --force --yes `+task+`")
  `+removeBody+`
  ;;
esac
exit 0
`)

			recorder := &recordingTB{TB: t}
			if clean := SweepSandboxes(recorder, root, binary, "test"); clean != test.wantClean {
				t.Errorf("SweepSandboxes = %v, want %v (logs: %q)", clean, test.wantClean, recorder.logs)
			}
			if removed := callArgs(readCalls(t, log), "sandbox remove"); !slices.Equal(removed, []string{
				"--force --yes " + task,
			}) {
				t.Errorf("removed = %v, want the task sandbox", removed)
			}
			logs := strings.Join(recorder.logs, "\n")
			wantRemain := !test.removes
			if wantRemain != strings.Contains(logs, "sandboxes remain after the sweep: "+task) {
				t.Errorf(
					"logs = %q, want the surviving task sandbox reported: %v",
					recorder.logs,
					wantRemain,
				)
			}
		})
	}
}

// TestSweepSandboxesReportsAnUnconfirmedSweep pins the budget reset's gate: a
// sandbox that survives its removal leaves the root unconfirmed, and the sweep
// names what is left so the reset's refusal is traceable.
func TestSweepSandboxesReportsAnUnconfirmedSweep(t *testing.T) {
	root := t.TempDir()
	binary := writeFakeLauncher(t, `#!/bin/sh
case "$*" in
"sandbox list -q --include-tasks")
  printf 'project-1\n'
  ;;
esac
exit 0
`)

	recorder := &recordingTB{TB: t}
	if clean := SweepSandboxes(recorder, root, binary, "test"); clean {
		t.Error("SweepSandboxes = true, want false when a sandbox remains")
	}
	if len(recorder.logs) != 1 ||
		!strings.Contains(recorder.logs[0], "sandboxes remain after the sweep: project-1") {
		t.Errorf("logs = %q, want one report naming the remaining sandbox", recorder.logs)
	}
}

// TestListEverySandboxNameReportsAListingFailure pins the derivation's error arm:
// a listing that cannot run fails the whole derivation rather than yielding a
// partial set of names the sweep would treat as complete, and the launcher's own
// stderr is reported.
func TestListEverySandboxNameReportsAListingFailure(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
printf 'sandbox-list-broke\n' >&2
exit 3
`)

	names, err := listEverySandboxName(t.TempDir(), binary)
	if err == nil || !strings.Contains(err.Error(), "sandbox-list-broke") {
		t.Fatalf("listEverySandboxName = (%v, %v), want the listing failure", names, err)
	}
}

// TestLauncherOutputFoldsTheChildsStderrIntoItsError pins the failure report: a
// launcher subcommand that fails is reported with the arguments that ran, the
// child's own stderr (which is where a launcher writes why it refused), and the
// exit failure preserved as the cause.
func TestLauncherOutputFoldsTheChildsStderrIntoItsError(t *testing.T) {
	binary := writeFakeLauncher(t, `#!/bin/sh
printf 'partial\n'
printf 'launcher-broke\n' >&2
exit 3
`)

	out, err := launcherOutput(t.TempDir(), binary, "sandbox", "list", "-q")
	if err == nil {
		t.Fatalf("launcherOutput = (%q, nil), want the child's failure", out)
	}
	if out != nil {
		t.Errorf("launcherOutput out = %q, want none on failure", out)
	}
	for _, want := range []string{"sandbox list -q", "launcher-broke"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("launcherOutput error %q does not name %q", err, want)
		}
	}
	if !errors.As(err, new(*exec.ExitError)) {
		t.Errorf("launcherOutput error %q does not preserve the child's exit failure", err)
	}
}

// shellQuote returns s as a single-quoted shell word, so a temporary path with
// spaces or quotes still reads as one argument in a fake build script.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
