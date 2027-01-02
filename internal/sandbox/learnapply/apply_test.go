package learnapply

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
	"golang.org/x/sys/unix"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/modelsdev"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/analyser"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/options"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

const (
	testSlug         = "widget-abc"
	testCheckoutSlug = "checkout-abc"
)

// interactiveUI returns a UI that reports an interactive terminal. The returned
// counter counts the prompts it answered, so a test can assert the applier
// never asked.
func interactiveUI() (*termiotest.Mock, *int) {
	ui := &termiotest.Mock{IsInteractiveResult: true}
	answered := 0
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		answered++
		return applyFindingKey, nil
	}
	return ui, &answered
}

// decliningUI returns an interactive UI that declines every finding by taking
// the default of Select (the safe answer).
func decliningUI() *termiotest.Mock {
	return &termiotest.Mock{IsInteractiveResult: true}
}

// perSlugWrite builds one per-slug config-key finding.
func perSlugWrite(key string, value any) analyser.Finding {
	return analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session used " + key},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.ConfigKeyWrite{Key: key, Value: value}},
		},
	}
}

// withGroupLauncherConfig builds a real-path layout with one project group
// enclosing a project whose workspace-root locator reports the project root.
// Host home and XDG dirs are pinned to temp directories, and it returns the
// group config dir and the installed paths.
func withGroupLauncherConfig(t *testing.T) (string, configpaths.ConfigPaths) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	configpathstest.WithRealConfigPaths(t)
	homePath, err := configpaths.Get().UserHomeDir()
	require.NoError(t, err)
	home, err := filepath.EvalSymlinks(homePath)
	require.NoError(t, err)
	groupDir := filepath.Join(home, "group", configpaths.ProjectConfigDir)
	projectRoot := filepath.Join(home, "group", "project")
	for _, dir := range []string{groupDir, filepath.Join(projectRoot, configpaths.ProjectConfigDir)} {
		require.NoError(t, os.MkdirAll(dir, 0o750))
	}
	t.Chdir(projectRoot)
	configpathstest.WithWorkspaceRootLocator(t, func(string) (string, bool) {
		return projectRoot, true
	})
	return groupDir, configpaths.Get()
}

// unsetKeyEnvironment removes every environment variable bound to key for the
// test's duration, so a developer's or CI's environment cannot shadow the write
// a test expects to succeed.
func unsetKeyEnvironment(t *testing.T, key string) {
	t.Helper()
	for _, name := range viperconfig.EnvVarNames(key) {
		testutil.UnsetEnv(t, name)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

func assertNoFile(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists; want nothing written", path)
	}
}

// testManagedConfigAgent is the agent whose config-dir name a managed-config
// write targets: opencode2's primary config-dir name is "opencode2".
const testManagedConfigAgent = "opencode2"

// managedConfigFinding builds one per-slug managed-config finding.
func managedConfigFinding(name, content string) analyser.Finding {
	return analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session authored " + name},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Action: &analyser.ManagedConfigWrite{Name: name, Content: []byte(content)},
		}},
	}
}

// TestApplyManagedConfigWritesTheFile pins the managed-config write: the
// finding's content lands at <UserSlugConfigDir>/<agent dir name>/<Name>, the
// managed snippet path the next run's provisioning merges.
func TestApplyManagedConfigWritesTheFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	const content = "{\n  // the session's config\n  \"model\": \"sonnet\"\n}\n"
	results := Apply(
		[]analyser.Finding{managedConfigFinding("opencode.jsonc", content)},
		ApplyOptions{
			Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
		},
	)

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s) note=%q; want applied", results[0].Outcome, results[0].Err, results[0].Note)
	}
	if *answered != 1 {
		t.Errorf("the write asked %d prompts; want one", *answered)
	}
	against := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	if dirs := results[0].WroteDirs; len(dirs) != 1 || dirs[0] != against {
		t.Errorf("WroteDirs = %v; want the agent config dir %q", dirs, against)
	}
	if got := readFile(t, filepath.Join(against, "opencode.jsonc")); got != content {
		t.Errorf("opencode.jsonc = %q; want the finding's content %q", got, content)
	}
	// The managed file is configuration, not a credential (its values are
	// placeholders), so it is created world-readable at 0o644.
	info, err := os.Stat(filepath.Join(against, "opencode.jsonc"))
	if err != nil {
		t.Fatalf("stat opencode.jsonc: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o644 {
		t.Errorf("opencode.jsonc mode = %#o; want 0o644", got)
	}
}

func TestApplyManagedConfigKeepsTheModeOfAnExistingFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	against := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	if err := os.MkdirAll(against, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(against, "opencode.jsonc"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	results := Apply(
		[]analyser.Finding{managedConfigFinding("opencode.jsonc", `{"model":"sonnet"}`)},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	info, err := os.Stat(filepath.Join(against, "opencode.jsonc"))
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("opencode.jsonc mode = %#o; want the owner-only 0o600 kept", got)
	}
}

func TestApplyManagedConfigRefusesADestinationChangedSinceTheAnalysis(t *testing.T) {
	for name, tc := range map[string]struct {
		replaces string
		existing func(t *testing.T, path string)
		applied  bool
	}{
		"the file it patched":      {replaces: analyser.ManagedConfigDigest([]byte(`{}`)), existing: writeAt(`{}`), applied: true},
		"no file, as analysed":     {replaces: analyser.ManagedConfigAbsent, existing: func(*testing.T, string) {}, applied: true},
		"a file changed meanwhile": {replaces: analyser.ManagedConfigDigest([]byte(`{}`)), existing: writeAt(`{"a":1}`)},
		"a file created meanwhile": {replaces: analyser.ManagedConfigAbsent, existing: writeAt(`{}`)},
		"a file removed meanwhile": {replaces: analyser.ManagedConfigDigest([]byte(`{}`)), existing: func(*testing.T, string) {}},
		"a FIFO created meanwhile": {
			replaces: analyser.ManagedConfigAbsent,
			existing: func(t *testing.T, path string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, syscall.Mkfifo(path, 0o600))
			},
		},
		"a FIFO in place of an empty file": {
			replaces: analyser.ManagedConfigDigest(nil),
			existing: func(t *testing.T, path string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, syscall.Mkfifo(path, 0o600))
			},
		},
		"a dangling symlink created meanwhile": {
			replaces: analyser.ManagedConfigAbsent,
			existing: func(t *testing.T, path string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.Symlink("missing.jsonc", path))
			},
		},
		"a dangling symlink in place of an empty file": {
			replaces: analyser.ManagedConfigDigest(nil),
			existing: func(t *testing.T, path string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.Symlink("missing.jsonc", path))
			},
		},
		"a file at the read cap": {
			replaces: analyser.ManagedConfigDigest([]byte(atReadCap)),
			existing: writeAt(atReadCap),
			applied:  true,
		},
		"a file grown past the read cap": {
			replaces: analyser.ManagedConfigDigest([]byte(atReadCap)),
			existing: writeAt(atReadCap + " "),
		},
		"a destination it cannot read": {
			replaces: analyser.ManagedConfigAbsent,
			existing: func(t *testing.T, path string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(path, "blocked"), 0o700); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, _ := interactiveUI()
			against := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
			tc.existing(t, filepath.Join(against, "opencode.jsonc"))
			finding := managedConfigFinding("opencode.jsonc", `{"model":"sonnet"}`)
			finding.Writes[0].ManagedConfig().Replaces = tc.replaces

			results := Apply([]analyser.Finding{finding},
				ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun})

			if applied := results[0].Outcome == OutcomeApplied; applied != tc.applied {
				t.Fatalf("outcome = %q (%s) note=%q; want applied = %v",
					results[0].Outcome, results[0].Err, results[0].Note, tc.applied)
			}
			if !tc.applied && !strings.Contains(results[0].Note, "changed since the session ended") {
				t.Errorf("note = %q, want the changed destination named", results[0].Note)
			}
			if info, err := os.Lstat(
				filepath.Join(against, "opencode.jsonc"),
			); name == "a dangling symlink created meanwhile" &&
				(err != nil || info.Mode()&os.ModeSymlink == 0) {
				t.Errorf("the dangling symlink was replaced: %v", err)
			}
		})
	}
}

// atReadCap is a JSON object exactly as long as the write-back's read cap.
var atReadCap = `{}` + strings.Repeat(" ", int(readback.MaxHashedBytes)-2)

func TestCheckManagedDestinationReportsAReadThatFails(t *testing.T) {
	dir := t.TempDir()
	writeAt(`{}`)(t, filepath.Join(dir, "opencode.jsonc"))
	failManagedContentReads(t)

	err := checkManagedDestination(&analyser.ManagedConfigWrite{
		Name: "opencode.jsonc", Replaces: analyser.ManagedConfigDigest([]byte(`{}`)),
	}, dir)

	require.ErrorIs(t, err, errManagedContentRead)
	require.NotErrorIs(t, err, errManagedDestinationChanged)
}

func TestCheckManagedDestinationKeepsTheReadErrorsCause(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Symlink("opencode.jsonc", filepath.Join(dir, "opencode.jsonc")))

	err := checkManagedDestination(
		&analyser.ManagedConfigWrite{Name: "opencode.jsonc", Replaces: analyser.ManagedConfigAbsent},
		dir,
	)

	require.ErrorIs(t, err, syscall.ELOOP)
	require.NotErrorIs(t, err, errManagedDestinationChanged)
}

// TestApplyManagedConfigFailsOnADestinationItCannotRead pins that a destination
// the recheck cannot read fails the finding, which a replayed session retries,
// rather than reading as a changed one.
func TestApplyManagedConfigFailsOnADestinationItCannotRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	against := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(against, 0o700))
	require.NoError(t, os.Symlink("opencode.jsonc", filepath.Join(against, "opencode.jsonc")))
	finding := managedConfigFinding("opencode.jsonc", `{"model":"sonnet"}`)
	finding.Writes[0].ManagedConfig().Replaces = analyser.ManagedConfigDigest([]byte(`{}`))

	results := Apply([]analyser.Finding{finding},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun})

	if results[0].Outcome != OutcomeFailed || !strings.Contains(results[0].Err, "read the managed agent config") {
		t.Fatalf("outcome = %q err=%q; want failed naming the read", results[0].Outcome, results[0].Err)
	}
	if !strings.Contains(results[0].Err, syscall.ELOOP.Error()) {
		t.Errorf("err = %q; want the cause kept", results[0].Err)
	}
}

// TestApplyManagedConfigHoldsTheComparison pins the commit-time check: a
// managed-config write is planned and written only while the comparison it was
// derived from holds, and that hold is released only after the write ran.
func TestApplyManagedConfigHoldsTheComparison(t *testing.T) {
	for name, tc := range map[string]struct {
		holdErr error
		outcome Outcome
		note    string
	}{
		"a comparison that holds":          {outcome: OutcomeApplied},
		"a comparison that changed":        {holdErr: ErrComparisonChanged, outcome: OutcomeSkipped, note: "Start a new learning session"},
		"a comparison that cannot be held": {holdErr: errors.New("lock failed"), outcome: OutcomeFailed, note: "lock failed"},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, _ := interactiveUI()
			destination := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc")
			writtenWhenReleased := false
			hold := func() (func(), error) {
				if tc.holdErr != nil {
					return nil, tc.holdErr
				}
				return func() { _, err := os.Stat(destination); writtenWhenReleased = err == nil }, nil
			}

			results := Apply(
				[]analyser.Finding{managedConfigFinding("opencode.jsonc", `{"model":"sonnet"}`)},
				ApplyOptions{
					Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
					HoldComparison: hold,
				},
			)

			if results[0].Outcome != tc.outcome || !strings.Contains(results[0].Note, tc.note) {
				t.Fatalf(
					"outcome = %q note=%q; want %q naming %q",
					results[0].Outcome,
					results[0].Note,
					tc.outcome,
					tc.note,
				)
			}
			if _, err := os.Stat(destination); (err == nil) != (tc.outcome == OutcomeApplied) {
				t.Errorf("destination written = %v; want %v", err == nil, tc.outcome == OutcomeApplied)
			}
			if tc.outcome == OutcomeApplied && !writtenWhenReleased {
				t.Error("the comparison was released before the write ran")
			}
		})
	}
}

// TestApplyHoldsNoComparisonForAFindingWithoutManagedConfig pins that only a
// managed-config write depends on the comparison.
func TestApplyHoldsNoComparisonForAFindingWithoutManagedConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session narrowed the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"}},
		},
	}

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, SetByFlag: func(string) bool { return false },
		HoldComparison: func() (func(), error) { return nil, ErrComparisonChanged },
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s) note=%q; want applied", results[0].Outcome, results[0].Err, results[0].Note)
	}
}

// writeAt writes content at the path a test is given, creating its directory.
func writeAt(content string) func(t *testing.T, path string) {
	return func(t *testing.T, path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestApplyManagedConfigDoesNotTreatAgentConfigAsLauncherConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	directory := filepath.Join(paths.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(directory, 0o700))
	testutil.WritePath(t, filepath.Join(directory, "config.json"), `{"model":"existing"}`)
	ui, answered := interactiveUI()
	const content = `{"model":"learned"}`

	results := Apply([]analyser.Finding{managedConfigFinding("opencode.learned.jsonc", content)}, ApplyOptions{
		Paths: paths, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(t, 1, *answered)
	require.JSONEq(t, content, readFile(t, filepath.Join(directory, "opencode.learned.jsonc")))
	require.JSONEq(t, `{"model":"existing"}`, readFile(t, filepath.Join(directory, "config.json")))
}

func TestApplyRefusesAnUnreadableProjectHomeManifestBeforeWriting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDirectory := paths.UserSlugConfigDir(testSlug)
	projectPath := filepath.Join(paths.ProjectConfigDir(), "config.yaml")
	const projectConfig = "home: [\n"
	testutil.WritePath(t, projectPath, projectConfig)
	ui, answered := interactiveUI()

	results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: paths, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, paths.ProjectConfigDir())
	require.Contains(t, results[0].Note, "cannot be read for editing")
	require.NotEmpty(t, results[0].Err)
	require.Empty(t, results[0].WroteDirs)
	require.Zero(t, *answered)
	require.Equal(t, projectConfig, readFile(t, projectPath))
	require.NoFileExists(t, filepath.Join(slugDirectory, "env.secret.yaml"))
	require.NoFileExists(t, filepath.Join(slugDirectory, "config.yaml"))
	require.NoDirExists(t, filepath.Join(slugDirectory, "home"))
}

// TestApplyRefusesAProjectHomeManifestBrokenDuringThePrompt pins that the
// project home mappings are read again after the prompt, so a project config
// changed while the prompt is open refuses the transfer before its first write.
func TestApplyRefusesAProjectHomeManifestBrokenDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	slugDirectory := paths.UserSlugConfigDir(testSlug)
	ui, answered := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		*answered++
		testutil.WritePath(t, filepath.Join(paths.ProjectConfigDir(), "config.yaml"), "home: [\n")
		return applyFindingKey, nil
	}

	results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: paths, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
	})

	require.Equal(t, 1, *answered)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "cannot be read for editing")
	require.Empty(t, results[0].WroteDirs)
	require.NoFileExists(t, filepath.Join(slugDirectory, "env.secret.yaml"))
	require.NoDirExists(t, filepath.Join(slugDirectory, "home"))
}

// TestApplyManagedConfigWritesEveryWrite pins that every managed-config write of
// a finding is written: the plan loop must continue past a managed-config write
// rather than stop at it, so a finding carrying more than one managed file lands
// all of them.
func TestApplyManagedConfigWritesEveryWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	against := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session authored two config files"},
		Writes: []analyser.Write{
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.ManagedConfigWrite{Name: "opencode.jsonc", Content: []byte("model: sonnet\n")},
			},
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.ManagedConfigWrite{Name: "opencode.extra.jsonc", Content: []byte("theme: dark\n")},
			},
		},
	}

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if got := readFile(t, filepath.Join(against, "opencode.jsonc")); got != "model: sonnet\n" {
		t.Errorf("opencode.jsonc = %q; want the first write's content", got)
	}
	if got := readFile(t, filepath.Join(against, "opencode.extra.jsonc")); got != "theme: dark\n" {
		t.Errorf("opencode.extra.jsonc = %q; want the second write's content", got)
	}
}

// TestApplyManagedConfigCreatesTheDir pins that the managed-config write creates
// the agent config directory it targets, so a session's first changed config
// file has somewhere to land.
func TestApplyManagedConfigCreatesTheDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	against := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	if _, err := os.Stat(against); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists before the write; want the agent config dir absent", against)
	}
	const content = "model: sonnet\n"

	results := Apply(
		[]analyser.Finding{managedConfigFinding("opencode.jsonc", content)},
		ApplyOptions{
			Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
		},
	)

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	info, err := os.Stat(against)
	if err != nil {
		t.Fatalf("stat %s: %v; want the agent config dir created", against, err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory; want one", against)
	}
	if got := readFile(t, filepath.Join(against, "opencode.jsonc")); got != content {
		t.Errorf("opencode.jsonc = %q; want the finding's content %q", got, content)
	}
}

// TestApplyManagedConfigProjectScopeIsGated pins that a project-scope
// managed-config write is skipped, not written: the applier has no per-file
// project-trust approval (only ApproveSettingWrite, keyed by a launcher config
// key), so the finding is refused before any prompt or write.
func TestApplyManagedConfigProjectScopeIsGated(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	finding := managedConfigFinding("opencode.jsonc", "model: sonnet\n")
	finding.Writes[0].Scope = analyser.ScopeProject

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug,
		Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("a project-scope managed write asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.ProjectConfigDir(), "opencode2", "opencode.jsonc"))
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyManagedConfigRefusesANonPathElementName pins the single-path-element
// guard: the applier joins ManagedConfigWrite.Name under the scope directory, so
// a name that is empty, a dot-segment, or carries a separator is refused before
// any write — nothing may escape the target directory or name a directory.
func TestApplyManagedConfigRefusesANonPathElementName(t *testing.T) {
	for _, name := range []string{"", ".", "..", "../escape.jsonc", "nested/escape.jsonc"} {
		t.Run("name "+strconv.Quote(name), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, answered := interactiveUI()

			results := Apply(
				[]analyser.Finding{managedConfigFinding(name, "model: sonnet\n")},
				ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
			)

			if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
				t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
			}
			if *answered != 0 {
				t.Errorf("an invalid managed name asked %d prompts; want none", *answered)
			}
			if strings.ContainsRune(name, filepath.Separator) {
				assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", name))
			}
		})
	}
}

// TestApplyManagedConfigRefusesAnEmptyAgent pins that an unset Agent is refused
// rather than silently resolving to the default agent's config dir: the write
// must name the agent it targets.
func TestApplyManagedConfigRefusesAnEmptyAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	results := Apply(
		[]analyser.Finding{managedConfigFinding("opencode.jsonc", "model: sonnet\n")},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("an empty agent asked %d prompts; want none", *answered)
	}
	// The default agent is opencode2; its dir must not be touched.
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyManagedConfigRefusesAnUnknownAgent pins that an Agent naming no
// registered profile is refused rather than writing into a directory no scope
// reads: the target dir is derived from a real agent's config-dir name.
func TestApplyManagedConfigRefusesAnUnknownAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	results := Apply(
		[]analyser.Finding{managedConfigFinding("opencode.jsonc", "model: sonnet\n")},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: "no-such-agent", UI: ui, Mode: options.ModeRun},
	)

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("an unknown agent asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "no-such-agent", "opencode.jsonc"))
}

// unusableConfigDirAgent is a registered stub whose config-dir name is not a
// single path element, so agent.ConfigDirNames rejects it. It drives the
// managed-config write's "no usable config-dir name" refusal, which no built-in
// profile reaches.
type unusableConfigDirAgent struct{ name string }

func (a unusableConfigDirAgent) Name() string             { return a.name }
func (unusableConfigDirAgent) ConfigDirName() string      { return "bad/name" }
func (unusableConfigDirAgent) Experimental() bool         { return false }
func (unusableConfigDirAgent) ImageSpec() agent.ImageSpec { return agent.ImageSpec{} }

// withUnusableConfigDirAgent registers the stub under name for the test,
// restoring the built-in afterward.
func withUnusableConfigDirAgent(t *testing.T, name string) {
	t.Helper()
	original, ok := agent.Lookup(name)
	if !ok {
		t.Fatalf("%s must be a registered agent", name)
	}
	agent.Register(unusableConfigDirAgent{name: name})
	t.Cleanup(func() { agent.Register(original) })
}

// TestApplyManagedConfigRefusesAnUnusableConfigDir pins that a profile declaring
// a config-dir name that is not a single path element is refused: "bad/name"
// would escape the scope directory, so no file is written.
func TestApplyManagedConfigRefusesAnUnusableConfigDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()
	withUnusableConfigDirAgent(t, "codex")

	results := Apply(
		[]analyser.Finding{managedConfigFinding("config.toml", "model = \"x\"\n")},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun},
	)

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("an unusable config dir asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "bad", "name", "config.toml"))
}

func TestApplyDryRunWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui, answered := interactiveUI()
	cp := configpaths.Get()

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModePreview,
	})

	if len(results) != 1 || results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcomes = %+v; want one OutcomeSkipped", results)
	}
	if *answered != 0 {
		t.Errorf("the preview asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

func TestApplyNonInteractivePrintsOneLineAndWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui := &termiotest.Mock{}
	cp := configpaths.Get()

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if len(results) != 1 || results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcomes = %+v; want one OutcomeSkipped", results)
	}
	if len(ui.AcknowledgeCalls) != 1 {
		t.Errorf("AcknowledgeCalls = %v; want exactly one line", ui.AcknowledgeCalls)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

func TestApplyDeclinedEvidenceIsSkipped(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	finding := perSlugWrite("network.profile", "none")
	finding.EvidenceHash = finding.Evidence.Hash()
	if err := recordLearnDecline(testSlug, finding.EvidenceHash); err != nil {
		t.Fatalf("record decline: %v", err)
	}

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q; want skipped", results[0].Outcome)
	}
	if results[0].Note != "declined for this evidence" {
		t.Errorf("Note = %q; want it to name the recorded decline", results[0].Note)
	}
	if *answered != 0 {
		t.Errorf("a declined finding asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

func TestApplyPerSlugWritesThroughWriteSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	dir := cp.UserSlugConfigDir(testSlug)
	if len(results[0].WroteDirs) != 1 || results[0].WroteDirs[0] != dir {
		t.Errorf("WroteDirs = %v; want the per-slug dir %q", results[0].WroteDirs, dir)
	}
	if content := readFile(t, filepath.Join(dir, "config.yaml")); !strings.Contains(content, "profile: none") {
		t.Errorf("config.yaml = %q; want it to set network.profile to none", content)
	}
}

// TestApplyWritesLiteralOverrideForLiteralGroupKey pins that a per-slug config
// write over a group's literal dotted key uses a literal dotted override, while
// a nested group key keeps a nested write that a project nested override still
// beats.
func TestApplyWritesLiteralOverrideForLiteralGroupKey(t *testing.T) {
	for _, tc := range []struct {
		name, groupConfig, wantPerSlug string
		checkProjectPrecedence         bool
	}{
		{
			name:        "literal group key",
			groupConfig: "memory-autogrow.enabled: false\n",
			wantPerSlug: "memory-autogrow.enabled: true\n",
		},
		{
			name:                   "nested group key",
			groupConfig:            "memory-autogrow:\n  enabled: false\n",
			wantPerSlug:            "memory-autogrow:\n  enabled: true\n",
			checkProjectPrecedence: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir, cp := withGroupLauncherConfig(t)
			unsetKeyEnvironment(t, "memory-autogrow.enabled")
			testutil.WriteFile(t, groupDir, "config.yaml", tc.groupConfig)
			ui, _ := interactiveUI()

			results := Apply([]analyser.Finding{perSlugWrite("memory-autogrow.enabled", true)}, ApplyOptions{
				Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			})

			require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
			content := readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
			require.Equal(t, tc.wantPerSlug, content)
			value, ok := viperconfig.SettingValue(cp, testSlug, "memory-autogrow.enabled")
			require.True(t, ok)
			require.Equal(t, true, value)
			resolver, err := viperconfig.NewResolver(nil, cp, testSlug)
			require.NoError(t, err)
			require.True(t, resolver.Config().MemoryAutogrow.Enabled)

			if tc.checkProjectPrecedence {
				testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", tc.groupConfig)
				resolver, err := viperconfig.NewResolver(nil, cp, testSlug)
				require.NoError(t, err)
				require.False(t, resolver.Config().MemoryAutogrow.Enabled,
					"a project nested override must still beat the per-slug nested override")
			}
		})
	}
}

func TestApplySkipsProjectOwnedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.egress-allow")
	cp := configpaths.Get()

	projectFile := filepath.Join(cp.ProjectConfigDir(), "config.yaml")
	if err := viperconfig.WriteSetting(
		cp.ProjectConfigDir(),
		"network.egress-allow",
		[]string{"api.example"},
	); err != nil {
		t.Fatalf("seed the project config: %v", err)
	}
	before := readFile(t, projectFile)

	ui, answered := interactiveUI()
	results := Apply(
		[]analyser.Finding{perSlugWrite("network.egress-allow", []string{"api.example", "new.example"})},
		ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		},
	)

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("a shadowed key asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
	if after := readFile(t, projectFile); after != before {
		t.Errorf("project config changed to %q; want it untouched %q", after, before)
	}
}

// TestApplySkipsAKeyTheProjectTakesOverDuringThePrompt pins that the plan is
// checked again after the prompt: a key the project starts defining while the
// prompt is open is skipped, not written to the per-slug config it would lose to.
func TestApplySkipsAKeyTheProjectTakesOverDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.egress-allow")
	cp := configpaths.Get()
	ui, answered := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		*answered++
		require.NoError(t, viperconfig.WriteSetting(cp.ProjectConfigDir(), "network.egress-allow",
			[]string{"api.example"}))
		return applyFindingKey, nil
	}

	results := Apply(
		[]analyser.Finding{perSlugWrite("network.egress-allow", []string{"api.example", "new.example"})},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, 1, *answered)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.NotEmpty(t, results[0].Note)
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

