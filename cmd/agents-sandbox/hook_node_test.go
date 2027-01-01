package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

var nodeHook = []transfer.Hook{
	{Event: "Stop", Matcher: "", Shown: "node ~/.claude/hooks/done.js", Reason: "", Script: "done.js"},
}

func projectDockerfile(t *testing.T, content string) string {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	chdirToConfigRoot(t)
	path := configpaths.Get().ProjectDockerfile()
	if content != "" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func acceptingUI() *termiotest.Mock {
	return &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
}

func TestNodeAdditionCreatesOnlyWhatTheUserAgreedTo(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := acceptingUI()
	addition := newNodeAddition(configpaths.Get())
	if !addition.offer(ui, nodeHook) {
		t.Fatal("want an accepted offer")
	}
	for _, want := range []string{
		"node ~/.claude/hooks/done.js", "Write `" + path, "FROM agents-sandbox/runner-base:latest",
		"apt-get install", "your team",
	} {
		if !strings.Contains(ui.ConfirmCalls[0], want) {
			t.Errorf("prompt = %q, want %q", ui.ConfirmCalls[0], want)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat = %v, want the offer alone to write nothing", err)
	}

	addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

	content, err := os.ReadFile(path)
	if err != nil || string(content) != image.NodeDockerfile {
		t.Errorf("Dockerfile = %q, %v", content, err)
	}
	approval, found, err := projecttrust.LoadApproval(checkoutSlug(t))
	if err != nil || !found || len(approval.Inputs) != 1 {
		t.Errorf("approval = %+v, %v, %v; want the written Dockerfile", approval, found, err)
	}
	if infos := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(infos, "added node to "+path) {
		t.Errorf("infos = %q, warnings = %q", infos, ui.WarnCalls)
	}
}

func checkoutSlug(t *testing.T) string {
	t.Helper()
	identity, err := resolveIdentity(".")
	if err != nil {
		t.Fatal(err)
	}
	return identity.CheckoutSlug
}

// assertNodeNotice checks that the user was told what the imported hooks need.
func assertNodeNotice(t *testing.T, ui *termiotest.Mock, wants ...string) {
	t.Helper()
	warnings := strings.Join(ui.WarnCalls, "\n")
	for _, want := range append([]string{
		"these imported hooks need node", "node ~/.claude/hooks/done.js", "apt-get install", "rebuild",
		"a PreToolUse check among them does not block",
	}, wants...) {
		if !strings.Contains(warnings, want) {
			t.Errorf("warnings = %q, want %q", warnings, want)
		}
	}
	if strings.Contains(warnings, "--setup") || strings.Contains(warnings, "delete") {
		t.Errorf("warnings = %q, want no advice to import again", warnings)
	}
}

// assertLinesForExistingDockerfile checks the advice for a file the user has.
func assertLinesForExistingDockerfile(t *testing.T, ui *termiotest.Mock) {
	t.Helper()
	assertNodeNotice(t, ui, "If your image lacks it", "in its final stage and before a non-root USER instruction")
	if warnings := strings.Join(ui.WarnCalls, "\n"); strings.Contains(warnings, "FROM ") {
		t.Errorf("warnings = %q, want no second FROM for an existing Dockerfile", warnings)
	}
}

// assertWholeDockerfile checks the advice where there is no Dockerfile to add to.
func assertWholeDockerfile(t *testing.T, ui *termiotest.Mock) {
	t.Helper()
	paths := configpaths.WithProjectLayer(configpaths.Get())
	path := filepath.Join(paths.ProjectConfigDirAbs(), configpaths.DockerFileName)
	assertNodeNotice(t, ui, "create "+path, indented(image.NodeDockerfile))
	if warnings := strings.Join(ui.WarnCalls, "\n"); strings.Contains(warnings, "final stage") {
		t.Errorf("warnings = %q, want the whole file only", warnings)
	}
}

func TestNodeAdditionNeverEditsAnExistingDockerfile(t *testing.T) {
	const content = "FROM agents-sandbox/runner-base:latest\n"
	for name, prepare := range map[string]func(t *testing.T, path string){
		"a file": func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"an empty file": func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a link": func(t *testing.T, path string) {
			t.Helper()
			linkTo(t, path, content)
		},
		"a dangling link": func(t *testing.T, path string) {
			t.Helper()
			if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), path); err != nil {
				t.Fatal(err)
			}
		},
		"a directory": func(t *testing.T, path string) {
			t.Helper()
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			path := projectDockerfile(t, "")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			prepare(t, path)
			before, _ := os.ReadFile(path)
			ui := acceptingUI()
			addition := newNodeAddition(configpaths.Get())

			imported := addition.offer(ui, nodeHook)
			addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

			if !imported || len(ui.ConfirmCalls) != 0 {
				t.Errorf(
					"imported = %v, asked %d times, want the hooks without a question",
					imported,
					len(ui.ConfirmCalls),
				)
			}
			if after, _ := os.ReadFile(path); string(after) != string(before) {
				t.Errorf("Dockerfile = %q, want %q", after, before)
			}
			assertLinesForExistingDockerfile(t, ui)
		})
	}
}

func TestNodeAdditionKeepsADockerfileCreatedSinceTheQuestion(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := acceptingUI()
	addition := newNodeAddition(configpaths.Get())
	addition.offer(ui, nodeHook)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("FROM alpine\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

	if content, err := os.ReadFile(path); err != nil || string(content) != "FROM alpine\n" {
		t.Errorf("Dockerfile = %q, %v; want it kept", content, err)
	}
	if _, found, _ := projecttrust.LoadApproval(checkoutSlug(t)); found {
		t.Error("nothing may be approved")
	}
	if warnings := strings.Join(ui.WarnCalls, "\n"); !strings.Contains(warnings, "could not create") {
		t.Errorf("warnings = %q", warnings)
	}
	assertLinesForExistingDockerfile(t, ui)
}

func TestNodeAdditionRefusesAConfigDirThatBecameALink(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := acceptingUI()
	addition := newNodeAddition(configpaths.Get())
	addition.offer(ui, nodeHook)
	elsewhere := t.TempDir()
	if err := os.RemoveAll(filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Dir(path)); err != nil {
		t.Fatal(err)
	}

	addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

	if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
		t.Errorf("entries = %v, %v; want nothing written through the link", entries, err)
	}
	if warnings := strings.Join(ui.WarnCalls, "\n"); !strings.Contains(warnings, "changed since the question") {
		t.Errorf("warnings = %q", warnings)
	}
	assertWholeDockerfile(t, ui)
}

func TestCreateFileMakesAPrivateDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "Dockerfile")

	if err := createFile(path, []byte("x")); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Dir(path))
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("mode = %v, %v", info, err)
	}
}

// The last line of defence against a file that appears between check and write.
func TestCreateFileNeverOverwrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Dockerfile")
	if err := os.WriteFile(path, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := createFile(path, []byte("other"))

	if content, _ := os.ReadFile(path); !errors.Is(err, fs.ErrExist) || string(content) != "mine" {
		t.Errorf("createFile = %v, content = %q", err, content)
	}
}

func TestNodeAdditionWritesNothingTheUserDidNotAgreeTo(t *testing.T) {
	path := projectDockerfile(t, "FROM alpine\n")
	ui := acceptingUI()
	addition := newNodeAddition(configpaths.Get())
	addition.offer(ui, nodeHook)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat = %v, want no Dockerfile without a question", err)
	}
	assertWholeDockerfile(t, ui)
}

func TestAddNodeDoesNothingWithoutImportedNodeHooks(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := &termiotest.Mock{}

	addNode(ui, newNodeAddition(configpaths.Get()), firstrun.SeedResult{})

	if len(ui.WarnCalls) != 0 {
		t.Errorf("warnings = %q", ui.WarnCalls)
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat = %v, want no Dockerfile", err)
	}
}

func TestNodeAdditionReportsAWriteThatFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through the permissions")
	}
	for name, locked := range map[string]func(path string) string{
		"config dir cannot be made":    func(path string) string { return filepath.Dir(filepath.Dir(path)) },
		"Dockerfile cannot be written": filepath.Dir,
	} {
		t.Run(name, func(t *testing.T) {
			path := projectDockerfile(t, "")
			if name == "Dockerfile cannot be written" {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.RemoveAll(filepath.Dir(path)); err != nil {
				t.Fatal(err)
			}
			// The mock creates its directories on first use.
			configpaths.Get().UserStateDir()
			dir := locked(path)
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			err := newNodeAddition(configpaths.Get()).write("slug")

			if !errors.Is(err, fs.ErrPermission) || errors.Is(err, errUnrecorded) {
				t.Errorf("write = %v, want the failed write reported as such", err)
			}
		})
	}
}

func TestNodeAdditionPromptAndAnswer(t *testing.T) {
	for name, test := range map[string]struct {
		ui       *termiotest.Mock
		accepted bool
	}{
		"accepted": {acceptingUI(), true},
		"declined": {&termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}, false},
		"failed":   {&termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, ConfirmErr: os.ErrClosed}, false},
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, "")
			options := seedOptions(
				test.ui, configpaths.Get(), "slug", "claude-code", newNodeAddition(configpaths.Get()))

			if got := options.ImportNodeHooks(nodeHook); got != test.accepted || len(test.ui.ConfirmCalls) != 1 {
				t.Errorf("accepted = %v, asked %d times", got, len(test.ui.ConfirmCalls))
			}
		})
	}
}

func TestSeedOptionsNodeNeedWordingFollowsWhetherTheLauncherCanCreateTheDockerfile(t *testing.T) {
	const asked = "needs node, which the default sandbox image lacks – you are asked next whether to add it to " +
		".agents-sandbox/Dockerfile"
	const userAdds = "needs node, which the default sandbox image lacks – make sure your .agents-sandbox/Dockerfile " +
		"installs it"
	for name, existing := range map[string]string{
		"asks next":        "",
		"an existing file": "FROM alpine\n",
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, existing)
			want := userAdds
			if existing == "" {
				want = asked
			}
			var prompts []string
			capture := func(prompt string, _ []termio.Choice, _ string) (string, error) {
				prompts = append(prompts, prompt)
				return importNoCommands, nil
			}
			ui := &termiotest.Mock{IsInteractiveResult: true, SelectFn: capture}
			options := seedOptions(ui, configpaths.Get(), "slug", "opencode2", newNodeAddition(configpaths.Get()))
			command := transfer.Command{
				Slot: "mcp.servers.x", Shown: "npx -y pkg", Program: "npx", NeedsNode: true,
			}
			options.SelectCommands(firstrun.CommandOffer{
				Agent: "opencode2", HostPath: "/h/opencode.json", Runnable: []transfer.Command{command},
			})
			hook := transfer.Hook{Event: "Stop", Shown: "node check.js"}
			ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				prompts = append(prompts, prompt)
				return importNoHooks, nil
			}
			options.SelectHooks(firstrun.HookOffer{
				Agent: "claude-code", HostPath: "/h/settings.json",
				Runnable: []transfer.Hook{hook}, NeedsNode: []transfer.Hook{hook},
			})
			ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				prompts = append(prompts, prompt)
				return summaryNothing, nil
			}
			//exhaustruct:ignore // only the reviewed setting and its node need matter
			options.ChooseSettings(firstrun.SummaryOffer{
				Agent: "claude-code", HostPaths: []string{"/h/settings.json"},
				Review: func([]int, []transfer.PlainTextOccurrence) transfer.ImportReview {
					return transfer.ImportReview{Settings: []transfer.ImportSetting{{
						Name: "statusLine", Shown: "node s.js", File: "/h/settings.json",
						Effect: transfer.EffectRunsProgram,
					}}}
				},
				Programs: map[int]firstrun.ProgramCheck{0: {NeedsNode: true}},
			})
			if len(prompts) != 3 {
				t.Fatalf("prompts = %q, want one per offer", prompts)
			}
			for index, prompt := range prompts {
				if !strings.Contains(prompt, want) {
					t.Errorf("prompt %d = %q, want %q", index, prompt, want)
				}
			}
		})
	}
}