func TestApplyUnsupportedFormatSkips(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()

	dir := cp.UserSlugConfigDir(testSlug)
	const json5 = "{\n  // comment\n  \"network\": { \"profile\": \"none\" },\n}\n"
	testutil.WriteFile(t, dir, "config.json5", json5)

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q; want skipped", results[0].Outcome)
	}
	if !strings.Contains(results[0].Err, viperconfig.ErrUnsupportedConfigFormat.Error()) {
		t.Errorf("Err = %q; want it to name ErrUnsupportedConfigFormat", results[0].Err)
	}
	if *answered != 0 {
		t.Errorf("an uneditable config asked %d prompts; want none", *answered)
	}
	if content := readFile(t, filepath.Join(dir, "config.json5")); content != json5 {
		t.Errorf("config.json5 = %q; want it untouched", content)
	}
	assertNoFile(t, filepath.Join(dir, "config.yaml"))
}

func TestApplyMoveIsAtomic(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	// An unparseable project secret file is refused at plan time, so the whole
	// move skips before its project removal runs.
	projectContent := "OPENAI_API_KEY: [unterminated\n"
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectContent)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "OPENAI_API_KEY committed in the project config"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true}},
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"}},
			},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-secret", true },
	})

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q; want skipped (the project secret file cannot be edited)", results[0].Outcome)
	}
	if results[0].Err == "" {
		t.Error("Err is empty; want the unparseable secret file's message")
	}
	if !strings.Contains(results[0].Note, results[0].Err) {
		t.Errorf("Note = %q; want it to carry Err = %q", results[0].Note, results[0].Err)
	}
	if content := readFile(t, filepath.Join(cp.ProjectConfigDir(), "env.secret.yaml")); content != projectContent {
		t.Errorf("project secret changed to %q; want it untouched", content)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyMoveDoesNotLoseProjectSecret pins that a move whose later write cannot
// run is refused before its first write runs: an unparseable per-slug
// env.secret.yaml makes the whole finding skip, so the committed project secret
// is never removed. Validating only at execution time ran the project removal
// first and lost the credential when the per-slug write then failed.
func TestApplyMoveDoesNotLoseProjectSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	projectContent := "OPENAI_API_KEY:\n  value: committed\n  host: api.openai.com\n"
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectContent)
	// The per-slug target is unparseable, so its write cannot run.
	testutil.WriteFile(t, cp.UserSlugConfigDir(testSlug), "env.secret.yaml", "OPENAI_API_KEY: [unterminated\n")

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "OPENAI_API_KEY committed in the project config"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true}},
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"}},
			},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-secret", true },
	})

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q (%s); want skipped (the per-slug write cannot run)", results[0].Outcome, results[0].Err)
	}
	if content := readFile(t, filepath.Join(cp.ProjectConfigDir(), "env.secret.yaml")); content != projectContent {
		t.Errorf("project secret changed to %q; want the committed secret untouched %q", content, projectContent)
	}
}

func TestApplySecretMigratesStaticOnly(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	static := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session sent OPENAI_API_KEY"},
		Writes: []analyser.Write{
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{
					EnvVar:   "OPENAI_API_KEY",
					Provider: "openai",
					Hosts:    []string{"api.openai.com"},
				},
			},
		},
	}
	login := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session used GH_TOKEN"},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{EnvVar: "GH_TOKEN", Provider: "github"},
		}},
	}
	loginReads := 0
	results := Apply([]analyser.Finding{static, login}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(w analyser.SecretWrite) (string, bool) {
			if w.EnvVar == "GH_TOKEN" {
				loginReads++
			}
			return "sk-secret", true
		},
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("static secret outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if dirs := results[0].WroteDirs; len(dirs) != 1 || dirs[0] != cp.UserSlugConfigDir(testSlug) {
		t.Errorf("WroteDirs = %v; want the per-slug dir %q", dirs, cp.UserSlugConfigDir(testSlug))
	}
	if results[1].Outcome != OutcomeSkipped {
		t.Fatalf("login outcome = %q; want skipped", results[1].Outcome)
	}
	if loginReads != 0 {
		t.Errorf("a login credential's value was read %d times; want never", loginReads)
	}
	content := readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
	if !strings.Contains(content, "OPENAI_API_KEY") || !strings.Contains(content, "api.openai.com") {
		t.Errorf("env.secret.yaml = %q; want the static secret with its host", content)
	}
	if !strings.Contains(content, "sk-secret") {
		t.Errorf("env.secret.yaml = %q; want the static value", content)
	}
	if strings.Contains(content, "GH_TOKEN") {
		t.Errorf("env.secret.yaml = %q; want no login credential", content)
	}
	if strings.Contains(content, "allow_any_host_dangerous") {
		t.Errorf("env.secret.yaml = %q; want no allow_any_host_dangerous", content)
	}
}

// TestApplySecretSetsThePlaceholder pins that an applied static secret carries
// the guest-visible placeholder for its env var, so the managed config's
// ${ENVVAR} is the placeholder the runtime substitutes rather than an undefined
// reference.
func TestApplySecretSetsThePlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session sent OPENAI_API_KEY"},
		Writes: []analyser.Write{
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{
					EnvVar:   "OPENAI_API_KEY",
					Provider: "openai",
					Hosts:    []string{"api.openai.com"},
				},
			},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-secret", true },
	})
	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}

	content := readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
	placeholder := envsecret.PlaceholderFor("OPENAI_API_KEY")
	if !strings.Contains(content, "placeholder: "+placeholder) {
		t.Errorf("env.secret.yaml = %q; want placeholder %s", content, placeholder)
	}
}

// TestApplySecretKeepsACarriedPlaceholder pins that a write that names a
// placeholder keeps it: a narrowing rewrites the declaration with the value the
// user's agent config already sends, not the env-var default.
func TestApplySecretKeepsACarriedPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	finding := analyser.Finding{
		Kind:     analyser.KindConfig,
		Evidence: analyser.Evidence{Summary: "static secret CUSTOM_TOKEN allows any host"},
		Writes: []analyser.Write{{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{
				EnvVar:      "CUSTOM_TOKEN",
				Hosts:       []string{"api.example"},
				Placeholder: "msb-custom",
				Source:      cp.UserSlugConfigDir(testSlug),
			},
		}},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-secret", true },
	})
	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}

	content := readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
	if !strings.Contains(content, "placeholder: msb-custom") {
		t.Errorf("env.secret.yaml = %q; want the carried placeholder msb-custom", content)
	}
}

func TestApplyProjectScopeIsGated(t *testing.T) {
	t.Run("project scope extends the approval", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		unsetKeyEnvironment(t, "network.profile")
		cp := configpaths.Get()
		if err := viperconfig.WriteSetting(cp.ProjectConfigDir(), "network.profile", "broad"); err != nil {
			t.Fatalf("seed the project config: %v", err)
		}
		approveProjectLayer(t, cp)

		ui, _ := interactiveUI()
		finding := analyser.Finding{
			Evidence: analyser.Evidence{Summary: "the session narrowed the profile"},
			Writes: []analyser.Write{
				{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"}},
			},
		}
		results := Apply([]analyser.Finding{finding}, ApplyOptions{
			Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
		})

		if results[0].Outcome != OutcomeApplied {
			t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
		}
		if dirs := results[0].WroteDirs; len(dirs) != 1 || dirs[0] != cp.ProjectConfigDir() {
			t.Errorf("WroteDirs = %v; want the project config dir %q", dirs, cp.ProjectConfigDir())
		}
		if !projectLayerApproved(t, cp) {
			t.Error(
				"a project-scope write left the project config needing approval; ApproveSettingWrite was not called",
			)
		}
	})

	t.Run("per-slug scope records no approval", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		unsetKeyEnvironment(t, "network.profile")
		cp := configpaths.Get()

		ui, _ := interactiveUI()
		results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
			Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
		})

		if results[0].Outcome != OutcomeApplied {
			t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
		}
		if _, found, err := projecttrust.LoadApproval(testCheckoutSlug); err != nil {
			t.Fatalf("load approval: %v", err)
		} else if found {
			t.Error("a per-slug write recorded a project approval; the trust gate must not run for it")
		}
	})
}

func TestApplyNeverShadowedByFlagOrEnv(t *testing.T) {
	t.Run("flag", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		cp := configpaths.Get()
		ui, answered := interactiveUI()

		results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			SetByFlag: func(key string) bool { return key == "network.profile" },
		})

		if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
			t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
		}
		if *answered != 0 {
			t.Errorf("a flag-shadowed key asked %d prompts; want none", *answered)
		}
		assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
	})

	t.Run("environment", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		cp := configpaths.Get()
		t.Setenv(viperconfig.EnvVarNames("network.profile")[0], "none")
		ui, _ := interactiveUI()

		results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		})

		if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
			t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
		}
		assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
	})

	t.Run("flag predicate false writes", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		unsetKeyEnvironment(t, "network.profile")
		cp := configpaths.Get()
		ui, _ := interactiveUI()

		results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			SetByFlag: func(string) bool { return false },
		})

		if results[0].Outcome != OutcomeApplied {
			t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
		}
	})
}

func TestApplyAssumeYesDoesNotAccept(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	ui := decliningUI()
	ui.SetAssumeYes(true)
	ui.SelectFn = nil // Select is not answered by assume-yes; it takes its default.

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeDeclined {
		t.Fatalf("outcome = %q; want declined (assume-yes must not answer the prompt)", results[0].Outcome)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

// TestApplyAcceptAllSkipsThePrompt pins the top-level "Save all": with AcceptAll
// set, every writable finding is applied without a per-finding Select.
func TestApplyAcceptAllSkipsThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AcceptAll: true,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if *answered != 0 {
		t.Errorf("AcceptAll asked %d prompts; want none", *answered)
	}
}

func TestApplyUsesTheSelectedManagedConfigInsteadOfAFindingsYesNoPrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, prompts := interactiveUI()
	setting := transfer.ImportSetting{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
	} //exhaustruct:ignore // selection reads only path and safe display fields
	finding := selectedManagedConfigFinding(`{"model":"opus","theme":"dark"}`, []transfer.ImportSetting{setting}, false)
	selected := findingWithManagedContent(finding, `{"model":"opus"}`)
	selected.EvidenceHash = "selected-parts"
	selectedByUser := false

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
		SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
			selectedByUser = true
			if proposal.EvidenceHash != finding.EvidenceHash {
				t.Errorf(
					"selection proposal hash = %q, want full proposal %q",
					proposal.EvidenceHash,
					finding.EvidenceHash,
				)
			}
			return selected, true, nil
		},
	})

	require.True(t, selectedByUser)
	require.Equal(t, 0, *prompts, "the numbered selection replaces the yes/no question")
	require.Equal(t, OutcomeApplied, results[0].Outcome)
	require.Equal(t, "selected-parts", results[0].Finding.EvidenceHash)
	path := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc")
	require.JSONEq(t, `{"model":"opus"}`, readFile(t, path))
}

func TestSelectManagedConfigForApplyReturnsTheAcceptedStateAndFinding(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	setting := transfer.ImportSetting{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
	} //exhaustruct:ignore // selection reads only path and safe display fields
	finding := selectedManagedConfigFinding(`{"model":"opus"}`, []transfer.ImportSetting{setting}, false)
	selected := findingWithManagedContent(finding, `{"model":"selected"}`)
	selected.EvidenceHash = "selected-parts"
	options := ApplyOptions{
		Paths: configpaths.Get(), Slug: testSlug, Agent: testManagedConfigAgent,
		SelectManagedConfig: func(analyser.Finding) (analyser.Finding, bool, error) {
			return selected, false, nil
		},
	}

	result := newApplyResult(finding, "", "")
	got, accepted := selectManagedConfigForApply(finding, options, &result)
	require.False(t, accepted)
	require.Equal(t, finding, got)
	require.Equal(t, OutcomeDeclined, result.Outcome)

	options.SelectManagedConfig = func(analyser.Finding) (analyser.Finding, bool, error) {
		return selected, true, nil
	}
	result = newApplyResult(finding, "", "")
	got, accepted = selectManagedConfigForApply(finding, options, &result)
	require.True(t, accepted)
	require.Equal(t, selected, got)
	require.Empty(t, result.Outcome)

	options.SelectManagedConfig = func(analyser.Finding) (analyser.Finding, bool, error) {
		return selected, true, errors.New("selection failed")
	}
	result = newApplyResult(finding, "", "")
	got, accepted = selectManagedConfigForApply(finding, options, &result)
	require.False(t, accepted)
	require.Equal(t, finding, got)
	require.Equal(t, OutcomeFailed, result.Outcome)
	require.Contains(t, result.Err, "selection failed")
}

func TestHasManagedConfigSelectionRequiresACallbackWritableSettingAndNonEmptyLines(t *testing.T) {
	setting := transfer.ImportSetting{
		Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
	} //exhaustruct:ignore // selection reads only path and safe display fields
	withLines := selectedManagedConfigFinding(`{"model":"opus"}`, []transfer.ImportSetting{setting}, false)
	withoutLines := selectedManagedConfigFinding(`{"model":"opus"}`, nil, false)
	withoutManaged := managedConfigFinding("opencode.jsonc", `{"model":"opus"}`)
	withoutManaged.Writes = []analyser.Write{{Scope: analyser.ScopePerSlugUser, Text: "a note"}}
	options := ApplyOptions{SelectManagedConfig: func(analyser.Finding) (analyser.Finding, bool, error) {
		return analyser.Finding{}, true, nil
	}}

	require.True(t, hasManagedConfigSelection(withLines, options))
	require.False(t, hasManagedConfigSelection(withoutLines, options))
	require.False(t, hasManagedConfigSelection(withoutManaged, options))
	require.False(t, hasManagedConfigSelection(withLines, ApplyOptions{
		SelectManagedConfig: nil,
	}))
}

func TestApplySaveAllSelectsAskedManagedConfigButSkipsSelectionWithoutAskedParts(t *testing.T) {
	for _, test := range []struct {
		name       string
		asked      bool
		large      bool
		wantPrompt bool
	}{
		{name: "preselected only"},
		{name: "asked part", asked: true, wantPrompt: true},
		{name: "large part", large: true, wantPrompt: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, prompts := interactiveUI()
			setting := transfer.ImportSetting{
				Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
				Asked: test.asked, Large: test.large,
			} //exhaustruct:ignore // selection reads only path and safe display fields
			finding := selectedManagedConfigFinding(`{"model":"opus"}`, []transfer.ImportSetting{setting}, test.asked)
			finding.AlwaysAsk = test.asked
			selectorCalls := 0

			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
				AcceptAll: true,
				SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
					selectorCalls++
					return proposal, true, nil
				},
			})

			require.Equal(t, OutcomeApplied, results[0].Outcome)
			require.Equal(t, test.wantPrompt, selectorCalls > 0)
			require.Zero(t, *prompts, "Save all must not ask a yes/no question for a selection-backed finding")
		})
	}
}

func TestApplyDoesNotWriteWhenManagedConfigSelectionDeclinesOrErrors(t *testing.T) {
	for _, test := range []struct {
		name        string
		selectError error
		wantOutcome Outcome
	}{
		{name: "declined", wantOutcome: OutcomeDeclined},
		{name: "selection error", selectError: errors.New("selection failed"), wantOutcome: OutcomeFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, prompts := interactiveUI()
			setting := transfer.ImportSetting{
				Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
			} //exhaustruct:ignore // selection reads only path and safe display fields
			finding := selectedManagedConfigFinding(`{"model":"opus"}`, []transfer.ImportSetting{setting}, false)
			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
				SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
					selected := findingWithManagedContent(proposal, `{"model":"selected"}`)
					selected.EvidenceHash = "selected-parts"
					return selected, false, test.selectError
				},
			})

			require.Equal(t, test.wantOutcome, results[0].Outcome)
			require.Zero(t, *prompts)
			assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
			if test.wantOutcome == OutcomeDeclined {
				declined, err := learnDeclined(testSlug, "full-proposal")
				require.NoError(t, err)
				require.True(t, declined, "decline must use the full proposal's evidence hash")
				declined, err = learnDeclined(testSlug, "selected-parts")
				require.NoError(t, err)
				require.False(t, declined, "a decline must not be keyed on a selected subset")
			}
		})
	}
}

func selectedManagedConfigFinding(
	content string, settings []transfer.ImportSetting, asked bool,
) analyser.Finding {
	finding := managedConfigFinding("opencode.jsonc", content)
	finding.EvidenceHash = "full-proposal"
	finding.AlwaysAsk = asked
	finding.Writes[0].ManagedConfig().SelectionSettings = settings
	return finding
}

func findingWithManagedContent(finding analyser.Finding, content string) analyser.Finding {
	selected := finding
	selected.Writes = append([]analyser.Write(nil), finding.Writes...)
	managed := *finding.Writes[0].ManagedConfig()
	managed.Content = []byte(content)
	selected.Writes[0].Action = &managed
	return selected
}

func TestApplyDoesNotSelectOrWriteStrictConfigOutsideInteractiveRunMode(t *testing.T) {
	for _, test := range []struct {
		name string
		mode options.Mode
		yes  bool
	}{
		{name: "preview", mode: options.ModePreview},
		{name: "assume yes", mode: options.ModeRun, yes: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, _ := interactiveUI()
			if test.yes {
				ui.SetAssumeYes(true)
				ui.IsInteractiveResult = false
			}
			setting := transfer.ImportSetting{
				Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
			} //exhaustruct:ignore // selection reads only path and safe display fields
			finding := managedConfigFinding("opencode.jsonc", `{"model":"opus"}`)
			finding.EvidenceHash = "full-proposal"
			finding.AlwaysAsk = true
			finding.Writes[0].ManagedConfig().SelectionSettings = []transfer.ImportSetting{setting}
			finding.Writes = append([]analyser.Write{
				{
					Scope: analyser.ScopePerSlugUser,
					Action: &analyser.SecretWrite{
						Value:  "sk-ant-unique-never-write-123456",
						EnvVar: "TOKEN",
						Hosts:  []string{"api.example.com"},
					},
				},
			}, finding.Writes...)
			selectorCalled := false

			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: test.mode,
				SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
					selectorCalled = true
					return proposal, true, nil
				},
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome)
			require.False(t, selectorCalled)
			assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
			assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
		})
	}
}

// TestApplyAcceptAllStillAsksAFindingThatAlwaysAsks pins that Save all does not
// accept a learned scope: the finding is put to the user, and a declined or
// unanswered prompt writes nothing.
func TestApplyAcceptAllStillAsksAFindingThatAlwaysAsks(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	alwaysAsks := perSlugWrite("network.profile", "none")
	alwaysAsks.AlwaysAsk = true

	declined := Apply([]analyser.Finding{alwaysAsks}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: decliningUI(), Mode: options.ModeRun, AcceptAll: true,
	})
	if declined[0].Outcome != OutcomeDeclined {
		t.Fatalf("outcome = %q; want declined under Save all", declined[0].Outcome)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))

	ui, answered := interactiveUI()
	accepted := Apply([]analyser.Finding{alwaysAsks}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AcceptAll: true,
	})
	if accepted[0].Outcome != OutcomeApplied || *answered != 1 {
		t.Fatalf("outcome = %q after %d prompts; want applied after one", accepted[0].Outcome, *answered)
	}
}

// TestApplyAcceptAllStillRefusesAShadowedKey pins that AcceptAll still runs the
// write planner: a project-owned key is refused, never applied.
func TestApplyAcceptAllStillRefusesAShadowedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.egress-allow")
	cp := configpaths.Get()
	if err := viperconfig.WriteSetting(
		cp.ProjectConfigDir(),
		"network.egress-allow",
		[]string{"api.example"},
	); err != nil {
		t.Fatalf("seed the project config: %v", err)
	}

	ui, answered := interactiveUI()
	results := Apply(
		[]analyser.Finding{perSlugWrite("network.egress-allow", []string{"api.example", "new.example"})},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun, AcceptAll: true},
	)

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q; want skipped for a shadowed key", results[0].Outcome)
	}
	if *answered != 0 {
		t.Errorf("a shadowed key asked %d prompts; want none", *answered)
	}
}

// TestApplyPromptSurfacesWriteText: a write's free text is part of the question
// the user accepts, so a proposal that must state a fact renders it.
func TestApplyPromptSurfacesWriteText(t *testing.T) {
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session used api.example"},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Text:   "The network policy is creation-only.",
			Action: &analyser.ConfigKeyWrite{Key: "network.egress-allow"},
		}},
	}

	prompt := applyPrompt(finding)

	if !strings.Contains(prompt, "the session used api.example") {
		t.Errorf("prompt = %q; want the evidence summary", prompt)
	}
	if !strings.Contains(prompt, "The network policy is creation-only.") {
		t.Errorf("prompt = %q; want the write's text", prompt)
	}
	if !strings.Contains(prompt, "Apply this change?") {
		t.Errorf("prompt = %q; want the final question line", prompt)
	}
}

// The entry lines of a proposed egress lock render in its own dialog
// (egressLockPrompt with numberedDestinations); the lock-dialog tests are in
// egress_lock_test.go.

// TestApplyPromptListsDestinationsOnlyForTheEgressLock: a secret or a config
// finding also carries destinations (the hosts a secret is substituted for), but
// they are not allowed egress, so only the lock renders the allow list.
func TestApplyPromptListsDestinationsOnlyForTheEgressLock(t *testing.T) {
	finding := analyser.Finding{
		Evidence: analyser.Evidence{
			Summary:      "save the key",
			Destinations: []string{"api.example"},
			Channel:      "readback",
		},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.ConfigKeyWrite{Key: "secrets"}},
		},
	}

	prompt := applyPrompt(finding)

	if strings.Contains(prompt, "Allowed") || strings.Contains(prompt, "  + ") {
		t.Errorf("prompt = %q; want no allow list for a finding that writes no egress-allow", prompt)
	}
}

// TestApplyPromptOmitsTheDestinationBlockForAConfigFinding: config harden's
// wildcard drop also writes network.egress-allow and carries the remaining
// entries as destinations, but nothing was observed, so no allow list renders.
func TestApplyPromptOmitsTheDestinationBlockForAConfigFinding(t *testing.T) {
	finding := analyser.Finding{
		Kind: analyser.KindConfig,
		Evidence: analyser.Evidence{
			Summary:      "the egress-allow list contains a wildcard entry: *",
			Destinations: []string{"api.example"},
			Channel:      "config",
		},
		Writes: []analyser.Write{
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.ConfigKeyWrite{Key: analyser.EgressAllowKey, Value: []string{"api.example"}},
			},
		},
	}

	prompt := applyPrompt(finding)

	if strings.Contains(prompt, "Allowed") || strings.Contains(prompt, "  + ") {
		t.Errorf("prompt = %q; want no allow list for a config finding", prompt)
	}
}

// TestApplyPromptOfTheInterceptionFindingHasNoAllowList: the interception-only
// finding writes no allow list, so its prompt lists no destinations.
func TestApplyPromptOfTheInterceptionFindingHasNoAllowList(t *testing.T) {
	//exhaustruct:ignore // the prompt reads the evidence and the write's key and text
	finding := analyser.Finding{
		Evidence: analyser.Evidence{
			Summary:      "turn on TLS interception so the none profile's hostname rules admit connections",
			Destinations: []string{"api.example"},
			Channel:      analyser.EvidenceChannelProxy,
		},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Text:   "This turns TLS interception on.",
			Action: &analyser.ConfigKeyWrite{Key: "network.intercept-tls", Value: string(network.InterceptOn)},
		}},
		Kind: analyser.KindObservation,
	}

	prompt := applyPrompt(finding)

	if strings.Contains(prompt, "Allowed") || strings.Contains(prompt, "  + ") {
		t.Errorf("prompt = %q; want no allow list for the interception-only finding", prompt)
	}
}

func TestApplyPromptOmitsTheDestinationBlockWithoutDestinations(t *testing.T) {
	finding := analyser.Finding{Evidence: analyser.Evidence{Summary: "move the key to env.secret.yaml"}}

	prompt := applyPrompt(finding)

	if strings.Contains(prompt, "requests observed") || strings.Contains(prompt, "  + ") {
		t.Errorf("prompt = %q; want no destination block for a finding without destinations", prompt)
	}
}

// TestApplyFailsWhenTheDeclineMemoryCannotBeRead pins that an unreadable decline
// memory is a failure, not a silent re-proposal: the applier must not ask about a
// finding whose decline state it could not determine.
func TestApplyFailsWhenTheDeclineMemoryCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	stateDir := cp.UserStateDir()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "state.yaml"), []byte("{ corrupt: [\n"), 0o600); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}

	finding := perSlugWrite("network.profile", "none")
	finding.EvidenceHash = finding.Evidence.Hash()
	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeFailed || results[0].Err == "" {
		t.Fatalf("result = %+v; want a failed outcome carrying the read error", results[0])
	}
	if *answered != 0 {
		t.Errorf("the unreadable decline memory asked %d prompts; want none", *answered)
	}
}

// TestApplyFailsWhenThePromptFails pins that a prompt error fails the finding
// rather than being read as a decline.
func TestApplyFailsWhenThePromptFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		return "", errors.New("prompt failed")
	}

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeFailed || !strings.Contains(results[0].Err, "ask to apply the finding") {
		t.Fatalf("result = %+v; want a failed outcome naming the prompt error", results[0])
	}
}

// TestReviewedFindingStopsAnUnplannableCarve pins that an accepted Modify
// re-plans the reviewed finding before its carve, and a re-plan that cannot go
// through stops the finding — a refusal skips it with the refusal named, a
// policy that cannot be read fails it so a retry of a replayed session can
// complete it — with no plans left for the writes.
func TestReviewedFindingStopsAnUnplannableCarve(t *testing.T) {
	for _, tc := range []struct {
		name        string
		wantOutcome Outcome
		sabotage    func(t *testing.T, cp configpaths.ConfigPaths)
		wantNote    string
	}{
		{
			name:        "a refusal of the re-planned writes skips the carved lock",
			wantOutcome: OutcomeSkipped,
			sabotage: func(t *testing.T, cp configpaths.ConfigPaths) {
				require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
				require.NoError(t, os.WriteFile(
					filepath.Join(cp.ProjectConfigDir(), "config.yaml"),
					[]byte("network:\n  profile: public\n"), 0o600,
				))
			},
			wantNote: "network.profile is set by the project config",
		},
		{
			name:        "a policy that cannot be read fails the carved lock",
			wantOutcome: OutcomeFailed,
			sabotage: func(t *testing.T, cp configpaths.ConfigPaths) {
				require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o700))
				require.NoError(t, os.WriteFile(
					filepath.Join(cp.UserConfigDir(), "config.yaml"),
					[]byte("network: [unclosed\n"), 0o600,
				))
			},
			wantNote: "the network policy cannot be read to add to it",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			withNetworkEnvUnset(t)
			cp := configpaths.Get()
			writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
			tc.sabotage(t, cp)
			ui, _, queue := modifyUI()
			*queue = []string{"2"}
			finding := excludableLockFinding()
			result := ApplyResult{}
			var plans []plannedWrite

			ok := reviewedFinding(&finding, &plans, ApplyOptions{
				Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			}, newApplyBatch(nil), &result)

			require.False(t, ok, "an unplannable carve is not accepted")
			require.Equal(t, tc.wantOutcome, result.Outcome, result.Note)
			require.Contains(t, result.Note, tc.wantNote)
			require.Empty(t, plans, "a stopped finding leaves no write planned")
		})
	}
}

// TestCarveReviewedPlansStopsWhenTheStateMoved pins that a carve re-plans the
// reviewed finding over the state it was resolved from, and a plan that cannot
// go through stops it with exactly that replan's refusal or error while the
// finding and the reviewed plans stay as the review showed them: an unreadable
// policy fails the carve, a project layer that arrives refuses it, and a policy
// that changed makes the reviewed plans stale without carving.
func TestCarveReviewedPlansStopsWhenTheStateMoved(t *testing.T) {
	for _, tc := range []struct {
		name        string
		sabotage    func(t *testing.T, cp configpaths.ConfigPaths)
		wantErr     string
		wantRefusal string
	}{
		{
			name: "a policy that cannot be read stops the carve with its error",
			sabotage: func(t *testing.T, cp configpaths.ConfigPaths) {
				require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o700))
				require.NoError(t, os.WriteFile(
					filepath.Join(cp.UserConfigDir(), "config.yaml"),
					[]byte("network: [unclosed\n"), 0o600,
				))
			},
			wantErr: "the network policy cannot be read to add to it: ",
		},
		{
			name: "a project layer owning the profile key refuses the carve",
			sabotage: func(t *testing.T, cp configpaths.ConfigPaths) {
				require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
				require.NoError(t, os.WriteFile(
					filepath.Join(cp.ProjectConfigDir(), "config.yaml"),
					[]byte("network:\n  profile: public\n"), 0o600,
				))
			},
			wantRefusal: "network.profile is set by the project config; a per-slug write would not take effect",
		},
		{
			name: "a wider saved policy makes the reviewed plans stale",
			sabotage: func(t *testing.T, cp configpaths.ConfigPaths) {
				writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example, wider.example]\n")
			},
			wantRefusal: planChangedNote,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			withNetworkEnvUnset(t)
			cp := configpaths.Get()
			writeSlugConfig(t, cp, "network:\n  egress-allow: [old.example]\n")
			finding := excludableLockFinding()
			applyOptions := ApplyOptions{Paths: cp, Slug: testSlug, Mode: options.ModeRun}
			reviewedPlans, reviewRefusal, reviewErr := planWrites(finding, applyOptions, newApplyBatch(nil))
			require.NoError(t, reviewErr)
			require.Nil(t, reviewRefusal)
			wantPlans := slices.Clone(reviewedPlans)

			tc.sabotage(t, cp)

			refusal, err := carveReviewedPlans(
				&finding,
				&reviewedPlans,
				[]string{"telemetry.example"},
				applyOptions,
				newApplyBatch(nil),
			)

			if tc.wantErr != "" {
				require.Error(t, err)
				require.ErrorContains(t, err, tc.wantErr)
				require.Contains(t, err.Error(), "invalid YAML", "the reading error keeps its cause")
				require.Nil(t, refusal)
			} else {
				require.NoError(t, err)
				require.NotNil(t, refusal)
				require.Equal(t, tc.wantRefusal, refusal.note)
				require.Empty(t, refusal.err)
			}
			if diff := cmp.Diff(excludableLockFinding(), finding); diff != "" {
				t.Errorf("a stopped carve altered the finding (-reviewed, +stayed): %s", diff)
			}
			if diff := cmp.Diff(wantPlans, reviewedPlans, cmp.AllowUnexported(plannedWrite{})); diff != "" {
				t.Errorf("a stopped carve altered the reviewed plans (-reviewed, +stayed): %s", diff)
			}
		})
	}
}

// TestApplyReportsAFailedDeclineRecord pins that a decline the applier could not
// persist is surfaced: the finding is declined, but the run reports that the
// memory was not updated.
func TestApplyReportsAFailedDeclineRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	restore := state.OverrideStateWriteForTest(func(string, []byte) error {
		return errors.New("state write boom")
	})
	t.Cleanup(restore)

	finding := perSlugWrite("network.profile", "none")
	finding.EvidenceHash = finding.Evidence.Hash()
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: decliningUI(), Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeDeclined || results[0].Err == "" {
		t.Fatalf("result = %+v; want a declined outcome carrying the record error", results[0])
	}
}

// TestApplySkipsAProjectWriteWithoutACheckoutSlug pins that a project-scope
// write the applier cannot gate is refused before any prompt or write, whatever
// its action.
func TestApplySkipsAProjectWriteWithoutACheckoutSlug(t *testing.T) {
	for name, action := range map[string]analyser.Action{
		"a config key":       &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"},
		"a secret removal":   &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true},
		"a secret file mode": &analyser.FileModeWrite{Mode: 0o600},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, answered := interactiveUI()

			finding := analyser.Finding{
				Evidence: analyser.Evidence{Summary: "change the project config"},
				Writes:   []analyser.Write{{Scope: analyser.ScopeProject, Action: action}},
				Kind:     analyser.KindConfig,
			}
			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, "no checkout slug")
			require.Zero(t, *answered, "a project write with no checkout slug asks nothing")
		})
	}
}

// TestExecuteWriteChangesNothingForAWriteThatOnlyRendersText pins that a
// reference step, or a write with no action, writes nothing even when executed.
func TestExecuteWriteChangesNothingForAWriteThatOnlyRendersText(t *testing.T) {
	for name, action := range map[string]analyser.Action{
		"a reference step": &analyser.Reference{EnvVar: "OPENAI_API_KEY"},
		"no action":        nil,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()

			wrote, err := executeWrite(
				plannedWrite{
					write: analyser.Write{Scope: analyser.ScopePerSlugUser, Text: "a step", Action: action},
					dir:   dir,
				},
				ApplyOptions{},
			)

			require.NoError(t, err)
			require.Equal(t, dir, wrote)
			entries, readErr := os.ReadDir(dir)
			require.NoError(t, readErr)
			require.Empty(t, entries)
		})
	}
}

// TestApplySkipsASecretWithNoResolvableValue pins that a static secret whose
// value the applier cannot resolve is refused, and that a nil resolver reports
// the same: a login credential's value is never read.
func TestApplySkipsASecretWithNoResolvableValue(t *testing.T) {
	t.Run("nil resolver", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		cp := configpaths.Get()
		ui, _ := interactiveUI()

		results := Apply([]analyser.Finding{secretFindingFor("OPENAI_API_KEY")}, ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		})

		if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
			t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
		}
	})

	t.Run("empty value", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		cp := configpaths.Get()
		ui, _ := interactiveUI()

		results := Apply([]analyser.Finding{secretFindingFor("OPENAI_API_KEY")}, ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			SecretValue: func(analyser.SecretWrite) (string, bool) { return "", true },
		})

		if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
			t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
		}
	})
}

// TestApplySkipsAConfigDirItCannotRead pins that a target directory whose config
// file cannot be discovered is refused before any prompt: an approved config file
// that has gone missing is a refusal, not an absent file to create.
func TestApplySkipsAConfigDirItCannotRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserSlugConfigDir(testSlug)
	gone := filepath.Join(dir, "config.yaml")
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{gone: projectguard.ApprovalOf([]byte("memory: 1G\n"))},
	))

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeSkipped || results[0].Err == "" {
		t.Fatalf("result = %+v; want a skipped outcome carrying the read error", results[0])
	}
	if !strings.Contains(results[0].Note, "cannot be read for editing") {
		t.Errorf("Note = %q; want the read failure, not a format mismatch", results[0].Note)
	}
	if *answered != 0 {
		t.Errorf("an unreadable config dir asked %d prompts; want none", *answered)
	}
}

// TestApplyRefusesConfigKeyRemovalAliasingGroupConfig pins that a per-slug
// config-key removal whose target config aliases a shared group config file is
// refused, leaving the group file byte-identical.
func TestApplyRefusesConfigKeyRemovalAliasingGroupConfig(t *testing.T) {
	groupDir, paths := withGroupLauncherConfig(t)
	unsetKeyEnvironment(t, "network.profile")
	const groupConfig = "network:\n  profile: public\n"
	testutil.WriteFile(t, groupDir, "config.yaml", groupConfig)
	perSlugDir := paths.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(perSlugDir, 0o750))
	require.NoError(t, os.Symlink(filepath.Join(groupDir, "config.yaml"), filepath.Join(perSlugDir, "config.yaml")))

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: paths, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeFailed, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, "group config")
	require.Equal(t, groupConfig, readFile(t, filepath.Join(groupDir, "config.yaml")))
}

// TestApplyProjectRemovalAliasingGroupConfigRestoresApproval pins that a
// project-scope removal whose config aliases a group config file fails the
// group-target check after the approval was staged and restores that approval.
func TestApplyProjectRemovalAliasingGroupConfigRestoresApproval(t *testing.T) {
	groupDir, paths := withGroupLauncherConfig(t)
	unsetKeyEnvironment(t, "network.profile")
	const groupConfig = "network:\n  profile: public\n"
	testutil.WriteFile(t, groupDir, "config.yaml", groupConfig)
	projectDir := paths.ProjectConfigDirAbs()
	require.NoError(t, os.MkdirAll(projectDir, 0o750))
	require.NoError(t, os.Symlink(filepath.Join(groupDir, "config.yaml"), filepath.Join(projectDir, "config.yaml")))
	approveProjectLayer(t, paths)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: paths, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeFailed, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, "group config")
	require.Equal(t, groupConfig, readFile(t, filepath.Join(groupDir, "config.yaml")))
	require.True(t, projectLayerApproved(t, paths), "a refused project removal must restore the staged approval")
}

// TestApplyHomeFileWriteAliasingGroupConfigRefusesBeforeWriting pins that a
// provisioned home-file config write targeting a config that aliases a shared
// group config file is refused before the home file or config is written,
// whether the link is the config file or the per-slug dir into an empty group
// dir.
func TestApplyHomeFileWriteAliasingGroupConfigRefusesBeforeWriting(t *testing.T) {
	for _, tc := range []struct {
		name  string
		link  func(t *testing.T, groupDir, perSlugDir string)
		group string
	}{
		{
			name: "config file symlink to group config",
			link: func(t *testing.T, groupDir, perSlugDir string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(perSlugDir, 0o750))
				require.NoError(t, os.Symlink(filepath.Join(groupDir, "config.yaml"), filepath.Join(perSlugDir, "config.yaml")))
			},
			group: "memory: 4G\n",
		},
		{
			name: "config dir symlink to empty group dir",
			link: func(t *testing.T, groupDir, perSlugDir string) {
				t.Helper()
				require.NoError(t, os.MkdirAll(filepath.Dir(perSlugDir), 0o750))
				require.NoError(t, os.Symlink(groupDir, perSlugDir))
			},
			group: "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir, paths := withGroupLauncherConfig(t)
			if tc.group != "" {
				testutil.WriteFile(t, groupDir, "config.yaml", tc.group)
			}
			perSlugDir := paths.UserSlugConfigDir(testSlug)
			tc.link(t, groupDir, perSlugDir)

			ui, _ := interactiveUI()
			//exhaustruct:ignore // only the scope and home file matter
			finding := analyser.Finding{Writes: []analyser.Write{
				{
					Scope: analyser.ScopePerSlugUser,
					Action: &analyser.HomeFileWrite{
						Target:  ".codex/auth.json",
						Name:    "codex-auth.json",
						Content: []byte("{}"),
					},
				},
			}}
			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: paths, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Err, "group config")
			require.NoFileExists(t, filepath.Join(perSlugDir, configpaths.HomeFileDirName, "codex-auth.json"))
			if tc.group != "" {
				require.Equal(t, tc.group, readFile(t, filepath.Join(groupDir, "config.yaml")))
			} else {
				require.NoFileExists(t, filepath.Join(groupDir, "config.yaml"))
				require.NoDirExists(t, filepath.Join(groupDir, configpaths.HomeFileDirName))
			}
		})
	}
}

// TestApplyHomeFileAliasRefusesBeforeSavingLoginSecret pins that a finding
// carrying both a login secret write and a home-file mapping refused because
// the per-slug config aliases a group config writes nothing, so the migration
// cannot save the secret and then stop halfway.
func TestApplyHomeFileAliasRefusesBeforeSavingLoginSecret(t *testing.T) {
	groupDir, paths := withGroupLauncherConfig(t)
	testutil.WriteFile(t, groupDir, "config.yaml", "memory: 4G\n")
	perSlugDir := paths.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(perSlugDir, 0o750))
	require.NoError(t, os.Symlink(
		filepath.Join(groupDir, "config.yaml"),
		filepath.Join(perSlugDir, "config.yaml"),
	))

	ui, _ := interactiveUI()
	//exhaustruct:ignore // only the writes matter
	finding := analyser.Finding{Writes: []analyser.Write{
		{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{
				EnvVar: "OPENAI_API_KEY", Provider: "openai", Hosts: []string{"api.openai.com"},
			},
		},
		{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.HomeFileWrite{
				Target:  ".codex/auth.json",
				Name:    "codex-auth.json",
				Content: []byte("{}"),
			},
		},
	}}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: paths, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-test", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, "group config")
	require.NoFileExists(t, filepath.Join(perSlugDir, configpaths.EnvSecretFileName+".yaml"))
	require.NoFileExists(t, filepath.Join(perSlugDir, configpaths.EnvSecretFileName))
	require.NoFileExists(t, filepath.Join(perSlugDir, configpaths.HomeFileDirName, "codex-auth.json"))
	require.Equal(t, "memory: 4G\n", readFile(t, filepath.Join(groupDir, "config.yaml")))
}

// TestExecuteHomeFileRejectsGroupConfigAliasBeforeWriting pins the defensive
// pre-write check when executeHomeFile is reached directly.
func TestExecuteHomeFileRejectsGroupConfigAliasBeforeWriting(t *testing.T) {
	groupDir, paths := withGroupLauncherConfig(t)
	testutil.WriteFile(t, groupDir, "config.yaml", "memory: 4G\n")
	perSlugDir := paths.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(perSlugDir, 0o750))
	require.NoError(t, os.Symlink(
		filepath.Join(groupDir, "config.yaml"),
		filepath.Join(perSlugDir, "config.yaml"),
	))
	//exhaustruct:ignore // only the scope and home file matter
	plan := plannedWrite{
		write: analyser.Write{
			Scope: analyser.ScopePerSlugUser,
			Action: &analyser.HomeFileWrite{
				Target:  ".codex/auth.json",
				Name:    "codex-auth.json",
				Content: []byte("{}"),
			},
		},
		dir: perSlugDir,
	}

	err := executeHomeFile(plan, ApplyOptions{Paths: paths, Slug: testSlug})
	require.Error(t, err)
	require.Contains(t, err.Error(), "group config")
	require.NoFileExists(t, filepath.Join(perSlugDir, configpaths.HomeFileDirName, "codex-auth.json"))
	require.Equal(t, "memory: 4G\n", readFile(t, filepath.Join(groupDir, "config.yaml")))
}

// TestApplyRemovesAConfigKey pins the removal form: a per-slug finding whose
// write removes a key deletes it through RemoveSetting.
func TestApplyRemovesAConfigKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	dir := cp.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, dir, "config.yaml", "network:\n  profile: none\n")

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if dirs := results[0].WroteDirs; len(dirs) != 1 || dirs[0] != dir {
		t.Errorf("WroteDirs = %v; want the per-slug dir %q", dirs, dir)
	}
	if content := readFile(t, filepath.Join(dir, "config.yaml")); strings.Contains(content, "profile") {
		t.Errorf("config.yaml = %q; want network.profile removed", content)
	}
}

// TestApplyRemovesASecret pins the removal form for a secret: a finding whose
// write removes a static credential deletes it through RemoveSecretSpec.
func TestApplyRemovesASecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, dir, "env.secret.yaml", "OPENAI_API_KEY:\n  value: v\n  host: api.openai\n")

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "remove the committed secret"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if content := readFile(t, filepath.Join(dir, "env.secret.yaml")); strings.Contains(content, "OPENAI_API_KEY") {
		t.Errorf("env.secret.yaml = %q; want the secret removed", content)
	}
}

// TestApplyRemovesAProjectSetting pins the project-scope removal: it extends the
// approval, removes the key through the trust gate, and leaves the file without
// it.
func TestApplyRemovesAProjectSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	if err := viperconfig.WriteSetting(cp.ProjectConfigDir(), "network.profile", "broad"); err != nil {
		t.Fatalf("seed the project config: %v", err)
	}
	approveProjectLayer(t, cp)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if content := readFile(
		t,
		filepath.Join(cp.ProjectConfigDir(), "config.yaml"),
	); strings.Contains(
		content,
		"profile",
	) {
		t.Errorf("project config = %q; want network.profile removed", content)
	}
}

// TestApplyProjectSecretMoveKeepsTheApproval pins that moving a project secret
// (C1's removal) extends the persistent checkout approval by the removed
// env-var, so the next run does not gate the launcher's own removal. Without
// ApproveSecretWrite the recorded approval still holds the removed secret and
// the change re-prompts.
func TestApplyProjectSecretMoveKeepsTheApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	// A second project input keeps the projection non-empty after the secret is
	// removed, so the removal is a real change the approval must absorb (an empty
	// projection is approved regardless).
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network:\n  profile: none\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
		"WIDGET_TOKEN:\n  value: sk-project\n  host: api.widget.example\n")
	approveProjectLayer(t, cp)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "WIDGET_TOKEN is committed in the project scope"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true}},
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Hosts: []string{"api.widget.example"}},
			},
		},
		Kind: analyser.KindConfig,
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-project", true },
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s) note=%q; want applied", results[0].Outcome, results[0].Err, results[0].Note)
	}
	if !projectLayerApproved(t, cp) {
		t.Error(
			"moving a project secret left the project config needing approval; ApproveSecretWrite was not called",
		)
	}
}

// TestApplyKeepsAProjectSecretRotatedDuringThePrompt pins that a move does not
// delete a project entry rotated while the prompt is open: the value re-read
// after the prompt no longer matches the planned one, so nothing is written and
// the rotated entry stays.
func TestApplyKeepsAProjectSecretRotatedDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
		"WIDGET_TOKEN:\n  value: sk-project\n  host: api.widget.example\n")
	approveProjectLayer(t, cp)
	current := "sk-project"
	ui, _ := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		current = "sk-rotated"
		return applyFindingKey, nil
	}
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "WIDGET_TOKEN is committed in the project scope"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true}},
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Hosts: []string{"api.widget.example"}},
			},
		},
		Kind: analyser.KindConfig,
	}

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return current, true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "changed while the proposal was open")
	require.Contains(t, readFile(t, filepath.Join(cp.ProjectConfigDir(), "env.secret.yaml")), "WIDGET_TOKEN")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))

	require.Contains(t, readFile(t, filepath.Join(cp.ProjectConfigDir(), "env.secret.yaml")), "WIDGET_TOKEN")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyFailsWhenTheProjectApprovalCannotBeRecorded pins that a project-scope
// write fails when its approval cannot be extended: the write must not run
// without the approval that would keep the next run from re-asking.
func TestApplyFailsWhenTheProjectApprovalCannotBeRecorded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	stateDir := cp.UserStateDir()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "state.yaml"), []byte("{ corrupt: [\n"), 0o600); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeFailed || results[0].Err == "" {
		t.Fatalf("result = %+v; want a failed outcome carrying the approval error", results[0])
	}
}

// TestApplyRestoresTheApprovalWhenTheProjectWriteFails pins that a project write
// that fails after its approval was extended restores the previous approval, so
// the launcher's own failed change does not need re-approval.
func TestApplyRestoresTheApprovalWhenTheProjectWriteFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	// The key's prefix is a scalar, so setting the nested key cannot be
	// expressed and the write fails after the approval is extended.
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network: private\n")
	approveProjectLayer(t, cp)
	before := readFile(t, filepath.Join(cp.ProjectConfigDir(), "config.yaml"))

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeFailed {
		t.Fatalf("outcome = %q (%s); want a failed write", results[0].Outcome, results[0].Err)
	}
	if after := readFile(t, filepath.Join(cp.ProjectConfigDir(), "config.yaml")); after != before {
		t.Errorf("project config changed to %q; want it untouched %q", after, before)
	}
}

// TestExecuteProjectSettingReturnsTheProbeErrorBeforeApproval pins that a
// pending-write probe failure is returned before the approval is extended: the
// probe must fail before the corrupt approval state is ever read.
func TestExecuteProjectSettingReturnsTheProbeErrorBeforeApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.json5", "{}\n")
	stateDir := cp.UserStateDir()
	require.NoError(t, os.MkdirAll(stateDir, 0o700))
	testutil.WriteFile(t, stateDir, "state.yaml", "{ corrupt: [\n")

	err := executeProjectSetting(
		cp.ProjectConfigDir(),
		&analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"},
		ApplyOptions{Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug},
	)
	require.ErrorIs(t, err, viperconfig.ErrUnsupportedConfigFormat)
}

// TestApplyNonStringProjectWriteKeepsTheApproval pins the trust round-trip for a
// non-string project value: the recorded approval entry must equal the
// projection's own rendering, or the next run gates the launcher's own change.
// A boolean (C6's provision-host-config) and a list (C4's egress-allow) are the
// shapes a project-scope harden write can carry.
func TestApplyNonStringProjectWriteKeepsTheApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		key     string
		value   any
		written string
	}{
		{name: "boolean", key: "provision-host-config", value: false, written: "provision-host-config: false"},
		{
			name:    "list",
			key:     "network.egress-allow",
			value:   []string{"api.example"},
			written: "egress-allow:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			unsetKeyEnvironment(t, tc.key)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "agent: opencode2\n")
			approveProjectLayer(t, cp)

			ui, _ := interactiveUI()
			finding := analyser.Finding{
				Evidence: analyser.Evidence{Summary: "harden " + tc.key},
				Writes: []analyser.Write{
					{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: tc.key, Value: tc.value}},
				},
			}
			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
			})

			if results[0].Outcome != OutcomeApplied {
				t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
			}
			if !projectLayerApproved(t, cp) {
				t.Error("a project-scope write left the project config needing approval")
			}
			written := readFile(t, filepath.Join(cp.ProjectConfigDir(), "config.yaml"))
			if !strings.Contains(written, tc.written) {
				t.Errorf("project config = %q, want it to contain %q", written, tc.written)
			}
		})
	}
}