func TestSeedOptionsNodeNeedWordingFollowsTheAnswerToTheNodeQuestion(t *testing.T) {
	const (
		askedNext = "needs node, which the default sandbox image lacks – you are asked next whether to add it to " +
			".agents-sandbox/Dockerfile"
		agreedLine = "needs node, which the default sandbox image lacks – agents-sandbox adds it to " +
			".agents-sandbox/Dockerfile"
		declinedLine = "needs node, which the default sandbox image lacks – left out, you declined adding it"
	)
	for name, test := range map[string]struct {
		accept bool
		want   string
	}{
		"agreed":   {accept: true, want: agreedLine},
		"declined": {accept: false, want: declinedLine},
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, "")
			var prompts []string
			ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: test.accept}
			options := seedOptions(ui, configpaths.Get(), "slug", "claude-code", newNodeAddition(configpaths.Get()))
			hook := transfer.Hook{Event: "Stop", Shown: "node check.js"}
			ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				prompts = append(prompts, prompt)
				return importAllHooks, nil
			}
			optionHooks, accepted := options.SelectHooks(firstrun.HookOffer{
				Agent: "claude-code", HostPath: "/h/settings.json",
				Runnable: []transfer.Hook{hook}, NeedsNode: []transfer.Hook{hook},
			})
			if !accepted || len(optionHooks) == 0 {
				t.Fatalf("selected hooks = %v, accepted = %v", optionHooks, accepted)
			}
			if got := options.ImportNodeHooks([]transfer.Hook{hook}); got != test.accept {
				t.Fatalf("node answer = %v, want %v", got, test.accept)
			}
			ui.SelectFn = func(prompt string, _ []termio.Choice, _ string) (string, error) {
				prompts = append(prompts, prompt)
				return summaryNothing, nil
			}
			//exhaustruct:ignore // only the reviewed setting and its node need matter
			options.ChooseSettings(firstrun.SummaryOffer{
				Agent: "claude-code", HostPaths: []string{"/h/settings.json"},
				Review: func([]int, []transfer.PlainTextOccurrence) transfer.ImportReview {
					return transfer.ImportReview{Settings: []transfer.ImportSetting{{
						Name: "statusLine", Shown: "node s.js", File: "/h/settings.json",
						Effect: transfer.EffectRunsProgram,
					}}}
				},
				Programs: map[int]firstrun.ProgramCheck{0: {NeedsNode: true}},
			})
			if len(prompts) != 2 {
				t.Fatalf("prompts = %q, want the hook and summary prompts", prompts)
			}
			if !strings.Contains(prompts[0], askedNext) {
				t.Errorf("hook prompt = %q, want %q", prompts[0], askedNext)
			}
			if !strings.Contains(prompts[1], test.want) || strings.Contains(prompts[1], askedNext) {
				t.Errorf("summary prompt = %q, want %q", prompts[1], test.want)
			}
		})
	}
}

func TestNodeAdditionNeedsAProjectConfigAtTheCheckoutRootWithoutLinks(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T){
		"no project layer": func(*testing.T) {
			base := configpaths.Get()
			configpaths.Use(func() configpaths.ConfigPaths { return configpaths.WithoutProjectLayer(base) })
		},
		"linked config dir": func(t *testing.T) {
			t.Helper()
			dir := filepath.Dir(configpaths.Get().ProjectDockerfile())
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(t.TempDir(), dir); err != nil {
				t.Fatal(err)
			}
		},
		"a subdirectory of the checkout": func(t *testing.T) {
			t.Helper()
			below := filepath.Join(t.TempDir(), "sub")
			if err := os.Mkdir(below, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(below)
		},
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, "")
			prepare(t)
			ui := acceptingUI()
			addition := newNodeAddition(configpaths.Get())

			imported := addition.offer(ui, nodeHook)
			addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

			if !imported || len(ui.ConfirmCalls) != 0 {
				t.Errorf("imported = %v, asked %d times", imported, len(ui.ConfirmCalls))
			}
			assertWholeDockerfile(t, ui)
		})
	}
}