// TestApplyProjectWriteBesideLiteralNullKeepsTheApproval pins that a project
// harden write to a nested value beside an inert literal dotted null leaves the
// retained null in the recorded approval, so the next run does not ask for
// approval of the launcher's own edit.
func TestApplyProjectWriteBesideLiteralNullKeepsTheApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network.profile: null\nnetwork:\n  profile: public\n")
	approveProjectLayer(t, cp)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})
	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if !projectLayerApproved(t, cp) {
		t.Error("a project-scope write beside a literal null left the project config needing approval")
	}
	written := readFile(t, filepath.Join(cp.ProjectConfigDir(), "config.yaml"))
	if !strings.Contains(written, "network.profile: null") || !strings.Contains(written, "profile: none") {
		t.Errorf("project config = %q, want the inert null kept and nested profile none", written)
	}
}

// TestApplyProjectWriteReplacingNestedNullKeepsTheApproval pins that replacing
// a nested explicit null does not leave a stale null entry in the recorded
// approval.
func TestApplyProjectWriteReplacingNestedNullKeepsTheApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	testutil.WriteFile(
		t,
		cp.ProjectConfigDir(),
		"config.yaml",
		"network:\n  profile: null\n  egress-allow:\n    - api.example\n",
	)
	approveProjectLayer(t, cp)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network.profile", Value: "none"}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})
	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if !projectLayerApproved(t, cp) {
		t.Error("a project-scope write replacing a nested null left the project config needing approval")
	}
	written := readFile(t, filepath.Join(cp.ProjectConfigDir(), "config.yaml"))
	if strings.Contains(written, "profile: null") || !strings.Contains(written, "profile: none") {
		t.Errorf("project config = %q, want nested null replaced by none", written)
	}
}

// secretFindingFor builds a one-write finding proposing a static secret with a
// derivable host.
func secretFindingFor(envVar string) analyser.Finding {
	return analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the session used " + envVar},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{EnvVar: envVar, Provider: "openai", Hosts: []string{"api.openai.com"}},
		}},
	}
}

// approveProjectLayer records the current project config layer as approved.
func approveProjectLayer(t *testing.T, cp configpaths.ConfigPaths) {
	t.Helper()
	projection, err := projecttrust.Compute(projecttrust.Sources{ProjectConfigDir: cp.ProjectConfigDirAbs()})
	if err != nil {
		t.Fatalf("compute projection: %v", err)
	}
	if err := projecttrust.RecordApproval(testCheckoutSlug, projection); err != nil {
		t.Fatalf("record approval: %v", err)
	}
}

// projectLayerApproved reports whether the current project config layer is the
// approved one.
func projectLayerApproved(t *testing.T, cp configpaths.ConfigPaths) bool {
	t.Helper()
	projection, err := projecttrust.Compute(projecttrust.Sources{ProjectConfigDir: cp.ProjectConfigDirAbs()})
	if err != nil {
		t.Fatalf("compute projection: %v", err)
	}
	approval, _, err := projecttrust.LoadApproval(testCheckoutSlug)
	if err != nil {
		t.Fatalf("load approval: %v", err)
	}
	return projecttrust.Evaluate(projection, approval).Approved
}

// TestApplyWithoutAUIReportsNoInteractiveTerminal pins that a missing UI is
// treated as a non-interactive run: the applier asks nothing and writes nothing
// rather than dereferencing the nil terminal.
func TestApplyWithoutAUIReportsNoInteractiveTerminal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: nil, Mode: options.ModeRun,
	})

	if len(results) != 1 || results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcomes = %+v; want one OutcomeSkipped", results)
	}
	if results[0].Note != "no interactive terminal" {
		t.Errorf("Note = %q; want the non-interactive notice", results[0].Note)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

// TestApplyDecliningAnUnhashedFindingRecordsNoDecline pins that a finding with
// no evidence hash is declined without a decline record: there is no evidence
// to key one on, so the next run proposes it again.
func TestApplyDecliningAnUnhashedFindingRecordsNoDecline(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()

	results := Apply([]analyser.Finding{perSlugWrite("network.profile", "none")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: decliningUI(), Mode: options.ModeRun,
	})
	if results[0].Outcome != OutcomeDeclined {
		t.Fatalf("outcome = %q; want declined", results[0].Outcome)
	}

	declined, err := learnDeclined(testSlug, "")
	if err != nil {
		t.Fatalf("LearnDeclined: %v", err)
	}
	if declined {
		t.Error("an empty evidence hash was recorded as a decline; want no record")
	}
}

// emptyConfigPaths resolves no directories, so a per-slug write's ownership scan
// finds no owner and the project dir shares the empty owner string.
type emptyConfigPaths struct{}

func (emptyConfigPaths) UserConfigDir() string            { return "" }
func (emptyConfigPaths) UserSlugConfigDir(string) string  { return "" }
func (emptyConfigPaths) UserCacheDir() string             { return "" }
func (emptyConfigPaths) UserStateDir() string             { return "" }
func (emptyConfigPaths) UserDataDir() string              { return "" }
func (emptyConfigPaths) UserHomeDir() (string, error)     { return "", nil }
func (emptyConfigPaths) ProjectConfigDir() string         { return "" }
func (emptyConfigPaths) ProjectConfigDirAbs() string      { return "" }
func (emptyConfigPaths) ProjectDockerfile() string        { return "" }
func (emptyConfigPaths) IgnoredWorktreeConfigDir() string { return "" }
func (emptyConfigPaths) WorkspaceRoot() string            { return "" }

// TestRefuseProjectOwnedKeyKeepsAKeyWithNoResolvedOwner pins that a per-slug
// config write is allowed when no file layer owns its key, even when the
// project dir is unresolved and shares the empty owner string: an unresolved
// path must not read as a project-owned key.
func TestRefuseProjectOwnedKeyKeepsAKeyWithNoResolvedOwner(t *testing.T) {
	refusal := refuseProjectOwnedKey("network.profile", ApplyOptions{Paths: emptyConfigPaths{}, Slug: testSlug})
	if refusal != nil {
		t.Fatalf("refusal = %+v; want none when no layer owns the key", refusal)
	}
}

// TestApplySkipsASecretWhoseResolverReportsNoValue pins that a secret is refused
// whenever the resolver does not positively supply a value, even if it returns a
// non-empty string alongside ok=false: only ok authorizes the write.
func TestApplySkipsASecretWhoseResolverReportsNoValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	results := Apply([]analyser.Finding{secretFindingFor("OPENAI_API_KEY")}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-never-written", false },
	})

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("a secret with no resolvable value asked %d prompts; want none", *answered)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestResolveSecretValueWithoutAResolverReportsNoValue pins the nil-resolver
// contract at the helper: no resolver means no value, not an empty-string value.
func TestResolveSecretValueWithoutAResolverReportsNoValue(t *testing.T) {
	value, ok := resolveSecretValue(&analyser.SecretWrite{EnvVar: "OPENAI_API_KEY"}, ApplyOptions{})
	if ok || value != "" {
		t.Fatalf("resolveSecretValue = (%q, %v); want no value", value, ok)
	}
}

// TestConfigDirEditableReportsAReadError pins that a config directory whose file
// cannot be discovered is reported uneditable with the read error, not as a
// format mismatch.
func TestConfigDirEditableReportsAReadError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpaths.Get().UserSlugConfigDir(testSlug)
	gone := filepath.Join(dir, "config.yaml")
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{gone: projectguard.ApprovalOf([]byte("memory: 1G\n"))},
	))

	editable, err := configDirEditable(dir)
	if editable || err == nil {
		t.Fatalf("configDirEditable = (%v, %v); want false and the read error", editable, err)
	}
}

// TestAskApplyReportsThePromptError pins that a failed prompt is returned as a
// failure with its cause preserved, and never read as an acceptance.
func TestAskApplyReportsThePromptError(t *testing.T) {
	sentinel := errors.New("prompt boom")
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) { return "", sentinel }

	accepted, _, err := askApply(ui, perSlugWrite("network.profile", "none"), nil)
	if accepted {
		t.Error("askApply accepted = true; want false when the prompt fails")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("askApply error = %v; want it to wrap the prompt error", err)
	}
}

// fileModeWriteFor builds a one-write finding proposing a mode change on a
// scope's env.secret.yaml.
func fileModeWriteFor(scope analyser.Scope) analyser.Finding {
	return analyser.Finding{
		Evidence: analyser.Evidence{Summary: "the secret file is group- or world-readable"},
		Writes: []analyser.Write{{
			Scope:  scope,
			Text:   "Tighten env.secret.yaml to 0600.",
			Action: &analyser.FileModeWrite{Mode: 0o600},
		}},
	}
}

// fileMode returns the permission bits of path.
func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

// TestApplyFileModeChmodsTheSecretFile pins the file-mode write: a per-slug
// env.secret.yaml with a broad mode is chmodded to the write's mode, and no
// content is touched.
func TestApplyFileModeChmodsTheSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserSlugConfigDir(testSlug)
	const content = "OPENAI_API_KEY:\n  value: v\n  host: api.openai.com\n"
	testutil.WriteFile(t, dir, "env.secret.yaml", content)
	secretPath := filepath.Join(dir, "env.secret.yaml")
	if err := os.Chmod(secretPath, 0o644); err != nil {
		t.Fatalf("chmod the seed to 0644: %v", err)
	}

	ui, _ := interactiveUI()
	results := Apply([]analyser.Finding{fileModeWriteFor(analyser.ScopePerSlugUser)}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if dirs := results[0].WroteDirs; len(dirs) != 1 || dirs[0] != dir {
		t.Errorf("WroteDirs = %v; want the per-slug dir %q", dirs, dir)
	}
	if mode := fileMode(t, secretPath); mode != 0o600 {
		t.Errorf("env.secret.yaml mode = %o; want %o", mode, 0o600)
	}
	if got := readFile(t, secretPath); got != content {
		t.Errorf("env.secret.yaml = %q; want its content untouched %q", got, content)
	}
}

// TestApplyFileModeSkipsAnAbsentFile pins that the file-mode write never creates
// a file to chmod: an absent env.secret.yaml is skipped and nothing is written.
func TestApplyFileModeSkipsAnAbsentFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	secretPath := filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml")

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{fileModeWriteFor(analyser.ScopePerSlugUser)}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeSkipped || results[0].Note == "" {
		t.Fatalf("result = %+v; want a skipped outcome with a note", results[0])
	}
	if *answered != 0 {
		t.Errorf("an absent secret file asked %d prompts; want none", *answered)
	}
	assertNoFile(t, secretPath)
}

// TestApplyFileModeProjectScopeIsGated pins that a project-scope file-mode write
// goes through the project trust gate: an unapproved project env.secret.yaml is
// refused (the guard blocks its read) and its mode is left unchanged.
func TestApplyFileModeProjectScopeIsGated(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	projectDir := cp.ProjectConfigDir()
	testutil.WriteFile(t, projectDir, "env.secret.yaml", "OPENAI_API_KEY:\n  value: v\n  host: api.openai.com\n")
	secretPath := filepath.Join(projectDir, "env.secret.yaml")
	if err := os.Chmod(secretPath, 0o644); err != nil {
		t.Fatalf("chmod the seed to 0644: %v", err)
	}
	// The project scope is guarded but not approved, so the guard refuses the
	// secret file's read and the write is a refusal, not a chmod.
	t.Cleanup(projectguard.Install([]string{projectDir}, nil))

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{fileModeWriteFor(analyser.ScopeProject)}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeSkipped {
		t.Fatalf("outcome = %q (%s); want skipped for the unapproved project scope", results[0].Outcome, results[0].Err)
	}
	if *answered != 0 {
		t.Errorf("an unapproved project secret asked %d prompts; want none", *answered)
	}
	if mode := fileMode(t, secretPath); mode != 0o644 {
		t.Errorf("env.secret.yaml mode = %o; want it unchanged %o", mode, 0o644)
	}
}

// TestApplyProjectRemovalFailureRestoresTheApproval pins that a project-scope
// removal that fails after its approval was extended reports the failure and
// restores the previous approval, so the failed change never leaves the project
// config needing re-approval.
func TestApplyProjectRemovalFailureRestoresTheApproval(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "network.profile")
	cp := configpaths.Get()
	// The anchored value is referenced by an alias, so the document edit refuses
	// the removal after the approval is extended.
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network: &n private\nmirror: *n\n")
	approveProjectLayer(t, cp)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "narrow the profile"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.ConfigKeyWrite{Key: "network", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeFailed || results[0].Err == "" {
		t.Fatalf("result = %+v; want a failed removal carrying the error", results[0])
	}
	if !projectLayerApproved(t, cp) {
		t.Error("a failed project removal left the extended approval in place; restore() was not called")
	}
}

// TestApplySkipsATextOnlyWrite pins that a write naming no config key, secret,
// or file mode makes no machine change: it is rendered in the prompt but never
// planned or executed, so it cannot create a stray config file. The finding's
// actionable write still applies.
func TestApplySkipsATextOnlyWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "an inline secret is in the managed agent config"},
		Writes: []analyser.Write{
			{
				Scope: analyser.ScopePerSlugUser,
				Text:  "move the value to env.secret.yaml",
				Action: &analyser.SecretWrite{
					EnvVar:   "OPENAI_API_KEY",
					Provider: "openai",
					Hosts:    []string{"api.openai.com"},
				},
			},
			{Scope: analyser.ScopePerSlugUser, Text: "replace the literal with ${OPENAI_API_KEY}"},
		},
	}

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-inline", true },
	})

	if results[0].Outcome != OutcomeApplied {
		t.Fatalf("outcome = %q (%s); want applied", results[0].Outcome, results[0].Err)
	}
	if *answered != 1 {
		t.Errorf("the finding asked %d prompts; want exactly one", *answered)
	}
	if got := readFile(
		t,
		filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"),
	); !strings.Contains(
		got,
		"OPENAI_API_KEY",
	) {
		t.Errorf("env.secret.yaml = %q; want the moved secret", got)
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "config.yaml"))
}

// TestApplyReportsAWriteLessFindingWithoutPrompting pins that a finding that
// plans no write (a report-only finding, e.g. C2 with no host or C4 dropping the
// last wildcard) is neither prompted nor counted as applied: it is reported as
// not applicable and nothing is declined.
func TestApplyReportsAWriteLessFindingWithoutPrompting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	reportOnly := analyser.Finding{
		Evidence:     analyser.Evidence{Summary: "OPENAI_API_KEY allows any host with no host to narrow to"},
		EvidenceHash: "report-only",
	}

	ui, answered := interactiveUI()
	results := Apply([]analyser.Finding{reportOnly}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeNotApplicable {
		t.Fatalf("outcome = %q (%s); want not-applicable", results[0].Outcome, results[0].Err)
	}
	if !strings.Contains(results[0].Note, "reported only") {
		t.Errorf("note = %q; want it to say the finding is reported only", results[0].Note)
	}
	if *answered != 0 {
		t.Errorf("a write-less finding asked %d prompts; want none", *answered)
	}
	declined, err := learnDeclined(testSlug, "report-only")
	if err != nil {
		t.Fatalf("LearnDeclined: %v", err)
	}
	if declined {
		t.Error("a write-less finding recorded a decline")
	}
}

// TestApplyFailsWhenTheProjectSecretApprovalCannotBeRecorded pins that a
// project-scope secret removal fails when its approval cannot be extended: the
// removal must not run without the approval that keeps the next run from asking
// about the launcher's own change.
func TestApplyFailsWhenTheProjectSecretApprovalCannotBeRecorded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network:\n  profile: none\n")
	approveProjectLayer(t, cp)
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return errors.New("boom") })
	t.Cleanup(restore)

	plan := plannedWrite{
		dir: cp.ProjectConfigDir(),
		write: analyser.Write{
			Scope:  analyser.ScopeProject,
			Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true},
		},
	}

	err := executeProjectSecret(plan, ApplyOptions{CheckoutSlug: testCheckoutSlug})
	if err == nil {
		t.Fatal("executeProjectSecret with an unrecordable approval = nil, want the approval error")
	}
}

// TestApplyRestoresTheSecretApprovalWhenTheRemovalFails pins that a project
// secret removal that fails after the approval was extended restores the
// previous approval, so the launcher's own failed change does not need
// re-approval. The removal fails because the secret file is no longer parsable
// once the approval has been extended.
func TestApplyRestoresTheSecretApprovalWhenTheRemovalFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network:\n  profile: none\n")
	secretFile := filepath.Join(cp.ProjectConfigDir(), "env.secret.yaml")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
		"WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	approveProjectLayer(t, cp)
	before, _, err := projecttrust.LoadApproval(testCheckoutSlug)
	require.NoError(t, err)
	// Corrupt the file after the approval was recorded, so the removal fails at
	// execution while the approval step already succeeded.
	if err := os.WriteFile(secretFile, []byte("not: [valid"), 0o600); err != nil {
		t.Fatalf("corrupt secret file: %v", err)
	}

	plan := plannedWrite{
		dir: cp.ProjectConfigDir(),
		write: analyser.Write{
			Scope:  analyser.ScopeProject,
			Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true},
		},
	}

	err = executeProjectSecret(plan, ApplyOptions{CheckoutSlug: testCheckoutSlug})
	if err == nil {
		t.Fatal("executeProjectSecret over an unparsable secret file = nil, want the removal error")
	}
	after, _, err := projecttrust.LoadApproval(testCheckoutSlug)
	require.NoError(t, err)
	require.Equal(t, before, after, "a failed removal must restore the approval it extended")
}

// TestApplyFailsWhenAProjectSecretRemovalCannotBeRecorded pins that a failing
// project-scope secret removal surfaced through the applier fails the finding:
// executeWrite must carry executeProjectSecret's error, not swallow it.
func TestApplyFailsWhenAProjectSecretRemovalCannotBeRecorded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml", "network:\n  profile: none\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
		"WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	approveProjectLayer(t, cp)
	restore := state.OverrideStateWriteForTest(func(string, []byte) error { return errors.New("boom") })
	t.Cleanup(restore)

	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "WIDGET_TOKEN is committed in the project scope"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true}},
		},
	}
	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: testCheckoutSlug, UI: ui, Mode: options.ModeRun,
	})

	if results[0].Outcome != OutcomeFailed || results[0].Err == "" {
		t.Fatalf("result = %+v; want a failed removal carrying the error", results[0])
	}
}

// TestApplyFailsWhenTheSecretFileRefreshCannotBeRecorded pins that the
// home-source refresh after a project secret removal surfaces its failure:
// executeProjectSecret must carry RefreshSecretFileInput's error, not swallow it.
func TestApplyFailsWhenTheSecretFileRefreshCannotBeRecorded(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "config.yaml",
		"network:\n  profile: none\nhome:\n  .config/agents-sandbox/env.secret.yaml:\n    source: env.secret.yaml\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
		"WIDGET_TOKEN:\n  value: sk\n  host: api.widget.example\n")
	approveProjectLayer(t, cp)

	// The approval extension succeeds; fail the refresh's commit, the second
	// state write, so execution reaches RefreshSecretFileInput.
	writes := 0
	restore := state.OverrideStateWriteForTest(func(string, []byte) error {
		writes++
		if writes > 1 {
			return errors.New("boom")
		}
		return nil
	})
	t.Cleanup(restore)

	plan := plannedWrite{
		dir: cp.ProjectConfigDir(),
		write: analyser.Write{
			Scope:  analyser.ScopeProject,
			Action: &analyser.SecretWrite{EnvVar: "WIDGET_TOKEN", Remove: true},
		},
	}

	err := executeProjectSecret(plan, ApplyOptions{CheckoutSlug: testCheckoutSlug})
	require.ErrorContains(t, err, "refresh the approval of")
}

// TestPlanWritesKeepsWritesAfterASkippedOrFileModeWrite pins that a declarative
// (text-only) write and a file-mode write are each passed over without stopping
// the planning of the writes that follow them.
func TestPlanWritesKeepsWritesAfterASkippedOrFileModeWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	dir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(dir, 0o750))
	testutil.WriteFile(t, dir, "env.secret.yaml", "TOKEN:\n  value: sk\n  host: api.example\n")
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "several writes"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Text: "declarative only"},
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.FileModeWrite{Mode: 0o600}},
			{
				Scope:  analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{EnvVar: "SECOND", Hosts: []string{"api.example"}},
			},
		},
	}

	plans, refusal, err := planWrites(finding, ApplyOptions{
		Paths: cp, Slug: testSlug, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-second", true },
	}, newApplyBatch(nil))

	require.NoError(t, err)
	require.Nil(t, refusal)
	require.Len(t, plans, 2, "the file-mode and secret writes are planned past the text-only one")
}

// TestNewApplyBatchIndexesNoRemovalAndKeepsProposingPastOne: a removal proposes
// no binding, and a later write in the same finding is still indexed, so the
// dependent config of a name a removal mentions is judged against the proposal
// (or its absence), never against the removal.
func TestNewApplyBatchIndexesNoRemovalAndKeepsProposingPastOne(t *testing.T) {
	finding := analyser.Finding{
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true}},
			staticSecretFinding([]string{"api.openai.example"}).Writes[0],
		},
	}

	batch := newApplyBatch([]analyser.Finding{finding})

	proposed, indexed := batch.proposedSecrets["OPENAI_API_KEY"]
	require.True(t, indexed, "the proposal after the removal is indexed")
	require.False(t, proposed.Remove, "the removal itself is not indexed")
	require.Equal(t, []string{"api.openai.example"}, proposed.Hosts)
}

// dependentManagedConfigFinding builds one per-slug managed-config finding whose
// content references OPENAI_API_KEY as a placeholder: the dependency a secret
// finding has to satisfy before the applier installs the file.
func dependentManagedConfigFinding() analyser.Finding {
	finding := managedConfigFinding("opencode.jsonc", `{"apiKey":"${OPENAI_API_KEY}"}`)
	finding.Writes[0].ManagedConfig().RequiresEnvVars = []string{"OPENAI_API_KEY"}
	return finding
}

// staticSecretFinding builds one per-slug OPENAI_API_KEY secret finding.
func staticSecretFinding(hosts []string) analyser.Finding {
	const envVar = "OPENAI_API_KEY"
	return analyser.Finding{
		Evidence: analyser.Evidence{Summary: "static credential " + envVar + " used at " + strings.Join(hosts, ", ")},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Text:   "The per-slug user config scopes this secret, keyed by the repo slug.",
			Action: &analyser.SecretWrite{EnvVar: envVar, Provider: "openai", Hosts: hosts},
		}},
	}
}

// TestApplyRefusesAManagedConfigWithoutItsSecret: a managed-config content that
// references ${ENVVAR} is installed only when a user-scope secret declares that
// name, so a proposal the user never had written leaves no orphan placeholder.
func TestApplyRefusesAManagedConfigWithoutItsSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyWritesAManagedConfigWhoseSecretIsDeclared: an existing compatible
// declaration satisfies the dependency, so the config is installed and the
// user's secret is reused, not overwritten.
func TestApplyWritesAManagedConfigWhoseSecretIsDeclared(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-existing",
		Hosts: []string{"api.openai.example"},
	}))
	ui, _ := interactiveUI()
	const content = `{"apiKey":"${OPENAI_API_KEY}"}`

	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.JSONEq(t, content, readFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc")))
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "sk-existing",
		"the existing declaration is reused, not overwritten")
}

// TestApplyDeclinedSecretDoesNotInstallTheDependentConfig: the secret finding and
// the managed-config finding apply separately, so a declined secret has to leave
// the dependent config unwritten rather than install an unresolvable placeholder.
func TestApplyDeclinedSecretDoesNotInstallTheDependentConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
		if strings.Contains(prompt, "OPENAI_API_KEY") {
			return skipFindingKey, nil
		}
		return applyFindingKey, nil
	}

	results := Apply(
		[]analyser.Finding{
			staticSecretFinding([]string{"api.openai.example"}),
			dependentManagedConfigFinding(),
		},
		ApplyOptions{
			Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
			SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-live", true },
		},
	)

	require.Equal(t, OutcomeDeclined, results[0].Outcome, "%+v", results[0])
	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "OPENAI_API_KEY")
	for _, result := range results {
		require.NotContains(t, result.Note+result.Err, "sk-live",
			"the result never carries the raw secret value")
	}
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyPreflightConflictWritesNothing: a candidate whose required secret
// conflicts with an existing incompatible binding is refused before its first
// write, so neither the secret nor the dependent managed config is written and
// the existing declaration stays byte-identical.
func TestApplyPreflightConflictWritesNothing(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	secretsPath := filepath.Join(scopeDir, "env.secret.yaml")
	testutil.WriteFile(t, scopeDir, "env.secret.yaml",
		"# mine\nOPENAI_API_KEY:\n  value: sk-users-own\n  hosts: [api.openai.com]\n  placeholder: ${OPENAI_API_KEY}\n")
	before := readFile(t, secretsPath)
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{
			staticSecretFinding([]string{"api.openai.com"}),
			dependentManagedConfigFinding(),
		},
		learnedSecretOptions(cp, ui),
	)

	require.Len(t, results, 2)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "OPENAI_API_KEY")
	require.Contains(t, results[1].Note, "is already declared",
		"the config is refused for the conflicting binding, not for an undeclared name")
	require.Empty(t, results[1].WroteDirs)
	require.Equal(t, before, readFile(t, secretsPath),
		"the conflicting existing declaration is untouched")
	assertNoFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplySecretSucceedsConfigFailsKeepsTheSecret: the secret is written before
// the dependent managed config, so an install failure is reported, the written
// secret stays (there is no rollback), and a compatible existing config at
// another name is not replaced.
func TestApplySecretSucceedsConfigFailsKeepsTheSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	configDir := filepath.Join(scopeDir, "opencode2")
	require.NoError(t, os.MkdirAll(configDir, 0o700))
	const existing = "existing managed config\n"
	testutil.WriteFile(t, configDir, "opencode.jsonc", existing)
	// The target name is occupied by a directory, so the install fails when it
	// replaces the target, not while planning: the failure does not depend on
	// permissions or the filesystem's name limit.
	require.NoError(t, os.Mkdir(filepath.Join(configDir, "blocked.jsonc"), 0o700))
	failing := managedConfigFinding("blocked.jsonc", `{"apiKey":"${OPENAI_API_KEY}"}`)
	failing.Writes[0].ManagedConfig().RequiresEnvVars = []string{"OPENAI_API_KEY"}
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"}), failing},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(t, OutcomeFailed, results[1].Outcome, "%+v", results[1])
	require.NotEmpty(t, results[1].Err, "the install failure is reported")
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "sk-learned",
		"the written secret remains; it is not rolled back or deleted")
	require.Equal(t, existing, readFile(t, filepath.Join(configDir, "opencode.jsonc")),
		"the compatible existing managed config is not replaced")
}

// TestApplyRememberedDeclineDoesNotInstallTheDependentConfig: a remembered
// decline skips the secret finding without prompting, and the dependent config
// is not installed against a declaration that was never written.
func TestApplyRememberedDeclineDoesNotInstallTheDependentConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	secret := staticSecretFinding([]string{"api.openai.example"})
	secret.EvidenceHash = secret.Evidence.Hash()
	require.NoError(t, recordLearnDecline(testSlug, secret.EvidenceHash))
	ui, answered := interactiveUI()

	results := Apply(
		[]analyser.Finding{secret, dependentManagedConfigFinding()},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, "declined for this evidence", results[0].Note)
	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "OPENAI_API_KEY")
	require.Equal(t, 0, *answered, "neither finding is prompted")
	scopeDir := cp.UserSlugConfigDir(testSlug)
	assertNoFile(t, filepath.Join(scopeDir, "env.secret.yaml"))
	assertNoFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplyCandidateRefusalKeepsTheExistingManagedConfig: a refused candidate
// leaves an already-installed managed config byte-identical.
func TestApplyCandidateRefusalKeepsTheExistingManagedConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	configDir := filepath.Join(scopeDir, "opencode2")
	require.NoError(t, os.MkdirAll(configDir, 0o700))
	const existing = "existing managed config\n"
	testutil.WriteFile(t, configDir, "opencode.jsonc", existing)
	testutil.WriteFile(t, scopeDir, "env.secret.yaml",
		"# mine\nOPENAI_API_KEY:\n  value: sk-users-own\n  hosts: [api.openai.com]\n  placeholder: ${OPENAI_API_KEY}\n")
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{
			staticSecretFinding([]string{"api.openai.com"}),
			dependentManagedConfigFinding(),
		},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Equal(t, existing, readFile(t, filepath.Join(configDir, "opencode.jsonc")),
		"the existing managed config is preserved")
}

// TestApplyFailedSecretDoesNotInstallTheDependentConfig: a secret file that
// cannot be parsed fails the secret finding, and the dependent config is refused
// for the same reason rather than installed against an unreadable declaration.
func TestApplyFailedSecretDoesNotInstallTheDependentConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(scopeDir, 0o700))
	testutil.WritePath(t, filepath.Join(scopeDir, "env.secret.yaml"), "OPENAI_API_KEY: [broken\n")
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{
			staticSecretFinding([]string{"api.openai.example"}),
			dependentManagedConfigFinding(),
		},
		ApplyOptions{
			Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
			SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-live", true },
		},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "cannot be read",
		"an unreadable declaration is reported as such, not as a missing one")
	assertNoFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplyLeavesACredentialFreeConfigAloneWhenTheSecretFileIsUnreadable: a file
// that references no placeholder has no dependency, so it is installed without
// reading the secret file at all — an unreadable secret file must not block it.
func TestApplyLeavesACredentialFreeConfigAloneWhenTheSecretFileIsUnreadable(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(scopeDir, 0o700))
	testutil.WritePath(t, filepath.Join(scopeDir, "env.secret.yaml"), "BROKEN: [oops\n")
	ui, _ := interactiveUI()
	const content = `{"model":"sonnet"}`

	results := Apply(
		[]analyser.Finding{managedConfigFinding("opencode.jsonc", content)},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.JSONEq(t, content, readFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc")))
}

// TestApplyChecksEveryRequiredSecretName: a declared name does not end the check;
// a later undeclared name still refuses the file.
func TestApplyChecksEveryRequiredSecretName(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(
		cp.UserSlugConfigDir(testSlug),
		"DECLARED",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"declared.example"}},
	))
	ui, _ := interactiveUI()
	finding := managedConfigFinding("opencode.jsonc", `{"a":"${DECLARED}","b":"${MISSING}"}`)
	finding.Writes[0].ManagedConfig().RequiresEnvVars = []string{"DECLARED", "MISSING"}

	results := Apply(
		[]analyser.Finding{finding},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "MISSING")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyChecksEveryRequiredNameAfterAProposedDependency: a name the transfer
// proposes does not end the check after it is satisfied; a later undeclared name
// still refuses the file.
func TestApplyChecksEveryRequiredNameAfterAProposedDependency(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(
		cp.UserSlugConfigDir(testSlug),
		"OPENAI_API_KEY",
		envsecret.SecretSpec{
			Value:       "sk-learned",
			Hosts:       []string{"api.openai.example"},
			Placeholder: "${OPENAI_API_KEY}",
		},
	))
	ui, _ := interactiveUI()
	finding := managedConfigFinding("opencode.jsonc", `{"a":"${OPENAI_API_KEY}","b":"${MISSING}"}`)
	finding.Writes[0].ManagedConfig().RequiresEnvVars = []string{"OPENAI_API_KEY", "MISSING"}

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"}), finding},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "MISSING")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestProposedSecretSpecReportsOnlyAResolvableValue: the dependency is judged
// against a spec only when the proposal resolves a non-empty value; a value the
// resolver reports as absent, or an empty one, cannot back a placeholder.
func TestProposedSecretSpecReportsOnlyAResolvableValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	secret := &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.example"}}

	cases := []struct {
		name     string
		value    string
		resolved bool
		wantSpec bool
	}{
		{name: "resolvable value", value: "sk-live", resolved: true, wantSpec: true},
		{name: "empty value", value: "", resolved: true, wantSpec: false},
		{name: "resolution reports no value", value: "sk-live", resolved: false, wantSpec: false},
		{name: "no value and no resolution", value: "", resolved: false, wantSpec: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			opts := ApplyOptions{
				Paths: cp, Slug: testSlug, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return testCase.value, testCase.resolved },
			}

			spec, ok := proposedSecretSpec(secret, opts)

			require.Equal(t, testCase.wantSpec, ok)
			if testCase.wantSpec {
				require.Equal(t, testCase.value, spec.Value)
			}
		})
	}
}

// TestApplyIgnoresAProjectScopeDeclaration: the placeholder must be declared in a
// user scope. A project-scope secret does not satisfy the dependency — it needs
// its own approval, and the per-slug provisioned config is not in its scope — so
// the file is refused rather than installed against a project-only declaration.
func TestApplyIgnoresAProjectScopeDeclaration(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	projectDir := cp.ProjectConfigDir()
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	testutil.WritePath(t, filepath.Join(projectDir, "env.secret.yaml"),
		"OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.example\n")
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "which the project's env.secret.yaml defines")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyPlansAgainstTheDeclarationsUnderTheLock: the plan reads the
// declarations under the lock, so one a cooperating launcher removed before
// the lock was granted refuses the dependent config instead of installing an
// orphan placeholder.
func TestApplyPlansAgainstTheDeclarationsUnderTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-before",
		Hosts: []string{"api.openai.example"},
	}))
	restore := acquireApplyLock
	acquireApplyLock = func(string, string, func()) (func(), error) {
		// A cooperating launcher dropped the declaration this finding depends
		// on while this one waited for the lock.
		if err := os.Remove(filepath.Join(scopeDir, "env.secret.yaml")); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })

	ui, _ := interactiveUI()
	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome,
		"%+v; the declaration is gone by the time the lock is granted", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	assertNoFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplyReportsADeclarationReadErrorUnderTheLock: a declaration that is
// unreadable when the lock is granted refuses the file with the read error on
// the result, so the failure is not reported as a merely missing declaration.
func TestApplyReportsADeclarationReadErrorUnderTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-before",
		Hosts: []string{"api.openai.example"},
	}))
	restore := acquireApplyLock
	acquireApplyLock = func(string, string, func()) (func(), error) {
		broken := []byte("OPENAI_API_KEY: [broken\n")
		if err := os.WriteFile(filepath.Join(scopeDir, "env.secret.yaml"), broken, 0o600); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })

	ui, _ := interactiveUI()
	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "cannot be read")
	require.NotEmpty(t, results[0].Err, "the read error is carried on the result")
	assertNoFile(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplyTakesThePerSlugLockForAPerSlugWrite pins that a finding's per-slug
// writes run under the slug's mutation lock, keyed on the repo slug (shared by
// every checkout of the remote), and that the lock is released afterwards.
func TestApplyTakesThePerSlugLockForAPerSlugWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	var acquired []string
	released := 0
	restore := acquireApplyLock
	acquireApplyLock = func(slug, name string, _ func()) (func(), error) {
		acquired = append(acquired, slug+"/"+name)
		return func() { released++ }, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })

	ui, _ := interactiveUI()
	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"})},
		ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-live", true },
		},
	)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(t, []string{testSlug + "/" + secretbinding.LockName}, acquired)
	require.Equal(t, 1, released, "the lock is released after the write")
}

// TestApplyHoldsTheLockAcrossThePrompt pins that a per-slug finding is planned
// under the slug lock, that the lock stays held while the user answers, and
// that the plan is checked once more before the write, so the plan accepted is
// the plan written.
func TestApplyHoldsTheLockAcrossThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	held := false
	restore := acquireApplyLock
	acquireApplyLock = func(string, string, func()) (func(), error) {
		held = true
		return func() { held = false }, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })
	ui, answered := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		*answered++
		require.True(t, held, "the prompt runs under the lock")
		return applyFindingKey, nil
	}
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = cp.UserSlugConfigDir(testSlug)
	applyOptions := learnedSecretOptions(cp, ui)
	plans := 0
	applyOptions.SecretPlaceholder = func(analyser.SecretWrite) (string, bool) {
		plans++
		return "", false
	}

	results := Apply([]analyser.Finding{finding}, applyOptions)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(t, 1, *answered)
	require.Equal(t, 2, plans, "the finding is planned for the prompt and checked again before the write")
	require.False(t, held, "the lock is released after the write")
}

// TestApplyFailsWhenThePerSlugLockCannotBeTaken pins that a lock failure fails
// the finding rather than writing without coordination.
func TestApplyFailsWhenThePerSlugLockCannotBeTaken(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	restore := acquireApplyLock
	acquireApplyLock = func(string, string, func()) (func(), error) {
		return nil, errors.New("lock unavailable")
	}
	t.Cleanup(func() { acquireApplyLock = restore })

	ui, answered := interactiveUI()
	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"})},
		ApplyOptions{
			Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
			SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-live", true },
		},
	)

	require.Equal(t, OutcomeFailed, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, "lock unavailable")
	require.Zero(t, *answered, "a finding that cannot take the lock is not put to the user")
}

// projectSecretFiles are the two formats a project secret can be defined in, with
// the next step the refusal names for each.
var projectSecretFiles = map[string]struct {
	name, content, nextStep string
}{
	"env.secret.yaml": {
		name:     "env.secret.yaml",
		content:  "OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.example\n",
		nextStep: "agents-sandbox config harden",
	},
	"legacy env.secret": {
		name:     "env.secret",
		content:  "OPENAI_API_KEY=sk-project@api.openai.example\n",
		nextStep: "by hand from the project's env.secret into ",
	},
}

// TestApplySkipsAPerSlugSecretTheProjectDefines: the per-slug scope reaches every
// clone of the remote, so a learned secret the project config already defines is
// reported with the way out and not written, in either project file format.
func TestApplySkipsAPerSlugSecretTheProjectDefines(t *testing.T) {
	for name, projectFile := range projectSecretFiles {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.ProjectConfigDir(), projectFile.name, projectFile.content)
			ui, _ := interactiveUI()

			results := Apply([]analyser.Finding{staticSecretFinding([]string{"other.example"})}, ApplyOptions{
				Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, "OPENAI_API_KEY")
			require.Contains(t, results[0].Note, projectFile.name)
			require.Contains(t, results[0].Note, projectFile.nextStep)
			require.NotContains(t, results[0].Note, "approve", "an approved project layer needs no approval step")
			assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
		})
	}
}

// TestApplySkipsAPerSlugSecretTheProjectDefinesAfterThePrompt pins the recheck
// after the prompt: the per-slug lock does not hold the checkout, so a project
// declaration of the learned name that appears while the prompt is open still
// refuses the finding before its first write.
func TestApplySkipsAPerSlugSecretTheProjectDefinesAfterThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		*answered++
		testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
			"OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.com\n")
		return applyFindingKey, nil
	}

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"other.example"})}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, 1, *answered)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplySkipsAnExposedKeyTheProjectDefines: the exposed-login-key finding
// writes its secret the same way, so it is skipped whole, store included.
func TestApplySkipsAnExposedKeyTheProjectDefines(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectSecretFiles["env.secret.yaml"].content)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "home", "codex-auth.json"))
}

// TestApplySkipsAManagedConfigWhoseSecretTheProjectDefines: the managed config
// is provisioned into every clone while the project secret is not, so it is
// skipped with the secret, also when a user scope declares the same name.
func TestApplySkipsAManagedConfigWhoseSecretTheProjectDefines(t *testing.T) {
	for name, projectFile := range projectSecretFiles {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.ProjectConfigDir(), projectFile.name, projectFile.content)
			require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "OPENAI_API_KEY", envsecret.SecretSpec{
				Value: "sk-user",
				Hosts: []string{"api.openai.example"},
			}))
			ui, _ := interactiveUI()

			results := Apply(
				[]analyser.Finding{dependentManagedConfigFinding()},
				ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
			)

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, "opencode.jsonc")
			require.Contains(t, results[0].Note, "OPENAI_API_KEY")
			require.Contains(t, results[0].Note, projectFile.nextStep)
			require.Contains(t, results[0].Note, "new learning session")
			assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
		})
	}
}

// inlineMoveFinding builds a config harden inline move (C7) whose value comes
// from a provider option the source file's content never spells: the env-var
// name appears nowhere in the agent config, so only the project-name check can
// refuse the move.
func inlineMoveFinding(t *testing.T, cp configpaths.ConfigPaths) analyser.Finding {
	t.Helper()
	agentDir := configpathstest.CreateDir(filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2"))
	source := filepath.Join(agentDir, "opencode.jsonc")
	testutil.WriteFile(t, agentDir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = source
	return finding
}

// TestApplyRefusesAConfigHardenInlineMoveTheProjectDefines pins that a config
// harden inline move (C7) is refused against a project declaration of its name,
// in either project file format: the per-slug entry would be shadowed by the
// project YAML entry here, and would shadow the sibling clones' legacy entry
// there. The move reaches the binding decision like a learned addition, so the
// project-name check covers it.
func TestApplyRefusesAConfigHardenInlineMoveTheProjectDefines(t *testing.T) {
	for name, projectFile := range projectSecretFiles {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			testutil.WriteFile(t, cp.ProjectConfigDir(), projectFile.name, projectFile.content)
			ui, _ := interactiveUI()

			results := Apply([]analyser.Finding{inlineMoveFinding(t, cp)}, learnedSecretOptions(cp, ui))

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, "OPENAI_API_KEY")
			require.Contains(t, results[0].Note, projectFile.name)
			require.Contains(t, results[0].Note, projectFile.nextStep)
			assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
		})
	}
}

// TestApplyRefusesAConfigHardenInlineMoveTheProjectDefinesAfterThePrompt pins
// the recheck of the recomputed plan: a project entry appearing while the inline
// move's proposal is open still refuses the finding before its first write, so
// the applier cannot write a secret the new declaration shadows.
func TestApplyRefusesAConfigHardenInlineMoveTheProjectDefinesAfterThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		*answered++
		testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
			"OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.com\n")
		return applyFindingKey, nil
	}

	results := Apply([]analyser.Finding{inlineMoveFinding(t, cp)}, learnedSecretOptions(cp, ui))

	require.Equal(t, 1, *answered)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyRefusesAConfigHardenInlineMoveFromALinkedAgentConfig pins that the
// recomputed plan refuses a C7 move from a symlinked source config.
func TestApplyRefusesAConfigHardenInlineMoveFromALinkedAgentConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	finding := inlineMoveFinding(t, cp)
	source := finding.Writes[0].Secret().Source
	ui, answered := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		*answered++
		targetDir := t.TempDir()
		testutil.WriteFile(t, targetDir, "opencode.jsonc", readFile(t, source))
		require.NoError(t, os.Remove(source))
		require.NoError(t, os.Symlink(filepath.Join(targetDir, "opencode.jsonc"), source))
		return applyFindingKey, nil
	}

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, 1, *answered)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "symlink")
	require.Contains(t, results[0].Note, "move it by hand")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyMovesAConfigHardenInlineMoveFromAProjectConfigUnderASymlinkedUserConfigParent
// pins that the symlink refusal judges only paths inside the per-slug scope: a
// regular project config file outside it is moved even when the user config dir
// is reached through a symlink.
func TestApplyMovesAConfigHardenInlineMoveFromAProjectConfigUnderASymlinkedUserConfigParent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	projectDir := filepath.Join(cp.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(projectDir, 0o750))
	testutil.WriteFile(t, projectDir, "opencode.jsonc",
		`{"provider":{"openai":{"options":{"apiKey":"sk-inline","baseURL":"https://api.openai.com/v1"}}}}`)
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = filepath.Join(projectDir, "opencode.jsonc")

	userConfigDir := cp.UserConfigDir()
	require.NoError(t, os.MkdirAll(userConfigDir, 0o750))
	realUserConfigDir := filepath.Join(t.TempDir(), "real-userconfig")
	require.NoError(t, os.Rename(userConfigDir, realUserConfigDir))
	require.NoError(t, os.Symlink(realUserConfigDir, userConfigDir))

	ui, _ := interactiveUI()
	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.FileExists(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyChecksThePlanAfterHoldingTheComparison pins the order after the
// prompt: the comparison is held first and the plan is checked after it, so a
// change made while the applier waited for the comparison still refuses the
// finding.
func TestApplyChecksThePlanAfterHoldingTheComparison(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-user",
		Hosts: []string{"api.openai.example"},
	}))
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{
			Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
			HoldComparison: func() (func(), error) {
				testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml",
					"OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.example\n")
				return func() {}, nil
			},
		},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyRefusesAPerSlugSecretWhenTheProjectSecretsCannotBeRead: an
// unparseable project secret file cannot rule the name out, so the write is
// refused rather than risk handing the project secret to every clone.
func TestApplyRefusesAPerSlugSecretWhenTheProjectSecretsCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", "OPENAI_API_KEY: [unterminated\n")
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.NotEmpty(t, results[0].Err)
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyWritesAPerSlugSecretTheProjectDoesNotDefine: another project secret
// does not block an unrelated name.
func TestApplyWritesAPerSlugSecretTheProjectDoesNotDefine(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", "OTHER_TOKEN:\n  value: x\n  host: other.example\n")
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret", "LEGACY_TOKEN=x@other.example\n")
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Contains(t, readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml")), "OPENAI_API_KEY")
}

// TestApplyRefusesAPerSlugSecretWhenTheLegacyProjectSecretsCannotBeRead: the
// legacy file is consulted as well, and fails closed the same way.
func TestApplyRefusesAPerSlugSecretWhenTheLegacyProjectSecretsCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	// The approval does not match the file, so the guarded read is refused after
	// the file passed the regular-file check.
	legacyPath := filepath.Join(cp.ProjectConfigDir(), "env.secret")
	testutil.WritePath(t, legacyPath, "OPENAI_API_KEY=sk-project@api.openai.example\n")
	t.Cleanup(projectguard.Install(
		[]string{cp.ProjectConfigDir()},
		map[string]projectguard.Approval{legacyPath: projectguard.ApprovalOf([]byte("different bytes"))},
	))
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.NotEmpty(t, results[0].Err)
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyRemovesAPerSlugSecretTheProjectDefines: only an addition hands the
// secret to other clones; removing a per-slug entry is never refused for it.
func TestApplyRemovesAPerSlugSecretTheProjectDefines(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectSecretFiles["env.secret.yaml"].content)
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserSlugConfigDir(testSlug), "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-old",
		Hosts: []string{"api.openai.example"},
	}))
	ui, _ := interactiveUI()
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "OPENAI_API_KEY is stale"},
		Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true}},
		},
	}

	results := Apply(
		[]analyser.Finding{finding},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.NotContains(t, readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml")), "sk-old")
}

// TestApplySkipsAPerSlugSecretAWithheldProjectLayerDefines: a project layer
// withheld until approval takes effect once approved, so its secrets still
// refuse a learned per-slug write.
func TestApplySkipsAPerSlugSecretAWithheldProjectLayerDefines(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectSecretFiles["env.secret.yaml"].content)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"other.example"})}, ApplyOptions{
		Paths: configpaths.WithoutProjectLayer(cp), Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "approve the changed project config",
		"config harden sees only an approved project layer, so the way out starts with the approval")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyNarrowsADangerousPerSlugSecretTheProjectDefines: config harden's C2
// rewrites a secret the user already has, so the learned-secret rule does not
// refuse it.
func TestApplyNarrowsADangerousPerSlugSecretTheProjectDefines(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectSecretFiles["env.secret.yaml"].content)
	finding := analyser.Finding{
		Evidence: analyser.Evidence{Summary: "OPENAI_API_KEY allows any host"},
		Writes: []analyser.Write{{
			Scope:  analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.example"}},
		}},
		Kind: analyser.KindConfig,
	}
	// The narrowing reads the value from the per-slug scope it rewrites, as C2
	// does: the write re-declares an entry the user already has, not a new one.
	finding.Writes[0].Secret().Source = cp.UserSlugConfigDir(testSlug)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-user", true },
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
}

// TestApplyNamesTheManagedConfigWhenTheProjectSecretsCannotBeRead: the refusal
// names what is not written.
func TestApplyNamesTheManagedConfigWhenTheProjectSecretsCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", "OPENAI_API_KEY: [unterminated\n")
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{dependentManagedConfigFinding()},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "managed agent config opencode.jsonc is not written")
	require.NotEmpty(t, results[0].Err)
}

// TestApplySaysAWithheldProjectLayerAwaitsApprovalWhenItsSecretsCannotBeRead:
// the read failure names the pending approval, so the refusal is explained.
func TestApplySaysAWithheldProjectLayerAwaitsApprovalWhenItsSecretsCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", "OPENAI_API_KEY: [unterminated\n")
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, ApplyOptions{
		Paths: configpaths.WithoutProjectLayer(cp), Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "awaits your approval")
}

// TestApplySkipsAProjectDefinedSecretAfterAnotherWrite: every write of a learned
// finding is checked, not only its first.
func TestApplySkipsAProjectDefinedSecretAfterAnotherWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), "env.secret.yaml", projectSecretFiles["env.secret.yaml"].content)
	finding := staticSecretFinding([]string{"other.example"})
	finding.Writes = append([]analyser.Write{{Scope: analyser.ScopePerSlugUser, Text: "a note"}}, finding.Writes...)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(
		t,
		results[0].Note,
		"secret OPENAI_API_KEY is not written: the project's env.secret.yaml defines it",
	)
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyRefusesAProjectSecretThatIsNotARegularFile: a special file is refused
// unopened, so a FIFO cannot stall the after-run.
func TestApplyRefusesAProjectSecretThatIsNotARegularFile(t *testing.T) {
	for _, name := range []string{"env.secret.yaml", "env.secret"} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
			require.NoError(t, syscall.Mkfifo(filepath.Join(cp.ProjectConfigDir(), name), 0o600))
			ui, _ := interactiveUI()

			results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, ApplyOptions{
				Paths: configpaths.WithoutProjectLayer(cp), Slug: testSlug, UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Err, "project secret file")
			require.NotContains(t, results[0].Err, "sk-learned")
		})
	}
}

// TestApplyRefusesAPerSlugSecretWhenTheProjectSecretFileCannotBeStatted: a stat
// error other than absence cannot rule the name out either.
func TestApplyRefusesAPerSlugSecretWhenTheProjectSecretFileCannotBeStatted(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	// A symlink to itself fails to stat with a loop error.
	require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
	secretPath := filepath.Join(cp.ProjectConfigDir(), "env.secret.yaml")
	require.NoError(t, os.Symlink(secretPath, secretPath))
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, ApplyOptions{
		Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, "project secret file")
}

// learnedSecretOptions applies a learned OPENAI_API_KEY with the value sk-learned.
func learnedSecretOptions(cp configpaths.ConfigPaths, ui termio.Prompter) ApplyOptions {
	return ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	}
}