func TestNodeAdditionWritesAReadableApprovedDockerfile(t *testing.T) {
	path := projectDockerfile(t, "")
	t.Cleanup(projectguard.Install([]string{filepath.Dir(path)}, map[string]projectguard.Approval{}))

	if err := newNodeAddition(configpaths.Get()).write("slug"); err != nil {
		t.Fatal(err)
	}

	if got := image.ReadProjectDockerfile(configpaths.Get()); string(got) != image.NodeDockerfile {
		t.Errorf("read = %q, want the same run to read what it wrote", got)
	}
}

func TestWarnNodeNeededAddsToADockerfileTheRunDoesNotRead(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, path string){
		"at the checkout root, from a subdirectory": func(t *testing.T, _ string) {
			t.Helper()
			root := t.TempDir()
			dir := filepath.Join(root, configpaths.ProjectConfigDir)
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, configpaths.DockerFileName), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			original := resolveIdentity
			t.Cleanup(func() { resolveIdentity = original })
			resolveIdentity = func(string) (git.Identity, error) { return git.Identity{BindRoot: root}, nil }
		},
		"an excluded project layer": func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			base := configpaths.Get()
			configpaths.Use(func() configpaths.ConfigPaths { return configpaths.WithoutProjectLayer(base) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			prepare(t, projectDockerfile(t, ""))
			ui := &termiotest.Mock{}

			warnNodeNeeded(ui, newNodeAddition(configpaths.Get()), nodeHook)

			assertLinesForExistingDockerfile(t, ui)
			path := filepath.Join(
				configpaths.WithProjectLayer(configpaths.Get()).ProjectConfigDirAbs(), configpaths.DockerFileName)
			want := "add these lines to " + path
			if name == "at the checkout root, from a subdirectory" {
				want = "from the checkout root"
			}
			assertNodeNotice(t, ui, want)
		})
	}
}

func TestCreateFileRemovesAFileItCouldNotWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "Dockerfile")
	original := writeFileContent
	t.Cleanup(func() { writeFileContent = original })
	writeFileContent = func(file *os.File, content []byte) (int, error) {
		written, err := original(file, content[:1])
		return written, errors.Join(err, syscall.ENOSPC)
	}

	err := createFile(path, []byte("xy"))

	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("createFile = %v, want the failed write", err)
	}
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("stat = %v, want no partial file to block a retry", statErr)
	}
}

// linkTo makes path a link to a new file holding content.
func linkTo(t *testing.T, path, content string) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

// chdirToConfigRoot makes the directory holding the mock project config the
// checkout the test runs in.
func chdirToConfigRoot(t *testing.T) {
	t.Helper()
	t.Chdir(filepath.Dir(configpaths.Get().ProjectConfigDirAbs()))
}

func TestAddNodeSaysWhenTheWriteIsNotRecordedAsApproved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through the permissions")
	}
	path := projectDockerfile(t, "")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	addition := newNodeAddition(configpaths.Get())
	addition.offer(ui, nodeHook)
	stateDir := configpaths.Get().UserStateDir()
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })

	addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

	warnings := strings.Join(ui.WarnCalls, "\n")
	want := "added node to " + path + " but could not record it as approved"
	if !strings.Contains(warnings, want) || strings.Contains(warnings, "could not create") {
		t.Errorf("warnings = %q, want %q", warnings, want)
	}
}