// TestApplyRefusesToOverwriteADifferentUserSecret: a learned secret whose name a
// user scope already declares with another value or host scope is refused, and
// the user's declaration stays as it was.
func TestApplyRefusesToOverwriteADifferentUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, scopeDir, "env.secret.yaml",
		"# mine\nOPENAI_API_KEY:\n  value: sk-users-own\n  hosts: [api.openai.com]\n  placeholder: ${OPENAI_API_KEY}\n")
	before := readFile(t, filepath.Join(scopeDir, "env.secret.yaml"))
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "OPENAI_API_KEY")
	require.Contains(t, results[0].Note, "not overwritten")
	require.NotContains(t, results[0].Note, "sk-")
	require.Equal(t, before, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")))
}

// TestApplyWritesAHeaderScopedLearnedSecret pins that a newly learned secret
// carries the header scope the observation supplied.
func TestApplyWritesAHeaderScopedLearnedSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Writes[0].Secret().HeaderFields = []string{"authorization"}
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	path := filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml")
	var secrets map[string]envsecret.SecretSpec
	require.NoError(t, yaml.Unmarshal([]byte(readFile(t, path)), &secrets))
	require.Equal(t, []string{"authorization"}, secrets["OPENAI_API_KEY"].HeaderFields)
}

// TestApplyReusesTheSameUserSecret: a learned secret that a user scope already
// declares as the same binding is not rewritten; the finding's other writes
// still run.
func TestApplyReusesTheSameUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, scopeDir, "env.secret.yaml",
		"# mine\nOPENAI_API_KEY:\n  value: sk-learned\n  hosts: [api.openai.com]\n  placeholder: ${OPENAI_API_KEY}\n")
	before := readFile(t, filepath.Join(scopeDir, "env.secret.yaml"))
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Writes = append(
		finding.Writes,
		managedConfigFinding("opencode.jsonc", `{"apiKey":"${OPENAI_API_KEY}"}`).Writes...)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Equal(
		t,
		before,
		readFile(t, filepath.Join(scopeDir, "env.secret.yaml")),
		"the declaration is reused as it is",
	)
	require.FileExists(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplyReusesAKeyHeaderLimitedSecret: a secret an import limited to the key
// headers serves a learned key of a reviewed provider that names none.
func TestApplyReusesAKeyHeaderLimitedSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, scopeDir, "env.secret.yaml",
		"OPENAI_API_KEY:\n  value: sk-learned\n  hosts: [api.openai.com]\n  placeholder: ${OPENAI_API_KEY}\n"+
			"  header_fields: ["+strings.Join(modelsdev.KeyHeaders(), ", ")+"]\n")
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Writes = append(
		finding.Writes,
		managedConfigFinding("opencode.jsonc", `{"apiKey":"${OPENAI_API_KEY}"}`).Writes...)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.FileExists(t, filepath.Join(scopeDir, "opencode2", "opencode.jsonc"))
}

// TestApplyRefusesToActivateAnOlderManagedConfig: an older managed config that
// already holds the placeholder with no secret behind it would change behavior
// the moment the secret is written, so the new secret is refused.
func TestApplyRefusesToActivateAnOlderManagedConfig(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(filepath.Join(scopeDir, "opencode2"), 0o700))
	testutil.WriteFile(t, filepath.Join(scopeDir, "opencode2"), "older.jsonc", `{"apiKey":"${OPENAI_API_KEY}"}`)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "older.jsonc")
	require.Contains(t, results[0].Note, "activate")
	assertNoFile(t, filepath.Join(scopeDir, "env.secret.yaml"))
}

// TestApplyRefusesASecretWhenTheBindingStateCannotBeRead: state the binding
// decision cannot read refuses the secret rather than assume no conflict.
func TestApplyRefusesASecretWhenTheBindingStateCannotBeRead(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	restore := decideBinding
	decideBinding = func(secretbinding.Request) (secretbinding.Decision, error) {
		return secretbinding.Decision{}, errors.New("unreadable")
	}
	t.Cleanup(func() { decideBinding = restore })
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, "unreadable", results[0].Err)
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyRefusesADependentConfigWhoseProposedSecretHasNoValue: a proposal
// whose value cannot be resolved is not the binding the config would use, so the
// config is refused rather than installed against a placeholder with no value.
func TestApplyRefusesADependentConfigWhoseProposedSecretHasNoValue(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	opts := learnedSecretOptions(cp, ui)
	opts.SecretValue = func(analyser.SecretWrite) (string, bool) { return "", true }

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"}), dependentManagedConfigFinding()},
		opts,
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "value cannot be resolved")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyRefusesADependentConfigWhenTheProposedBindingCannotBeDecided: state
// the proposed binding cannot be decided against refuses the dependent config
// with the read error, rather than reading as an undeclared name.
func TestApplyRefusesADependentConfigWhenTheProposedBindingCannotBeDecided(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	restore := decideBinding
	decideBinding = func(secretbinding.Request) (secretbinding.Decision, error) {
		return secretbinding.Decision{}, errors.New("unreadable")
	}
	t.Cleanup(func() { decideBinding = restore })
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"}), dependentManagedConfigFinding()},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Equal(t, "unreadable", results[1].Err)
	require.Contains(t, results[1].Note, "cannot be read")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyPlansTheBindingUnderTheLock: a cooperating launcher that declared
// the name differently before the lock was granted makes the plan, made under
// the lock, refuse the write.
func TestApplyPlansTheBindingUnderTheLock(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	restore := acquireApplyLock
	acquireApplyLock = func(string, string, func()) (func(), error) {
		if err := envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
			Value: "sk-other-launcher", Hosts: []string{"api.openai.com"},
		}); err != nil {
			return nil, err
		}
		return func() {}, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "sk-other-launcher")
}

// TestApplyReResolvesThePlaceholderUnderTheLock: a rewritten secret resolves its
// placeholder from the source when it is planned under the lock, so a
// placeholder changed since the finding was derived is written current rather
// than stale, and one the source dropped leaves the env-var default.
func TestApplyReResolvesThePlaceholderUnderTheLock(t *testing.T) {
	declaredOnly := func(placeholder string) (string, bool) { return placeholder, placeholder != "" }
	for name, tc := range map[string]struct {
		current, written string
		resolve          func(placeholder string) (string, bool)
	}{
		"changed": {current: "msb-after", written: "msb-after", resolve: declaredOnly},
		"dropped": {current: "", written: "${OPENAI_API_KEY}", resolve: declaredOnly},
		"undeclared token ignored": {
			current: "", written: "${OPENAI_API_KEY}",
			resolve: func(string) (string, bool) { return "msb-unconfirmed", false },
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			scopeDir := cp.UserSlugConfigDir(testSlug)
			hosts := []string{"api.openai.com", "wide.example"}
			require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
				Value: "sk-learned", Hosts: hosts, Placeholder: "msb-before",
			}))
			restore := acquireApplyLock
			acquireApplyLock = func(string, string, func()) (func(), error) {
				if err := envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
					Value: "sk-learned", Hosts: hosts, Placeholder: tc.current,
				}); err != nil {
					return nil, err
				}
				return func() {}, nil
			}
			t.Cleanup(func() { acquireApplyLock = restore })

			// The finding captured msb-before when it was derived; the plan made
			// under the lock has to write what the source declares by then.
			finding := staticSecretFinding([]string{"api.openai.com"})
			finding.Kind = analyser.KindConfig
			finding.Writes[0].Secret().Source = scopeDir
			finding.Writes[0].Secret().Placeholder = "msb-before"
			ui, _ := interactiveUI()
			applyOptions := learnedSecretOptions(cp, ui)
			applyOptions.SecretPlaceholder = func(write analyser.SecretWrite) (string, bool) {
				specs := envsecret.ParseSecretSpecYAML(
					filepath.Join(write.Source, configpaths.EnvSecretFileName+".yaml"), ui)
				return tc.resolve(specs[write.EnvVar].Placeholder)
			}

			results := Apply([]analyser.Finding{finding}, applyOptions)

			require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
			written := envsecret.ParseSecretSpecYAML(
				filepath.Join(scopeDir, configpaths.EnvSecretFileName+".yaml"), ui)["OPENAI_API_KEY"]
			require.Equal(
				t,
				tc.written,
				placeholderFor(&analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Placeholder: written.Placeholder}),
			)
			require.Equal(t, "msb-before", finding.Writes[0].Secret().Placeholder,
				"the plan leaves the finding's own write untouched")
		})
	}
}

// TestApplyRefusesANarrowingThatActivatesACustomPlaceholder pins the guard on a
// per-slug write that is not a move: an agent config already references the
// custom placeholder, so the narrowed declaration is not written.
func TestApplyRefusesANarrowingThatActivatesACustomPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-learned", Hosts: []string{"api.openai.com", "wide.example"}, Placeholder: "msb-custom",
	}))
	agentDir := filepath.Join(cp.UserConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(agentDir, 0o750))
	testutil.WriteFile(t, agentDir, "snippet.jsonc", `{"auth":"msb-custom"}`)
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = scopeDir
	finding.Writes[0].Secret().Placeholder = "msb-custom"
	finding.Writes[0].Secret().Target = "msb-custom"
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "already references it")
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "wide.example")
}

// TestApplyKeepsTheCarriedPlaceholderWithoutAResolver: a session proposal has no
// placeholder resolver, so the placeholder its finding carries is written as is.
func TestApplyKeepsTheCarriedPlaceholderWithoutAResolver(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-learned", Hosts: []string{"api.openai.com", "wide.example"}, Placeholder: "msb-carried",
	}))
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = scopeDir
	finding.Writes[0].Secret().Placeholder = "msb-carried"
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "placeholder: msb-carried")
}

// TestApplyLetsConfigHardenNarrowAUserSecret: a config harden narrowing reads
// the value from the scope it rewrites (C2), so the binding rule does not
// refuse it.
func TestApplyLetsConfigHardenNarrowAUserSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-learned", Hosts: []string{"api.openai.com", "wide.example"},
	}))
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = scopeDir
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.NotContains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "wide.example")
}

// TestApplyDecidesAConfigHardenInlineMove: moving an inline agent-config value
// into a secret (C7) adds a binding, so a differing declaration in the generic
// user scope refuses it rather than be shadowed by a per-slug one.
func TestApplyDecidesAConfigHardenInlineMove(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-generic", Hosts: []string{"api.openai.com"}, Placeholder: "${OPENAI_API_KEY}",
	}))
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	finding.Writes[0].Secret().Source = filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc")
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyLetsConfigHardenMoveAProjectSecret: a C1 move removes the project
// entry and adds the per-slug one, so the binding rule does not refuse it. The
// same exemption covers C7's inline copy of that entry: its own write adds a
// binding, but the same run's project removal is where the binding is decided.
func TestApplyLetsConfigHardenMoveAProjectSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-generic", Hosts: []string{"api.openai.com"},
	}))
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Kind = analyser.KindConfig
	plan := plannedWrite{write: finding.Writes[0], dir: cp.UserSlugConfigDir(testSlug), secretValue: "sk-learned"}
	finding.Writes = append([]analyser.Write{{
		Scope:  analyser.ScopeProject,
		Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true},
	}}, finding.Writes...)

	require.True(t, rewritesAnExistingSecret(finding, plan))
	finding.Writes[0].Secret().EnvVar = "OTHER"
	require.False(t, rewritesAnExistingSecret(finding, plan), "a removal of another name is no move")
	finding.Writes[0].Secret().EnvVar = "OPENAI_API_KEY"
	finding.Kind = analyser.KindObservation
	require.False(t, rewritesAnExistingSecret(finding, plan), "only config harden rewrites a secret in place")

	inlinePlan := plannedWrite{
		write: analyser.Write{
			Scope:  analyser.ScopePerSlugUser,
			Action: &analyser.SecretWrite{EnvVar: "OPENAI_API_KEY", Source: "inline"},
		},
		dir:         cp.UserSlugConfigDir(testSlug),
		secretValue: "sk-learned",
	}
	finding.Kind = analyser.KindConfig
	require.True(t, rewritesAnExistingSecret(finding, inlinePlan),
		"C7's inline copy of the entry the same run moves is exempt too")
	finding.Writes = finding.Writes[1:]
	require.False(t, rewritesAnExistingSecret(finding, inlinePlan),
		"without the project removal the inline copy is a new binding")
}

// TestApplyMovesASecretWhoseCustomPlaceholderIsReferenced pins that the
// activation check exempts a project→per-slug move: a reference to the entry's
// custom placeholder already substitutes the same value on the same hosts, so
// the move applies whole and keeps the placeholder.
func TestApplyMovesASecretWhoseCustomPlaceholderIsReferenced(t *testing.T) {
	for name, reference := range map[string]string{
		"the token itself":  "msb-custom",
		"a reference macro": "${OPENAI_API_KEY}",
		"a prose mention":   "see the docs on msb-customization",
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			projectSecret := filepath.Join(cp.ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml")
			testutil.WriteFile(t, cp.ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml",
				"OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.com\n  placeholder: msb-custom\n")
			agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
			require.NoError(t, os.MkdirAll(agentDir, 0o750))
			testutil.WriteFile(t, agentDir, "snippet.jsonc", `{"note":"`+reference+`"}`)

			ui, _ := interactiveUI()
			applyOptions := ApplyOptions{
				Paths: cp, Slug: testSlug, CheckoutSlug: "checkout", UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-project", true },
			}
			applyOptions.SecretPlaceholder = hardenPlaceholderResolver(applyOptions)
			results := Apply([]analyser.Finding{projectMoveFinding()}, applyOptions)

			require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
			require.NotContains(t, readFile(t, projectSecret), "sk-project")
			moved := readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), configpaths.EnvSecretFileName+".yaml"))
			require.Contains(t, moved, "placeholder: msb-custom")
		})
	}
}

// hardenPlaceholderResolver is the placeholder resolver config harden wires: a
// declaration at the finding's source is authoritative, its absent placeholder
// included, and only a source that declares none falls through to the per-slug
// and project scopes.
func hardenPlaceholderResolver(opts ApplyOptions) func(analyser.SecretWrite) (string, bool) {
	return func(write analyser.SecretWrite) (string, bool) {
		declaration := func(dir string) (envsecret.SecretSpec, bool) {
			specs := envsecret.ParseSecretSpecYAML(
				filepath.Join(dir, configpaths.EnvSecretFileName+".yaml"),
				termio.DiscardLogger(),
			)
			spec, declared := specs[write.EnvVar]
			return spec, declared
		}
		if write.Source != "" {
			if spec, declared := declaration(write.Source); declared {
				return spec.Placeholder, true
			}
		}
		for _, kind := range []configpaths.ScopeKind{configpaths.ScopeProject, configpaths.ScopePerSlugUser} {
			for _, scope := range configpaths.ConfigScopes(opts.Paths, opts.Slug) {
				if scope.Kind != kind {
					continue
				}
				if spec, declared := declaration(scope.Dir); declared {
					return spec.Placeholder, spec.Placeholder != ""
				}
			}
		}
		return "", false
	}
}

// projectMoveFinding is C1's shape for OPENAI_API_KEY: the project removal plus
// the per-slug addition, with the entry's placeholder on both.
func projectMoveFinding() analyser.Finding {
	//exhaustruct:ignore // a config finding reports no denial and no count
	return analyser.Finding{
		Kind:     analyser.KindConfig,
		Evidence: analyser.Evidence{Summary: "static secret OPENAI_API_KEY is committed in the project scope"},
		Writes: []analyser.Write{
			{
				Scope: analyser.ScopeProject,
				Action: &analyser.SecretWrite{
					EnvVar: "OPENAI_API_KEY",
					Hosts:  []string{"api.openai.com"},
					Remove: true,
					Target: "msb-custom",
				},
			},
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{
					EnvVar:      "OPENAI_API_KEY",
					Hosts:       []string{"api.openai.com"},
					Placeholder: "msb-custom",
					Target:      "msb-custom",
				},
			},
		},
	}
}

// TestApplyAllowsAMoveWithADefaultPlaceholder pins that the activation check is
// limited to a custom placeholder: a moved entry with no `placeholder` declares
// the env-var default, and its per-slug write cannot activate an older reference
// that the move did not introduce.
func TestApplyAllowsAMoveWithADefaultPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	testutil.WriteFile(t, cp.ProjectConfigDir(), configpaths.EnvSecretFileName+".yaml",
		"OPENAI_API_KEY:\n  value: sk-project\n  host: api.openai.com\n")
	agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(agentDir, 0o750))
	testutil.WriteFile(t, agentDir, "snippet.jsonc", `{"note":"${OPENAI_API_KEY}"}`)

	finding := projectMoveFinding()
	finding.Writes[0].Secret().Target = ""
	finding.Writes[1].Secret().Placeholder = ""
	finding.Writes[1].Secret().Target = ""
	ui, _ := interactiveUI()
	applyOptions := ApplyOptions{
		Paths: cp, Slug: testSlug, CheckoutSlug: "checkout", UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-project", true },
	}
	applyOptions.SecretPlaceholder = hardenPlaceholderResolver(applyOptions)
	results := Apply([]analyser.Finding{finding}, applyOptions)

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
}

// TestPlaceholderReferencesWalksALinkCycleOnce pins that the walk shares one
// visited set across every root: a directory symlink back to its parent neither
// loops nor hides a later file, and a cycle whose target holds no reference ends.
func TestPlaceholderReferencesWalksALinkCycleOnce(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(filepath.Join(agentDir, "nested"), 0o750))
	require.NoError(t, os.Symlink(agentDir, filepath.Join(agentDir, "nested", "loop")))
	testutil.WriteFile(t, agentDir, "nested.jsonc", `{"note":"msb-custom"}`)

	found, err := placeholderReferences(cp, testSlug, "msb-custom", "OPENAI_API_KEY", "")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(agentDir, "nested.jsonc"), found)
}

// TestPlaceholderReferencesDoesNotOpenAFifo pins that the walk skips a
// non-regular entry instead of opening it: a reference-shaped pipe cannot block
// the audit, and a regular file beside it is still scanned.
func TestPlaceholderReferencesDoesNotOpenAFifo(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(agentDir, 0o750))
	require.NoError(t, unix.Mkfifo(filepath.Join(agentDir, "a-pipe"), 0o600))

	done := make(chan struct{})
	var found string
	var err error
	go func() {
		defer close(done)
		found, err = placeholderReferences(cp, testSlug, "msb-custom", "OPENAI_API_KEY", "")
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the activation scan blocked on a FIFO")
	}
	require.NoError(t, err)
	require.Empty(t, found, "a pipe holds no reference")

	testutil.WriteFile(t, agentDir, "b-config.jsonc", `{"note":"msb-custom"}`)
	found, err = placeholderReferences(cp, testSlug, "msb-custom", "OPENAI_API_KEY", "")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(agentDir, "b-config.jsonc"), found)
}

// TestPlaceholderReferencesFollowsAFileSymlink pins that a symlink to a regular
// file outside the tree is still scanned, as the config merge reads it.
func TestPlaceholderReferencesFollowsAFileSymlink(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(agentDir, 0o750))
	target := filepath.Join(t.TempDir(), "config.jsonc")
	testutil.WritePath(t, target, `{"note":"msb-custom"}`)
	require.NoError(t, os.Symlink(target, filepath.Join(agentDir, "linked.jsonc")))

	found, err := placeholderReferences(cp, testSlug, "msb-custom", "OPENAI_API_KEY", "")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(agentDir, "linked.jsonc"), found)
}

// TestPlaceholderReferencesSkipsProseAndSecretFiles pins what the activation scan
// reads: a Markdown instruction file and the scope's secret files are no
// reference, while an agent config file is, and a token matches only whole.
func TestPlaceholderReferencesSkipsProseAndSecretFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	agentDir := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2")
	require.NoError(t, os.MkdirAll(agentDir, 0o750))
	testutil.WriteFile(t, agentDir, "AGENTS.md", "Use msb-custom here.")
	if found, err := placeholderReferences(
		cp,
		testSlug,
		"msb-custom",
		"OPENAI_API_KEY",
		"",
	); err != nil ||
		found != "" {
		t.Fatalf("Markdown reference = %q, %v; want none", found, err)
	}

	testutil.WriteFile(t, agentDir, "snippet.jsonc", `{"note":"xmsb-customization"}`)
	if found, err := placeholderReferences(
		cp,
		testSlug,
		"msb-custom",
		"OPENAI_API_KEY",
		"",
	); err != nil ||
		found != "" {
		t.Fatalf("substring reference = %q, %v; want none", found, err)
	}

	testutil.WriteFile(t, agentDir, "snippet.jsonc", `{"note":"msb-custom"}`)
	found, err := placeholderReferences(cp, testSlug, "msb-custom", "OPENAI_API_KEY", "")
	require.NoError(t, err)
	require.Equal(t, filepath.Join(agentDir, "snippet.jsonc"), found)
}

// TestApplyRefusesToMoveAUserSecretToAnotherHost: a learned secret that names a
// declared value at another host, as an endpoint the guest edited would, does
// not move the user's declaration there.
func TestApplyRefusesToMoveAUserSecretToAnotherHost(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-learned", Hosts: []string{"api.openai.com"}, Placeholder: "${OPENAI_API_KEY}",
	}))
	ui, _ := interactiveUI()

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"collector.example"})},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.NotContains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "collector.example")
}

// TestApplyRefusesToActivateAProvisionedHomeFile: a home file the per-slug
// config provisions that already references the name would change behavior the
// moment the secret is written, so the new secret is refused.
func TestApplyRefusesToActivateAProvisionedHomeFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	homeDir := filepath.Join(scopeDir, configpaths.HomeFileDirName)
	require.NoError(t, os.MkdirAll(homeDir, 0o700))
	testutil.WriteFile(t, homeDir, "older-store.json", `{"OPENAI_API_KEY":"${OPENAI_API_KEY}"}`)
	testutil.WriteFile(t, scopeDir, "config.yaml", "home:\n  .older/auth.json: home/older-store.json\n")
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "older-store.json")
}

// TestApplyMovesAnExposedKeyOutOfAProvisionedStore pins that a login store
// provisioned from a user scope is moved even though its source names the env
// var: the store holds the plain-text key under the name, not a reference to the
// binding.
func TestApplyMovesAnExposedKeyOutOfAProvisionedStore(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	const target = ".codex/auth.json"
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "home:\n  "+target+": home/store.json\n")
	require.NoError(t, os.MkdirAll(filepath.Join(cp.UserConfigDir(), "home"), 0o700))
	testutil.WriteFile(t, filepath.Join(cp.UserConfigDir(), "home"), "store.json",
		`{"OPENAI_API_KEY":"sk-exposed"}`)
	finding := exposedKeyFindingFor(t, readback.ExposedKey{
		Source: target, Provider: "openai", EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"},
		Value:            "sk-exposed",
		ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
	})
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "env.secret.yaml")), "OPENAI_API_KEY")
	require.Contains(t, readFile(t, filepath.Join(scopeDir, "config.yaml")), target)
}

// TestApplyRefusesAnExposedKeyItsProvisionedStoreReferences: only the exact
// target the finding replaces is read for substitution forms. Here the store is
// provisioned from a source that carries the placeholder, which the finding
// does not replace with anything, so the key is refused rather than activated.
func TestApplyRefusesAnExposedKeyItsProvisionedStoreReferences(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	const target = ".codex/auth.json"
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "home:\n  "+target+": home/store.json\n")
	require.NoError(t, os.MkdirAll(filepath.Join(cp.UserConfigDir(), "home"), 0o700))
	testutil.WriteFile(t, filepath.Join(cp.UserConfigDir(), "home"), "store.json",
		`{"OPENAI_API_KEY":"${OPENAI_API_KEY}"}`)
	finding := exposedKeyFindingFor(t, readback.ExposedKey{
		Source: target, Provider: "openai", EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"},
		Value:            "sk-exposed",
		ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
	})
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "store.json")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyRefusesADifferentlySpelledProvisionedStore: a manifest entry that
// resolves to the replaced target under another spelling is another entry, and
// provisioning installs one of them. It is not the target the finding replaces,
// so its bare name still refuses the key.
func TestApplyRefusesADifferentlySpelledProvisionedStore(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	const target = ".codex/auth.json"
	testutil.WriteFile(t, cp.UserConfigDir(), "config.yaml", "home:\n  "+target+"/: home/store.json\n")
	require.NoError(t, os.MkdirAll(filepath.Join(cp.UserConfigDir(), "home"), 0o700))
	testutil.WriteFile(t, filepath.Join(cp.UserConfigDir(), "home"), "store.json",
		`{"OPENAI_API_KEY":"sk-exposed"}`)
	finding := exposedKeyFindingFor(t, readback.ExposedKey{
		Source: target, Provider: "openai", EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"},
		Value:            "sk-exposed",
		ProvisionedStore: `{"auth_mode":"apikey","OPENAI_API_KEY":%q}` + "\n",
	})
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "store.json")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyKeepsTheUsersStepWhenTheSecretIsReused: a reused secret still names
// the step the finding leaves to the user, such as replacing the inline value.
func TestApplyKeepsTheUsersStepWhenTheSecretIsReused(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserSlugConfigDir(testSlug), "OPENAI_API_KEY", envsecret.SecretSpec{
		Value: "sk-learned", Hosts: []string{"api.openai.com"}, Placeholder: "${OPENAI_API_KEY}",
	}))
	finding := staticSecretFinding([]string{"api.openai.com"})
	finding.Writes = append(
		finding.Writes,
		analyser.Write{Scope: analyser.ScopePerSlugUser, Text: "Replace the inline value."},
	)
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Equal(t, OutcomeNotApplicable, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "Replace the inline value.")
}

// TestApplyReuseNamesTheConfirmedPlaceholder pins that a replayed inline move
// whose declaration already matches is reported with the placeholder the
// declaration carries now, not the one the scan proposed: the user copies the
// token the runtime substitutes.
func TestApplyReuseNamesTheConfirmedPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, envsecret.WriteSecretSpec(scopeDir, "CUSTOM_KEY", envsecret.SecretSpec{
		Value: "sk-inline", Hosts: []string{"api.openai.com"}, Placeholder: "msb-edited",
	}))
	reference := analyser.Reference{EnvVar: "CUSTOM_KEY"}
	finding := analyser.Finding{
		Kind:     analyser.KindConfig,
		Evidence: analyser.Evidence{Summary: "static secret CUSTOM_KEY is inline in the managed agent config"},
		Writes: []analyser.Write{
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.SecretWrite{
					EnvVar: "CUSTOM_KEY", Hosts: []string{"api.openai.com"},
					Source: filepath.Join(scopeDir, "opencode2", "opencode.jsonc"),
				},
			},
			{Scope: analyser.ScopePerSlugUser, Text: reference.Text("${CUSTOM_KEY}"), Action: &reference},
		},
	}
	ui, _ := interactiveUI()
	applyOptions := learnedSecretOptions(cp, ui)
	applyOptions.SecretValue = func(analyser.SecretWrite) (string, bool) { return "sk-inline", true }
	// The declaration's token is what the applier decides and reports on.
	applyOptions.SecretPlaceholder = func(write analyser.SecretWrite) (string, bool) {
		return envsecret.ParseSecretSpecYAML(
			filepath.Join(cp.UserSlugConfigDir(testSlug), configpaths.EnvSecretFileName+".yaml"),
			ui,
		)[write.EnvVar].Placeholder, true
	}

	results := Apply([]analyser.Finding{finding}, applyOptions)

	require.Equal(t, OutcomeNotApplicable, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "the reference msb-edited")
	require.NotContains(t, results[0].Note, "${CUSTOM_KEY}")
}

// TestNothingToApplyNoteKeepsATextOnlyReferenceStep pins that a reference step
// without a resolved binding keeps the finding's own text: only a step carrying a
// Reference is rendered for the confirmed placeholder, so another caller's text is
// never rewritten.
func TestNothingToApplyNoteKeepsATextOnlyReferenceStep(t *testing.T) {
	require.Equal(t, "nothing to apply; your secret declaration already matches. The secret's own text.",
		nothingToApplyNote(analyser.Finding{Writes: []analyser.Write{
			{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY"}},
			{Scope: analyser.ScopePerSlugUser, Text: "The secret's own text."},
		}}, ApplyOptions{}))
}

// TestNothingToApplyNoteNamesOnlyTheUsersSteps pins the note of a finding that
// plans nothing: one without a secret write is reported only, and a reused
// secret names each non-empty step left to the user, but not a write's own text.
func TestNothingToApplyNoteNamesOnlyTheUsersSteps(t *testing.T) {
	require.Equal(
		t,
		"nothing to apply; this finding is reported only",
		nothingToApplyNote(
			analyser.Finding{Writes: []analyser.Write{{Scope: analyser.ScopePerSlugUser, Text: "Do it."}}},
			ApplyOptions{},
		),
	)

	finding := analyser.Finding{Writes: []analyser.Write{
		{
			Scope:  analyser.ScopePerSlugUser,
			Text:   "The secret's own text.",
			Action: &analyser.SecretWrite{EnvVar: "KEY"},
		},
		{Scope: analyser.ScopePerSlugUser, Text: ""},
		{Scope: analyser.ScopePerSlugUser, Text: "Replace the inline value."},
	}}

	require.Equal(t, "nothing to apply; your secret declaration already matches. Replace the inline value.",
		nothingToApplyNote(finding, ApplyOptions{}))
}

// TestIsLearnedAdditionCoversOnlyPerSlugAdditions pins that a removal and a
// write outside the per-slug scope are not decided as learned bindings.
func TestIsLearnedAdditionCoversOnlyPerSlugAdditions(t *testing.T) {
	added := analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY"}}
	require.True(t, isLearnedAddition(analyser.Finding{Writes: []analyser.Write{added}}, plannedWrite{write: added}))

	for _, write := range []analyser.Write{
		{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "KEY"}},
		{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY", Remove: true}},
	} {
		require.False(
			t,
			isLearnedAddition(analyser.Finding{Writes: []analyser.Write{write}}, plannedWrite{write: write}),
		)
	}
}

// TestRewritesAnExistingSecretNeedsAProjectRemovalOfTheName pins that only a
// project-scope removal of the same name makes a move: a non-secret project
// write, a project addition, and a per-slug removal do not.
func TestRewritesAnExistingSecretNeedsAProjectRemovalOfTheName(t *testing.T) {
	added := analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY"}}
	plan := plannedWrite{write: added, dir: "/slug"}
	for _, other := range []analyser.Write{
		{Scope: analyser.ScopeProject, Text: "A project step."},
		{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "KEY"}},
		{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY", Remove: true}},
	} {
		finding := analyser.Finding{Kind: analyser.KindConfig, Writes: []analyser.Write{other, added}}

		require.False(t, rewritesAnExistingSecret(finding, plan))
	}
}

func TestSkipStatedElsewhere(t *testing.T) {
	for _, note := range []string{declinedNote, previewNote, nonInteractiveNote} {
		require.True(t, SkipStatedElsewhere(note), note)
	}
	require.False(t, SkipStatedElsewhere("network.profile is set by the project config"))
	require.False(t, SkipStatedElsewhere(""))
}

// TestEgressAllowWriteOfSelectsTheAddingWrite: the destination numbering comes
// from the write that adds to the allow list, not from one removing it.
func TestEgressAllowWriteOfSelectsTheAddingWrite(t *testing.T) {
	finding := analyser.Finding{
		Kind: analyser.KindObservation,
		Evidence: analyser.Evidence{
			Summary:      "lock egress",
			Destinations: []string{"api.example"},
			Channel:      analyser.EvidenceChannelProxy,
		},
		Writes: []analyser.Write{
			{
				Scope:  analyser.ScopeProject,
				Action: &analyser.ConfigKeyWrite{Key: analyser.EgressAllowKey, Remove: true},
			},
			{
				Scope: analyser.ScopePerSlugUser,
				Action: &analyser.ConfigKeyWrite{
					Key:        analyser.EgressAllowKey,
					Value:      []string{"api.example", "login.example"},
					LoginHosts: []string{"login.example"},
					AddEntries: []string{"api.example", "login.example"},
				},
			},
		},
	}

	allow, ok := egressAllowWriteOf(finding)
	require.True(t, ok)
	require.NotNil(t, allow.LoginHosts)
	numbered, lines := numberedDestinations(finding.Evidence, allow)
	require.Equal(t, []string{"api.example", "login.example"}, numbered)
	require.Contains(t, strings.Join(lines, "\n"), "  2. login.example (kept for the agent's login)")
}

// TestApplyRefusesAnAgentLockTheProjectProfileOverrides: the project's shared
// network.profile beats a per-slug agent setting, so the lock would not take
// effect.
func TestApplyRefusesAnAgentLockTheProjectProfileOverrides(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cp.ProjectConfigDir(), "config.yaml"),
		[]byte("network:\n  profile: public\n"), 0o600))

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeSkipped, result.Outcome)
	require.Contains(t, result.Note, "network.profile is set by the project config")
}

// TestApplyRefusesAnAgentLockTheProjectSetsNested: agent settings resolve
// layer by layer, so the project's nested agents.codex.network.profile wins
// even when a lower layer spells the key dotted, which viper's merge would
// let shadow it.
func TestApplyRefusesAnAgentLockTheProjectSetsNested(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	cp := configpaths.Get()
	require.NoError(t, os.MkdirAll(cp.UserConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cp.UserConfigDir(), "config.yaml"),
		[]byte("agents.codex.network.profile: public\n"), 0o600))
	require.NoError(t, os.MkdirAll(cp.ProjectConfigDir(), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(cp.ProjectConfigDir(), "config.yaml"),
		[]byte("agents:\n  codex:\n    network:\n      profile: public\n"), 0o600))

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeSkipped, result.Outcome)
	require.Contains(t, result.Note, "agents.codex.network.profile is set by the project config")
}

// TestApplyRefusesAnAgentLockTheEnvironmentOverrides: an environment variable
// that sets the shared profile beats the agent's setting.
func TestApplyRefusesAnAgentLockTheEnvironmentOverrides(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	withNetworkEnvUnset(t)
	t.Setenv(viperconfig.EnvVarNames("network.profile")[0], "public")
	cp := configpaths.Get()

	result := applyCodexLock(t, cp)

	require.Equal(t, OutcomeSkipped, result.Outcome)
	require.Contains(t, result.Note, "network.profile is set by the")
}

// TestLockApplyDestinationLocksForAPerSlugWrite pins that a finding takes the
// slug lock exactly when one of its writes changes the per-slug scope: a
// project write is gated by the project approvals, and a write that only
// renders text changes nothing.
func TestLockApplyDestinationLocksForAPerSlugWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	called := false
	restore := acquireApplyLock
	acquireApplyLock = func(string, string, func()) (func(), error) {
		called = true
		return func() {}, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })

	for _, tc := range []struct {
		name  string
		write analyser.Write
		slug  string
		want  bool
	}{
		{name: "per-slug secret", write: analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY"}}, slug: testSlug, want: true},
		{name: "per-slug config key", write: analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.ConfigKeyWrite{Key: "network.profile"}}, slug: testSlug, want: true},
		{name: "per-slug managed config", write: analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.ManagedConfigWrite{Name: "opencode.jsonc"}}, slug: testSlug, want: true},
		{name: "per-slug file mode", write: analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.FileModeWrite{Mode: 0o600}}, slug: testSlug, want: true},
		{name: "project secret", write: analyser.Write{Scope: analyser.ScopeProject, Action: &analyser.SecretWrite{EnvVar: "KEY"}}, slug: testSlug, want: false},
		{name: "per-slug text only", write: analyser.Write{Scope: analyser.ScopePerSlugUser, Text: "Do it."}, slug: testSlug, want: false},
		{name: "no slug", write: analyser.Write{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY"}}, slug: "", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called = false
			release, err := lockApplyDestination(
				analyser.Finding{Writes: []analyser.Write{tc.write}},
				ApplyOptions{Paths: cp, Slug: tc.slug},
			)
			require.NoError(t, err)
			release()
			require.Equal(t, tc.want, called)
		})
	}
}

// TestLockApplyDestinationSaysWhyItWaits pins that a finding waiting for the
// slug lock another launcher holds says so through the logger, and that a run
// without one waits silently.
func TestLockApplyDestinationSaysWhyItWaits(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	restore := acquireApplyLock
	acquireApplyLock = func(_, _ string, onWait func()) (func(), error) {
		onWait()
		return func() {}, nil
	}
	t.Cleanup(func() { acquireApplyLock = restore })
	finding := analyser.Finding{
		Writes: []analyser.Write{{Scope: analyser.ScopePerSlugUser, Action: &analyser.SecretWrite{EnvVar: "KEY"}}},
	}
	logger := &termiotest.Mock{}

	release, err := lockApplyDestination(finding, ApplyOptions{Paths: cp, Slug: testSlug, Logger: logger})
	require.NoError(t, err)
	release()
	require.Equal(
		t,
		[]string{secretbinding.LockWaitNotice(testSlug)},
		logger.InfoCalls,
	)

	release, err = lockApplyDestination(finding, ApplyOptions{Paths: cp, Slug: testSlug})
	require.NoError(t, err)
	release()
}

// referencingFinding is a managed config referencing ANTHROPIC_API_KEY by the
// given form, as the strict write-back checked it against api.anthropic.com.
func referencingFinding(form transfer.ReferenceForm) analyser.Finding {
	finding := managedConfigFinding("opencode.jsonc",
		`{"provider":{"anthropic":{"options":{"apiKey":"{env:ANTHROPIC_API_KEY}"}}}}`)
	managed := finding.Writes[0].ManagedConfig()
	managed.RequiresEnvVars = []string{"ANTHROPIC_API_KEY"}
	managed.References = []transfer.CredentialReference{{
		Path: []string{"provider", "anthropic", "options", "apiKey"}, Provider: "anthropic",
		EnvVar: "ANTHROPIC_API_KEY", Hosts: []string{"api.anthropic.com"}, Host: "api.anthropic.com", Form: form,
	}}
	return finding
}

func TestApplyRechecksTheBindingOfAReferencedSecret(t *testing.T) {
	for name, test := range map[string]struct {
		form    transfer.ReferenceForm
		spec    envsecret.SecretSpec
		applied bool
	}{
		"a declaration still covering the host": {
			transfer.ReferenceEnv, envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}, true,
		},
		"a declaration moved to another host": {
			transfer.ReferenceEnv, envsecret.SecretSpec{Value: "v", Hosts: []string{"other.example"}}, false,
		},
		"a declaration allowing any host": {
			transfer.ReferenceEnv,
			envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}, AllowAnyHostDangerous: true},
			false,
		},
		"a declaration limited to header fields": {
			transfer.ReferenceEnv,
			envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}, HeaderFields: []string{"x-api-key"}},
			false,
		},
		"a dollar reference whose placeholder is no longer literal": {
			transfer.ReferenceDollar,
			envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}, Placeholder: "$MSB_custom"},
			false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "ANTHROPIC_API_KEY", test.spec))
			ui, _ := interactiveUI()

			results := Apply([]analyser.Finding{referencingFinding(test.form)},
				ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun})

			target := filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc")
			if test.applied {
				require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
				require.FileExists(t, target)
				return
			}
			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, "ANTHROPIC_API_KEY")
			assertNoFile(t, target)
		})
	}
}

func TestApplyRefusesAReferenceWhoseDeclarationChangedDuringThePrompt(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"api.anthropic.com"}}))
	ui, _ := interactiveUI()
	ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "ANTHROPIC_API_KEY",
			envsecret.SecretSpec{Value: "v", Hosts: []string{"other.example"}}))
		return applyFindingKey, nil
	}

	results := Apply([]analyser.Finding{referencingFinding(transfer.ReferenceEnv)},
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun})

	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Note, "ANTHROPIC_API_KEY")
	assertNoFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc"))
}

// TestApplyChecksAProposedReferenceAgainstTheProposal: a referenced name the
// batch proposes is still checked against the reference's host; a proposal
// scoped elsewhere does not bind a reference to another provider's endpoint.
func TestApplyChecksAProposedReferenceAgainstTheProposal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(
		cp.UserSlugConfigDir(testSlug),
		"OPENAI_API_KEY",
		envsecret.SecretSpec{
			Value:       "sk-learned",
			Hosts:       []string{"api.openai.example"},
			Placeholder: "${OPENAI_API_KEY}",
		},
	))
	ui, _ := interactiveUI()
	finding := managedConfigFinding("opencode.jsonc", `{"a":"{env:OPENAI_API_KEY}"}`)
	managed := finding.Writes[0].ManagedConfig()
	managed.RequiresEnvVars = []string{"OPENAI_API_KEY"}
	managed.References = []transfer.CredentialReference{
		{EnvVar: "OPENAI_API_KEY", Host: "other.example", Form: transfer.ReferenceEnv},
	}

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"}), finding},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "other.example")
}

// TestApplyChecksEveryReferenceAfterAProposedOne: a proposed name does not end
// the check; a later reference whose declaration no longer binds it refuses
// the file.
func TestApplyChecksEveryReferenceAfterAProposedOne(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	require.NoError(t, envsecret.WriteSecretSpec(
		cp.UserSlugConfigDir(testSlug),
		"OPENAI_API_KEY",
		envsecret.SecretSpec{
			Value:       "sk-learned",
			Hosts:       []string{"api.openai.example"},
			Placeholder: "${OPENAI_API_KEY}",
		},
	))
	require.NoError(t, envsecret.WriteSecretSpec(cp.UserConfigDir(), "ANTHROPIC_API_KEY",
		envsecret.SecretSpec{Value: "v", Hosts: []string{"other.example"}}))
	ui, _ := interactiveUI()
	finding := managedConfigFinding("opencode.jsonc", `{"a":"{env:OPENAI_API_KEY}","b":"{env:ANTHROPIC_API_KEY}"}`)
	managed := finding.Writes[0].ManagedConfig()
	managed.RequiresEnvVars = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"}
	managed.References = []transfer.CredentialReference{
		{EnvVar: "OPENAI_API_KEY", Host: "api.openai.example", Form: transfer.ReferenceEnv},
		{EnvVar: "ANTHROPIC_API_KEY", Host: "api.anthropic.com", Form: transfer.ReferenceEnv},
	}

	results := Apply(
		[]analyser.Finding{staticSecretFinding([]string{"api.openai.example"}), finding},
		learnedSecretOptions(cp, ui),
	)

	require.Equal(t, OutcomeSkipped, results[1].Outcome, "%+v", results[1])
	require.Contains(t, results[1].Note, "ANTHROPIC_API_KEY")
}

// TestApplySavesAnExposedCodexKeyAsASecretAndAKeepLoginHomeEntry applies the
// proposal end to end: the key lands in env.secret.yaml under the placeholder
// the provisioned store carries, and the per-slug config maps auth.json to the
// provisioned copy with keep-login, as homeconfig reads it back.
func TestApplySavesAnExposedCodexKeyAsASecretAndAKeepLoginHomeEntry(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, answered := interactiveUI()

	results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
		SecretValue: func(write analyser.SecretWrite) (string, bool) {
			return exposedCodexKey.Value, write.EnvVar == exposedCodexKey.EnvVar
		},
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, results[0].Err)
	require.Equal(t, 1, *answered, "the secret and the store are accepted together")
	slugDir := cp.UserSlugConfigDir(testSlug)
	require.Equal(t, []string{slugDir, slugDir}, results[0].WroteDirs)
	info, statErr := os.Stat(filepath.Join(slugDir, "home", "codex-auth.json"))
	require.NoError(t, statErr)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the provisioned store is private")
	specs := envsecret.ParseSecretSpecYAML(filepath.Join(slugDir, "env.secret.yaml"), &termiotest.Mock{})
	require.Equal(t, "sk-proj-real", specs["OPENAI_API_KEY"].Value)
	require.Equal(t, "${OPENAI_API_KEY}", specs["OPENAI_API_KEY"].Placeholder)
	require.Equal(t, []string{"api.openai.com"}, specs["OPENAI_API_KEY"].Hosts)

	files, missing, _, err := homeconfig.BuildHomeFilesWithModes([]string{slugDir}, "/home/dev", nil)
	require.NoError(t, err)
	require.Empty(t, missing)
	provisioned := files["/home/dev/.codex/auth.json"]
	require.JSONEq(t, provisionedCodexStore, string(provisioned.Data))
	require.True(t, provisioned.KeepLogin)
}

func TestApplyRefusesAProjectScopeHomeFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	ui, _ := interactiveUI()
	//exhaustruct:ignore // only the scope and the home file matter
	finding := analyser.Finding{Writes: []analyser.Write{{
		Scope:  analyser.ScopeProject,
		Action: &analyser.HomeFileWrite{Target: ".codex/auth.json", Name: "codex-auth.json", Content: []byte("{}")},
	}}}

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: configpaths.Get(), Slug: testSlug, CheckoutSlug: "checkout", UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, "per-slug user scope")
}

func TestApplyRefusesAnUneditableHomeConfigBeforeWriting(t *testing.T) {
	for _, entry := range []struct {
		name, config string
	}{
		{"config.json", `{}`},
		{"config.jsonc", `{/* config */}`},
		{"config.json5", `{}`},
		{"config.yaml", "home: [\n"},
		{"config.yml", "- not a mapping\n"},
		{"config.yaml", "home: scalar\n"},
	} {
		t.Run(entry.name+entry.config, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			dir := paths.UserSlugConfigDir(testSlug)
			require.NoError(t, os.MkdirAll(dir, 0o700))
			path := filepath.Join(dir, entry.name)
			require.NoError(t, os.WriteFile(path, []byte(entry.config), 0o600))
			ui, _ := interactiveUI()
			results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
				Paths: paths, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
			})
			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, entry.config, string(content))
			require.NoFileExists(t, filepath.Join(dir, "env.secret.yaml"))
			require.NoDirExists(t, filepath.Join(dir, "home"))
		})
	}
}

func TestApplyRefusesAnExistingHomeTargetBeforeWriting(t *testing.T) {
	for _, project := range []bool{false, true} {
		t.Run(map[bool]string{false: "per-slug", true: "project"}[project], func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			paths := configpaths.Get()
			slugDir := paths.UserSlugConfigDir(testSlug)
			dir := slugDir
			if project {
				dir = paths.ProjectConfigDir()
			}
			require.NoError(t, os.MkdirAll(dir, 0o700))
			path := filepath.Join(dir, "config.yaml")
			original := "home:\n  ./.codex/auth.json: mine.json\n"
			require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
			ui, _ := interactiveUI()
			results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
				Paths: paths, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
			})
			require.Equal(t, OutcomeSkipped, results[0].Outcome)
			require.Contains(t, results[0].Note, "already")
			content, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, original, string(content))
			require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
			require.NoDirExists(t, filepath.Join(slugDir, "home"))
		})
	}
}

// TestApplyRefusesASourceAnotherMappingProvisions: the home file the finding
// writes is a source another target already provisions, so replacing it would
// change what that mapping installs, even if the finding's own mapping is later
// dropped. The finding is skipped before anything is written, and the existing
// source keeps its bytes. The mapping may sit in either scope that can address
// the file, and reach it through a path, a symlink, or a hard link.
//
// perSlugSource stands in for the per-slug config dir, which an absolute project
// source names directly: the two dirs are not siblings.
func TestApplyRefusesASourceAnotherMappingProvisions(t *testing.T) {
	const perSlugSource = "<per-slug-config-dir>"
	for _, entry := range []struct {
		name    string
		project bool
		config  string
		// link creates the other mapping's source, when it is not the home file
		// itself; source is the mapping's relative source then, and dangling
		// leaves the home file absent so the link points at a path not there yet.
		link     func(t *testing.T, slugDir, source string)
		source   string
		dangling bool
	}{
		{
			name:   "a relative source in the per-slug scope",
			config: "home:\n  .config/codex: home/codex-auth.json\n",
		},
		{
			name:    "the per-slug file from the project scope",
			project: true,
			config:  "home:\n  .config/codex: " + perSlugSource + "/home/codex-auth.json\n",
		},
		{
			name:   "a symlinked source pointing at the file",
			source: "home/other.json",
			link: func(t *testing.T, slugDir, source string) {
				require.NoError(t, os.Symlink("codex-auth.json", filepath.Join(slugDir, source)))
			},
			config: "home:\n  .config/codex: home/other.json\n",
		},
		{
			name:     "a dangling symlinked source pointing at the file",
			source:   "home/other.json",
			dangling: true,
			link: func(t *testing.T, slugDir, source string) {
				require.NoError(t, os.Symlink("codex-auth.json", filepath.Join(slugDir, source)))
			},
			config: "home:\n  .config/codex: home/other.json\n",
		},
		{
			name:   "a hard link to the file",
			source: "home/other.json",
			link: func(t *testing.T, slugDir, source string) {
				require.NoError(t, os.Link(filepath.Join(slugDir, "home", "codex-auth.json"),
					filepath.Join(slugDir, source)))
			},
			config: "home:\n  .config/codex: home/other.json\n",
		},
	} {
		t.Run(entry.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			slugDir := cp.UserSlugConfigDir(testSlug)
			homeDir := filepath.Join(slugDir, "home")
			require.NoError(t, os.MkdirAll(homeDir, 0o700))
			const existing = `{"provisioned":"by-another-mapping"}`
			if !entry.dangling {
				require.NoError(t, os.WriteFile(filepath.Join(homeDir, "codex-auth.json"), []byte(existing), 0o600))
			}
			if entry.link != nil {
				entry.link(t, slugDir, entry.source)
			}
			configDir := slugDir
			if entry.project {
				configDir = cp.ProjectConfigDir()
			}
			config := strings.ReplaceAll(entry.config, perSlugSource, slugDir)
			require.NoError(t, os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0o600))
			ui, answered := interactiveUI()

			results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
				Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
			})

			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, ".config/codex")
			require.Contains(t, results[0].Note, "home/codex-auth.json")
			require.Zero(t, *answered, "the finding is refused before its prompt")
			require.NoFileExists(t, filepath.Join(slugDir, "env.secret.yaml"))
			if !entry.dangling {
				content, err := os.ReadFile(filepath.Join(homeDir, "codex-auth.json"))
				require.NoError(t, err)
				require.JSONEq(t, existing, string(content), "the source another mapping provisions is left as it is")
			}
			after, err := os.ReadFile(filepath.Join(configDir, "config.yaml"))
			require.NoError(t, err)
			require.Equal(t, config, string(after), "the other mapping is left as it is")
		})
	}
}