func TestNodeAdditionReportsWhyTheWriteIsUnrecorded(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through the permissions")
	}
	projectDockerfile(t, "")
	stateDir := configpaths.Get().UserStateDir()
	if err := os.Chmod(stateDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stateDir, 0o700) })

	err := newNodeAddition(configpaths.Get()).write("slug")

	if !errors.Is(err, errUnrecorded) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("write = %v, want an unrecorded write and its cause", err)
	}
}

func TestNodeAdditionLeavesTheDockerfileWhenNoCheckoutCanBeFound(t *testing.T) {
	path := projectDockerfile(t, "")
	original := resolveIdentity
	t.Cleanup(func() { resolveIdentity = original })
	resolveIdentity = func(string) (git.Identity, error) { return git.Identity{}, os.ErrNotExist }
	// Neither the checkout nor the directory holding the project config resolves.
	// The mock makes its directories on first use, once per instance.
	paths := configpaths.Get()
	paths.ProjectDockerfile()
	t.Chdir(t.TempDir())
	if err := os.RemoveAll(filepath.Dir(filepath.Dir(path))); err != nil {
		t.Fatal(err)
	}

	if _, ok := newNodeAddition(paths).creatable(); ok {
		t.Error("want the Dockerfile left to the user")
	}
}

// oddlyNamedProject has its config dir below a directory whose name holds an
// escape sequence.
type oddlyNamedProject struct {
	configpaths.ConfigPaths

	root string
}

func (p oddlyNamedProject) ProjectConfigDirAbs() string {
	return filepath.Join(p.root, ".agents-sandbox")
}

func (p oddlyNamedProject) ProjectDockerfile() string {
	return filepath.Join(p.ProjectConfigDirAbs(), "Dockerfile")
}

func TestAddNodeEscapesThePathItNames(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through the permissions")
	}
	for name, locked := range map[string]func(paths configpaths.ConfigPaths) string{
		"added node to":          nil,
		"could not create":       configpaths.ConfigPaths.ProjectConfigDirAbs,
		"could not record it as": configpaths.ConfigPaths.UserStateDir,
	} {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			paths := oddlyNamedProject{ConfigPaths: configpaths.Get(), root: filepath.Join(root, "a\x1b[31mb")}
			if err := os.MkdirAll(paths.ProjectConfigDirAbs(), 0o700); err != nil {
				t.Fatal(err)
			}
			original := resolveIdentity
			t.Cleanup(func() { resolveIdentity = original })
			resolveIdentity = func(string) (git.Identity, error) {
				return git.Identity{BindRoot: paths.root, CheckoutSlug: "slug"}, nil
			}
			if locked != nil {
				dir := locked(paths)
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			}
			ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

			addition := newNodeAddition(paths)
			addition.offer(ui, nodeHook)

			addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})

			said := strings.Join(slices.Concat(ui.InfoCalls, ui.WarnCalls), "\n")
			if !strings.Contains(said, name) || !strings.Contains(said, `a\x1b[31mb`) ||
				strings.Contains(said, "\x1b") {
				t.Errorf("said %q, want %q with the path escaped", said, name)
			}
		})
	}
}

// codex blocks the call of a hook set to block when it fails, so a missing node
// is not silent there.
func TestAddNodeSaysWhichFailedCheckStillBlocks(t *testing.T) {
	projectDockerfile(t, "FROM alpine\n")
	for name, blocks := range map[string]bool{"blocks when it fails": true, "continues": false} {
		ui := &termiotest.Mock{}
		hooks := []transfer.Hook{{Event: "PreToolUse", Shown: "node check.js", BlocksOnFailure: blocks}}

		addNode(ui, newNodeAddition(configpaths.Get()), firstrun.SeedResult{NodeHooks: hooks})

		warnings := strings.Join(ui.WarnCalls, "\n")
		if !strings.Contains(warnings, "does not block") ||
			strings.Contains(warnings, "unless it is set to block when it fails") != blocks {
			t.Errorf("%s: warnings = %q", name, warnings)
		}
	}
}