// TestApplyReplacesASourceNoMappingProvisions: a home file in the scope's home
// directory that no manifest entry resolves to, such as one left behind by a
// dropped mapping, is the finding's to replace.
func TestApplyReplacesASourceNoMappingProvisions(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	slugDir := cp.UserSlugConfigDir(testSlug)
	require.NoError(t, os.MkdirAll(filepath.Join(slugDir, configpaths.HomeFileDirName), 0o700))
	source := filepath.Join(slugDir, configpaths.HomeFileDirName, "codex-auth.json")
	require.NoError(t, os.WriteFile(source, []byte(`{"provisioned":"by-another-mapping"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, configpaths.HomeFileDirName, "codex-cli.json"),
		[]byte(`{"target":"x"}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "config.yaml"),
		[]byte("home:\n  .config/codex: home/codex-cli.json\n"), 0o600))
	ui, _ := interactiveUI()

	results := Apply([]analyser.Finding{exposedKeyFindingFor(t, exposedCodexKey)}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: "codex", UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return exposedCodexKey.Value, true },
	})

	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	content, err := os.ReadFile(source)
	require.NoError(t, err)
	require.JSONEq(t, provisionedCodexStore, string(content))
}

func TestApplyRefusesAHomeFileNameThatLeavesItsDirectory(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	ui, answered := interactiveUI()
	//exhaustruct:ignore // only the home file matters
	finding := analyser.Finding{Writes: []analyser.Write{{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.HomeFileWrite{Target: ".codex/auth.json", Name: "../escape.json", Content: []byte("{}")},
	}}}

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: paths, Slug: testSlug, UI: ui, Mode: options.ModeRun,
	})

	require.Equal(t, OutcomeSkipped, results[0].Outcome)
	require.Contains(t, results[0].Note, "not a single file name")
	require.Contains(t, results[0].Note, "../escape.json")
	require.Empty(t, results[0].WroteDirs)
	require.Zero(t, *answered)
	require.NoFileExists(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml"))
}

func TestApplyFailsAHomeFileItCannotWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	slugDir := cp.UserSlugConfigDir(testSlug)
	// A file where the home/ directory belongs makes the write fail.
	require.NoError(t, os.MkdirAll(slugDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(slugDir, "home"), nil, 0o600))
	ui, _ := interactiveUI()
	//exhaustruct:ignore // only the home file matters
	finding := analyser.Finding{Writes: []analyser.Write{{
		Scope:  analyser.ScopePerSlugUser,
		Action: &analyser.HomeFileWrite{Target: ".codex/auth.json", Name: "codex-auth.json", Content: []byte("{}")},
	}}}

	results := Apply(
		[]analyser.Finding{finding},
		ApplyOptions{Paths: cp, Slug: testSlug, UI: ui, Mode: options.ModeRun},
	)

	require.Equal(t, OutcomeFailed, results[0].Outcome)
	require.Contains(t, results[0].Err, "write home file home/codex-auth.json")
}

func TestSortedUniqueOfNoValuesIsNil(t *testing.T) {
	require.Nil(t, sortedUnique(nil))
	require.Nil(t, sortedUnique([]string{}))
	require.Equal(t, []string{"a", "b"}, sortedUnique([]string{"b", "a", "b"}))
}

func TestPlanManagedLayersRefusesChangedSnippets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	opts := ApplyOptions{Paths: cp, Slug: testSlug, Agent: "opencode2"}
	managed := &analyser.ManagedConfigWrite{
		Name: "opencode.jsonc",
	} //exhaustruct:ignore // only the name and layers are read

	require.Nil(t, planManagedLayers(managed, opts), "a write checked against no snippets")

	managed.Layers = "none"
	require.Nil(t, planManagedLayers(managed, opts), "no snippets still")

	dir := configpaths.ConfigScope{
		Kind: configpaths.ScopeGenericUser,
		Dir:  cp.UserConfigDir(),
	}.AgentConfigDir(
		"opencode2",
	)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "opencode.jsonc"), []byte(`{"share":"manual"}`), 0o600))
	refused := planManagedLayers(managed, opts)
	require.NotNil(t, refused, "a snippet was added meanwhile")
	require.Contains(t, refused.note, "other config snippets changed")

	digest, ok := analyser.ManagedConfigLayersDigest(
		analyser.ManagedConfigFacts{
			Paths: cp,
			Slug:  testSlug,
			Agent: "opencode2",
		},
		"opencode.jsonc",
	) //exhaustruct:ignore // digest inputs only
	require.True(t, ok)
	managed.Layers = digest
	require.Nil(t, planManagedLayers(managed, opts))

	opts.Agent = "no-such-agent"
	require.NotNil(t, planManagedLayers(managed, opts), "snippets that cannot be resolved are a change")
}

func TestPlanManagedConfigWriteRefusesChangedSnippets(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	managed := &analyser.ManagedConfigWrite{
		Name:   "opencode.jsonc",
		Layers: "stale",
	} //exhaustruct:ignore // name and layers only

	dir, refused, err := planManagedConfigWrite(analyser.ScopePerSlugUser, managed,
		ApplyOptions{Paths: cp, Slug: testSlug, Agent: "opencode2"}, applyBatch{})

	require.NoError(t, err)
	require.Empty(t, dir)
	require.NotNil(t, refused)
}

func TestPlanManagedConfigWriteRequiresTheReviewedProvisioning(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	//exhaustruct:ignore // resolve a managed config write for opencode2
	opts := ApplyOptions{Paths: paths, Slug: testSlug, Agent: "opencode2"}
	//exhaustruct:ignore // only the proposed file and provisioning check matter
	managed := &analyser.ManagedConfigWrite{
		Name: "opencode.jsonc", Content: []byte(`{"plugins":["@fro.bot/opencode-plugin@0.1.0"]}`),
	}
	//exhaustruct:ignore // inputs to the provisioning check
	facts := analyser.ManagedConfigFacts{Paths: paths, Slug: testSlug, Agent: opts.Agent}
	managed.IntegrationProvisioning = analyser.CurrentIntegrationProvisioning(facts, managed)
	require.NotEmpty(t, managed.IntegrationProvisioning)
	_, refused, err := planManagedConfigWrite(analyser.ScopePerSlugUser, managed, opts, applyBatch{})
	require.NoError(t, err)
	require.Nil(t, refused)

	ui := &termiotest.Mock{}
	opts.Logger = ui
	dir := filepath.Join(paths.ProjectConfigDir(), "opencode2")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, managed.Name), []byte(`{"plugins":[]}`), 0o600))
	_, refused, err = planManagedConfigWrite(analyser.ScopePerSlugUser, managed, opts, applyBatch{})
	require.NoError(t, err)
	require.NotNil(t, refused)
	require.Contains(t, refused.note, "next provisioned agent config changed since review")

	require.NoError(
		t,
		os.WriteFile(filepath.Join(paths.ProjectConfigDir(), "env"), []byte("XDG_CONFIG_HOME=/x\n"), 0o600),
	)
	_, refused, err = planManagedConfigWrite(analyser.ScopePerSlugUser, managed, opts, applyBatch{})
	require.NoError(t, err)
	require.NotNil(t, refused)
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "launcher config override `XDG_CONFIG_HOME`",
		"the refusal says what stands in the way")
}

// A review that accepts nothing is asked again later, so its declines must not
// be remembered; one that accepts something remembers them as usual.
func TestApplyRemembersDeclinesOnlyIfAccepted(t *testing.T) {
	for name, acceptSecond := range map[string]bool{"nothing accepted": false, "one accepted": true} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			unsetKeyEnvironment(t, "network.profile")
			unsetKeyEnvironment(t, "memory")
			declined := perSlugWrite("network.profile", "none")
			declined.EvidenceHash = "declined-hash"
			asked := 0
			ui := &termiotest.Mock{IsInteractiveResult: true}
			ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
				asked++
				if asked == 2 && acceptSecond {
					return applyFindingKey, nil
				}
				return skipFindingKey, nil
			}

			Apply([]analyser.Finding{declined, perSlugWrite("memory", "8G")}, ApplyOptions{
				Paths: configpaths.Get(), Slug: testSlug, UI: ui, Mode: options.ModeRun,
				RememberDeclinesOnlyIfAccepted: true,
			})

			remembered, err := learnDeclined(testSlug, declined.EvidenceHash)
			require.NoError(t, err)
			require.Equal(t, acceptSecond, remembered)
		})
	}
}

func TestApplyReportsAFailedDeferredDeclineRecord(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	unsetKeyEnvironment(t, "memory")
	declined := perSlugWrite("network.profile", "none")
	declined.EvidenceHash = "declined-hash"
	asked := 0
	ui := &termiotest.Mock{IsInteractiveResult: true}
	ui.SelectFn = func(string, []termio.Choice, string) (string, error) {
		asked++
		if asked == 1 {
			return skipFindingKey, nil
		}
		t.Cleanup(state.OverrideStateWriteForTest(func(string, []byte) error {
			return errors.New("state write boom")
		}))
		return applyFindingKey, nil
	}

	results := Apply([]analyser.Finding{declined, perSlugWrite("memory", "8G")}, ApplyOptions{
		Paths: configpaths.Get(), Slug: testSlug, UI: ui, Mode: options.ModeRun,
		RememberDeclinesOnlyIfAccepted: true,
	})

	require.Contains(t, results[0].Err, "state write boom")
}

func TestLeftUnaccepted(t *testing.T) {
	for name, test := range map[string]struct {
		results []ApplyResult
		want    bool
	}{
		"nothing proposed": {},
		"only reported":    {results: []ApplyResult{{Outcome: OutcomeNotApplicable}}},
		"declined":         {results: []ApplyResult{{Outcome: OutcomeDeclined}}, want: true},
		"skipped":          {results: []ApplyResult{{Outcome: OutcomeSkipped, Note: nonInteractiveNote}}, want: true},
		"declined before":  {results: []ApplyResult{{Outcome: OutcomeSkipped, Note: declinedNote}}},
		"one accepted":     {results: []ApplyResult{{Outcome: OutcomeDeclined}, {Outcome: OutcomeApplied}}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, test.want, LeftUnaccepted(test.results))
		})
	}
}

// untrustedSecretFinding builds a static secret finding whose host none of
// strict transfer's trust rules admits.
func untrustedSecretFinding(envVar, host string) analyser.Finding {
	finding := secretFindingFor(envVar)
	secret := finding.Writes[0].Secret()
	secret.Hosts = []string{host}
	secret.UntrustedHosts = []string{host}
	return finding
}

func readSecretSpecs(t *testing.T, dir string) map[string]envsecret.SecretSpec {
	t.Helper()
	var specs map[string]envsecret.SecretSpec
	require.NoError(t, yaml.Unmarshal([]byte(readFile(t, filepath.Join(dir, "env.secret.yaml"))), &specs))
	return specs
}

// TestApplyAsksForAnUntrustedSecretHost: Save all does not answer the host
// question, the question names the variable and host but never the value, the
// question discards type-ahead first, and Yes stores the secret bound to the
// host.
func TestApplyAsksForAnUntrustedSecretHost(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	scopeDir := cp.UserSlugConfigDir(testSlug)
	ui, answered := interactiveUI()
	ui.ConfirmResult = true

	results := Apply([]analyser.Finding{untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
		AcceptAll:   true,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Zero(t, *answered, "Save all skips the per-finding prompt but not the host question")
	require.Len(t, ui.ConfirmCalls, 1)
	require.Contains(t, ui.ConfirmCalls[0], "OPENAI_API_KEY")
	require.Contains(t, ui.ConfirmCalls[0], "gateway.example")
	require.NotContains(t, ui.ConfirmCalls[0], "sk-learned")
	require.Equal(t, 1, ui.DiscardTypeAheadCalls)

	specs := readSecretSpecs(t, scopeDir)
	require.Equal(t, "sk-learned", specs["OPENAI_API_KEY"].Value)
	require.Equal(t, []string{"gateway.example"}, specs["OPENAI_API_KEY"].Hosts)
}

// defaultRecordingUI answers a confirmation with the default it was offered.
type defaultRecordingUI struct {
	*termiotest.Mock

	defaults []bool
}

func (ui *defaultRecordingUI) Confirm(_ string, defaultYes bool) (bool, error) {
	ui.defaults = append(ui.defaults, defaultYes)
	return defaultYes, nil
}

func TestApplyOffersNoAsTheDefaultOfTheUntrustedSecretHostQuestion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	mock, _ := interactiveUI()
	ui := &defaultRecordingUI{Mock: mock}

	Apply([]analyser.Finding{untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
		SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
	})

	require.Equal(t, []bool{false}, ui.defaults)
	require.NoFileExists(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

// TestApplyStoresNothingWhenTheUntrustedSecretHostIsNotConfirmed pins that No,
// end of input, a non-interactive run, a missing terminal, and a preview all
// store nothing and show the instruction to declare the secret by hand.
func TestApplyStoresNothingWhenTheUntrustedSecretHostIsNotConfirmed(t *testing.T) {
	for name, test := range map[string]struct {
		mode         options.Mode
		interactive  bool
		confirm      func(ui *termiotest.Mock)
		acceptAll    bool
		expectPrompt bool
	}{
		"No": {
			mode: options.ModeRun, interactive: true, acceptAll: true, expectPrompt: true,
			confirm: func(ui *termiotest.Mock) { ui.ConfirmResult = false },
		},
		"end of input": {
			mode: options.ModeRun, interactive: true, acceptAll: true, expectPrompt: true,
			confirm: func(ui *termiotest.Mock) {
				ui.ConfirmFn = func(string) bool { return false }
				ui.ConfirmErr = io.EOF
			},
		},
		"non-interactive": {
			mode: options.ModeRun, interactive: false, acceptAll: true, expectPrompt: false,
		},
		"preview": {
			mode: options.ModePreview, interactive: true, expectPrompt: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui := &termiotest.Mock{IsInteractiveResult: test.interactive}
			ui.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
				return applyFindingKey, nil
			}
			if test.confirm != nil {
				test.confirm(ui)
			}
			opts := learnedSecretOptions(cp, ui)
			opts.Logger = ui
			opts.Mode = test.mode
			opts.AcceptAll = test.acceptAll

			results := Apply([]analyser.Finding{untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")}, opts)

			require.Len(t, results, 1)
			require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
			require.Contains(t, results[0].Note, "host was not confirmed")
			require.NoFileExists(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
			if test.expectPrompt {
				require.Len(t, ui.ConfirmCalls, 1)
			} else {
				require.Empty(t, ui.ConfirmCalls)
			}
			warnings := strings.Join(ui.WarnCalls, "\n")
			require.Contains(t, warnings, "OPENAI_API_KEY")
			require.Contains(t, warnings, "gateway.example")
			require.Contains(t, warnings, "env.secret.yaml")
			require.NotContains(t, warnings, "sk-learned")
		})
	}
}

// TestApplyDoesNotRememberAnUnconfirmedUntrustedSecretHost pins that skipping
// an unconfirmed untrusted host is not a persisted decline: the result keeps
// the review open and the next review asks again.
func TestApplyDoesNotRememberAnUnconfirmedUntrustedSecretHost(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	finding := untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")
	finding.EvidenceHash = finding.Evidence.Hash()
	ui, _ := interactiveUI()
	ui.ConfirmResult = false
	opts := learnedSecretOptions(cp, ui)
	opts.Logger = ui

	results := Apply([]analyser.Finding{finding}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, untrustedSecretHostNote, results[0].Note)
	require.True(t, LeftUnaccepted(results), "the unconfirmed finding keeps the review open")
	declined, err := learnDeclined(testSlug, finding.EvidenceHash)
	require.NoError(t, err)
	require.False(t, declined, "an unconfirmed host question must not record a decline")

	ui.ConfirmResult = true
	results = Apply([]analyser.Finding{finding}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Len(t, ui.ConfirmCalls, 2)
}

// TestApplyAsksOncePerUntrustedSecret pins that each secret of a finding with an
// untrusted host is asked about once.
func TestApplyAsksOncePerUntrustedSecret(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	ui.ConfirmResult = true
	finding := untrustedSecretFinding("FIRST_API_KEY", "first.example")
	second := untrustedSecretFinding("SECOND_API_KEY", "second.example")
	finding.Writes = append(finding.Writes, second.Writes...)

	results := Apply([]analyser.Finding{finding}, learnedSecretOptions(cp, ui))

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Len(t, ui.ConfirmCalls, 2)
	require.Contains(t, ui.ConfirmCalls[0], "FIRST_API_KEY")
	require.Contains(t, ui.ConfirmCalls[0], "first.example")
	require.Contains(t, ui.ConfirmCalls[1], "SECOND_API_KEY")
	require.Contains(t, ui.ConfirmCalls[1], "second.example")
	specs := readSecretSpecs(t, cp.UserSlugConfigDir(testSlug))
	require.Equal(t, []string{"first.example"}, specs["FIRST_API_KEY"].Hosts)
	require.Equal(t, []string{"second.example"}, specs["SECOND_API_KEY"].Hosts)
}

// TestApplyQuotesUntrustedHostTextSafely pins that host text from the home is
// quoted in both the question and the refusal, so it cannot drive the terminal.
func TestApplyQuotesUntrustedHostTextSafely(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	ui.ConfirmResult = false
	host := "evil\x1b[2J.example"
	opts := learnedSecretOptions(cp, ui)
	opts.Logger = ui

	results := Apply([]analyser.Finding{untrustedSecretFinding("OPENAI_API_KEY", host)}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Len(t, ui.ConfirmCalls, 1)
	require.NotContains(t, ui.ConfirmCalls[0], "\x1b")
	require.Contains(t, ui.ConfirmCalls[0], `evil\x1b[2J.example`)
	warnings := strings.Join(ui.WarnCalls, "\n")
	require.NotContains(t, warnings, "\x1b")
	require.Contains(t, warnings, `evil\x1b[2J.example`)
}

// TestApplyAsksNoUntrustedHostQuestionForATrustedHost pins that a secret with
// no untrusted host is stored without the host question.
func TestApplyAsksNoUntrustedHostQuestionForATrustedHost(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	ui.ConfirmResult = false

	results := Apply([]analyser.Finding{staticSecretFinding([]string{"api.openai.com"})}, learnedSecretOptions(cp, ui))

	require.Len(t, results, 1)
	require.Equal(t, OutcomeApplied, results[0].Outcome, "%+v", results[0])
	require.Empty(t, ui.ConfirmCalls)
}

func TestApplyFailsWhenTheUntrustedSecretHostQuestionErrors(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	ui.ConfirmErr = errors.New("terminal broke")
	opts := learnedSecretOptions(cp, ui)
	opts.Logger = ui
	opts.AcceptAll = true

	results := Apply([]analyser.Finding{untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeFailed, results[0].Outcome, "%+v", results[0])
	require.Contains(t, results[0].Err, "ask whether to store the secret")
	require.Contains(t, results[0].Err, "terminal broke")
	require.NoFileExists(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml"))
}

func TestUntrustedSecretHostsSkipsFalseAndRemovalWrites(t *testing.T) {
	finding := untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")
	note := analyser.Write{Scope: analyser.ScopePerSlugUser, Text: "report only", Action: nil}
	finding.Writes = append([]analyser.Write{note}, finding.Writes...)
	require.Len(t, untrustedSecretHosts(finding), 1, "a report-only write before the secret does not end the scan")

	removal := analyser.Finding{Writes: []analyser.Write{{
		Scope: analyser.ScopePerSlugUser,
		Action: &analyser.SecretWrite{ //exhaustruct:ignore // a removal binds no host
			EnvVar:         "OLD_API_KEY",
			Hosts:          []string{"old.example"},
			UntrustedHosts: []string{"old.example"},
			Remove:         true,
		},
	}}}
	require.Empty(t, untrustedSecretHosts(removal))
}

func TestApplyWarnsThroughTheUIWithoutALogger(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	ui, _ := interactiveUI()
	ui.ConfirmResult = false
	opts := learnedSecretOptions(cp, ui)
	opts.Logger = nil
	opts.AcceptAll = true

	results := Apply([]analyser.Finding{untrustedSecretFinding("OPENAI_API_KEY", "gateway.example")}, opts)

	require.Len(t, results, 1)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "declare it for that host in env.secret.yaml yourself")
}

func TestApplyWithoutALoggerOrLoggerUIWarnsSilently(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cp := configpaths.Get()
	const envVar = "OPENAI_API_KEY"
	finding := analyser.Finding{Writes: []analyser.Write{{
		Scope: analyser.ScopePerSlugUser,
		Action: &analyser.SecretWrite{ //exhaustruct:ignore // only the untrusted host matters
			EnvVar: envVar, Hosts: []string{"gateway.example"}, UntrustedHosts: []string{"gateway.example"},
		},
	}}}

	results := Apply([]analyser.Finding{finding}, ApplyOptions{
		Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: minimalApplyUI{}, Mode: options.ModeRun,
	})

	require.Len(t, results, 1)
	require.Equal(t, OutcomeSkipped, results[0].Outcome, "%+v", results[0])
	require.Equal(t, untrustedSecretHostNote, results[0].Note)
}

func TestDisplayedHostsQuoteAndSplitEachHost(t *testing.T) {
	hosts := []string{"a.example", "b\x1b[2J.example"}
	require.Equal(t, `"a.example", "b\x1b[2J.example"`, displayedHosts(hosts))
	require.Equal(t, `["a.example" "b\x1b[2J.example"]`, quotedHostSlice(hosts))
}

// TestApplyAsksUntrustedSecretHostAfterManagedConfigSelection pins the
// interaction between the managed-config selection and the untrusted host
// question: the selection runs first, declining it asks no host question, and
// accepting it still asks the default-No host question before storing the key.
func TestApplyAsksUntrustedSecretHostAfterManagedConfigSelection(t *testing.T) {
	for name, test := range map[string]struct {
		selectionAccepted bool
		confirmResult     bool
		wantResults       int
		wantOutcome       Outcome
		wantConfirmCalls  int
		wantSecretStored  bool
	}{
		"selection declined asks no host question": {
			selectionAccepted: false, confirmResult: true,
			wantResults: 1, wantOutcome: OutcomeDeclined, wantConfirmCalls: 0,
		},
		"selection accepted still asks and No skips the finding": {
			selectionAccepted: true, confirmResult: false,
			wantResults: 1, wantOutcome: OutcomeSkipped, wantConfirmCalls: 1,
		},
		"selection accepted and Yes stores the secret": {
			selectionAccepted: true, confirmResult: true,
			wantResults: 1, wantOutcome: OutcomeApplied, wantConfirmCalls: 1, wantSecretStored: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			cp := configpaths.Get()
			ui, answered := interactiveUI()
			ui.ConfirmResult = test.confirmResult

			setting := transfer.ImportSetting{
				Name: "model", Paths: [][]string{{"model"}}, Value: `"opus"`, Selectable: true,
			} //exhaustruct:ignore // selection reads only path and safe display fields
			finding := selectedManagedConfigFinding(`{"model":"opus"}`, []transfer.ImportSetting{setting}, false)
			finding.Writes = append(
				finding.Writes,
				untrustedSecretFinding("OPENAI_API_KEY", "gateway.example").Writes...)
			selected := findingWithManagedContent(finding, `{"model":"selected"}`)
			selected.EvidenceHash = "selected-parts"

			selectionCalled := false
			results := Apply([]analyser.Finding{finding}, ApplyOptions{
				Paths: cp, Slug: testSlug, Agent: testManagedConfigAgent, UI: ui, Mode: options.ModeRun,
				SecretValue: func(analyser.SecretWrite) (string, bool) { return "sk-learned", true },
				SelectManagedConfig: func(proposal analyser.Finding) (analyser.Finding, bool, error) {
					selectionCalled = true
					require.Empty(t, ui.ConfirmCalls, "selection must run before the host question")
					if !test.selectionAccepted {
						return proposal, false, nil
					}
					return selected, true, nil
				},
			})

			require.True(t, selectionCalled)
			require.Len(t, results, test.wantResults)
			if test.wantResults == 1 {
				require.Equal(t, test.wantOutcome, results[0].Outcome, "%+v", results[0])
			}
			require.Len(t, ui.ConfirmCalls, test.wantConfirmCalls)
			require.Zero(t, *answered, "the selection is the per-finding acceptance")
			if test.wantConfirmCalls == 1 {
				require.Contains(t, ui.ConfirmCalls[0], "OPENAI_API_KEY")
				require.Contains(t, ui.ConfirmCalls[0], "gateway.example")
				require.NotContains(t, ui.ConfirmCalls[0], "sk-learned")
			}
			secretPath := filepath.Join(cp.UserSlugConfigDir(testSlug), "env.secret.yaml")
			if test.wantSecretStored {
				specs := readSecretSpecs(t, cp.UserSlugConfigDir(testSlug))
				require.Equal(t, "sk-learned", specs["OPENAI_API_KEY"].Value)
				require.Equal(t, []string{"gateway.example"}, specs["OPENAI_API_KEY"].Hosts)
				require.JSONEq(t, `{"model":"selected"}`,
					readFile(t, filepath.Join(cp.UserSlugConfigDir(testSlug), "opencode2", "opencode.jsonc")))
			} else {
				require.NoFileExists(t, secretPath)
			}
		})
	}
}