func TestNodeAdditionOffersAndAddsNodeForImportedSettings(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := acceptingUI()
	addition := newNodeAddition(configpaths.Get())
	options := seedOptions(ui, configpaths.Get(), "slug", "claude-code", addition)

	require.True(t, options.ImportNodeSettings([]string{"`statusLine`: node s.js"}))
	require.True(t, options.ImportNodeHooks(nodeHook))

	require.Len(t, ui.ConfirmCalls, 1, "one Dockerfile covers both")
	require.Contains(t, ui.ConfirmCalls[0], "These settings need node")
	require.Contains(t, ui.ConfirmCalls[0], "`statusLine`: node s.js")
	addNode(ui, addition, firstrun.SeedResult{NodeSettings: []string{"`statusLine`: node s.js"}})
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, image.NodeDockerfile, string(content))
}

func TestAddNodeNamesWhatImportedSettingsNeedInAnExistingDockerfile(t *testing.T) {
	projectDockerfile(t, "FROM agents-sandbox/runner-base:latest\n")
	for name, test := range map[string]struct {
		seeded firstrun.SeedResult
		wants  []string
		absent string
	}{
		"settings alone": {
			seeded: firstrun.SeedResult{NodeSettings: []string{"`statusLine`: node s.js"}},
			wants:  []string{"these imported settings need node", "`statusLine`: node s.js", "do not work."},
			absent: "PreToolUse",
		},
		"hooks and settings": {
			seeded: firstrun.SeedResult{NodeHooks: nodeHook, NodeSettings: []string{"`statusLine`: node s.js"}},
			wants: []string{
				"these imported hooks and settings need node", "node ~/.claude/hooks/done.js",
				"`statusLine`: node s.js", "do not work, and a PreToolUse check",
			},
			absent: "--setup",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ui := &termiotest.Mock{}

			addNode(ui, newNodeAddition(configpaths.Get()), test.seeded)

			warnings := strings.Join(ui.WarnCalls, "\n")
			for _, want := range test.wants {
				require.Contains(t, warnings, want)
			}
			require.NotContains(t, warnings, test.absent)
		})
	}
}

func TestNodeAdditionKeepsADeclinedAnswerForTheSettings(t *testing.T) {
	projectDockerfile(t, "")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}
	addition := newNodeAddition(configpaths.Get())

	require.False(t, addition.offer(ui, nodeHook))
	require.False(t, addition.offerSettings(ui, []string{"`statusLine`: node s.js"}))
	require.Len(t, ui.ConfirmCalls, 1)
}

func TestNodeAdditionInstallsDebianNodeWhenABuildCAIsConfigured(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := acceptingUI()
	addition := newNodeAddition(configpaths.Get())
	addition.buildCA = true
	if !addition.offer(ui, nodeHook) {
		t.Fatal("want an accepted offer")
	}
	for _, want := range []string{indented(image.DebianNodeDockerfile), debianNodeNotice} {
		if !strings.Contains(ui.ConfirmCalls[0], want) {
			t.Errorf("prompt = %q, want %q", ui.ConfirmCalls[0], want)
		}
	}
	addNode(ui, addition, firstrun.SeedResult{NodeHooks: nodeHook})
	content, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, image.DebianNodeDockerfile, string(content))
}

func TestNodeLinesForAnExistingDockerfileFollowTheBuildCA(t *testing.T) {
	for name, test := range map[string]struct {
		buildCA     bool
		want        string
		wantsNotice bool
	}{
		"no build CA": {buildCA: false, want: image.NodeBlock, wantsNotice: false},
		"build CA":    {buildCA: true, want: image.DebianNodeBlock, wantsNotice: true},
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, "FROM agents-sandbox/runner-base:latest\n")
			ui := acceptingUI()
			addition := newNodeAddition(configpaths.Get())
			addition.buildCA = test.buildCA
			warnNodeNeeded(ui, addition, nodeHook)
			warnings := strings.Join(ui.WarnCalls, "\n")
			require.Contains(t, warnings, indented(test.want))
			require.Equal(t, test.wantsNotice, strings.Contains(warnings, debianNodeNotice))
		})
	}
}
