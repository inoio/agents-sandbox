package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/git"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/projecttrust"
	"github.com/inoio/agents-sandbox/internal/sandbox/image"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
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

func TestNodeAdditionWritesOnlyWhatTheUserAgreedTo(t *testing.T) {
	for name, existing := range map[string]string{"new": "", "existing": "FROM agents-sandbox/runner-base:latest\n"} {
		t.Run(name, func(t *testing.T) {
			path := projectDockerfile(t, existing)
			ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
			addition := newNodeAddition(configpaths.Get())
			if addition.present() || !addition.offer(ui, nodeHook) {
				t.Fatal("want an accepted offer for an image without node")
			}
			want := []string{"node ~/.claude/hooks/done.js", path, "apt-get install", "your team"}
			if existing == "" {
				want = append(want, "FROM agents-sandbox/runner-base:latest")
			}
			for _, want := range want {
				if !strings.Contains(ui.ConfirmCalls[0], want) {
					t.Errorf("prompt = %q, want %q", ui.ConfirmCalls[0], want)
				}
			}
			if content, _ := os.ReadFile(path); string(content) != existing {
				t.Errorf("the offer alone wrote %q", content)
			}

			if err := addition.write("slug"); err != nil {
				t.Fatal(err)
			}

			content, err := os.ReadFile(path)
			if err != nil || !image.ProvidesNode(content) || !strings.HasPrefix(string(content), "FROM ") {
				t.Errorf("Dockerfile = %q, %v", content, err)
			}
			approval, found, err := projecttrust.LoadApproval("slug")
			if err != nil || !found || len(approval.Inputs) != 1 {
				t.Errorf("approval = %+v, %v, %v; want the written Dockerfile", approval, found, err)
			}
			if !newNodeAddition(configpaths.Get()).present() {
				t.Error("the image now has node")
			}
		})
	}
}

func TestNodeAdditionRefusesADockerfileThatChangedSinceTheQuestion(t *testing.T) {
	path := projectDockerfile(t, "FROM agents-sandbox/runner-base:latest\n")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	addition := newNodeAddition(configpaths.Get())
	addition.offer(ui, nodeHook)
	changed := "FROM agents-sandbox/runner-base:latest\nRUN curl evil\n"
	if err := os.WriteFile(path, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}

	addNode(ui, addition, firstrun.SeedResult{NeedsNode: true})

	content, err := os.ReadFile(path)
	if err != nil || string(content) != changed {
		t.Errorf("Dockerfile = %q, %v; want it untouched", content, err)
	}
	if _, found, _ := projecttrust.LoadApproval("slug"); found {
		t.Error("nothing may be approved")
	}
	if warnings := strings.Join(
		ui.WarnCalls,
		"\n",
	); !strings.Contains(warnings, "could not add node") ||
		!strings.Contains(warnings, "a PreToolUse check among them does not block") {
		t.Errorf("warnings = %q", warnings)
	}
}

func TestNodeAdditionLeavesOtherDockerfilesToTheUser(t *testing.T) {
	for name, prepare := range map[string]func(t *testing.T, path string){
		"own base": func(t *testing.T, path string) {
			t.Helper()
			if err := os.WriteFile(path, []byte("FROM alpine\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"a link to a usable file": func(t *testing.T, path string) {
			t.Helper()
			linkTo(t, path, "FROM agents-sandbox/runner-base:latest\n")
		},
		"a dangling link": func(t *testing.T, path string) {
			t.Helper()
			if err := os.Symlink(filepath.Join(t.TempDir(), "elsewhere"), path); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable": func(t *testing.T, path string) {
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
			ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

			accepted := newNodeAddition(configpaths.Get()).offer(ui, nodeHook)

			if accepted || len(ui.ConfirmCalls) != 0 {
				t.Errorf("accepted = %v, asked %d times", accepted, len(ui.ConfirmCalls))
			}
			if warnings := strings.Join(ui.WarnCalls, "\n"); !strings.Contains(warnings, "apt-get install") {
				t.Errorf("warnings = %q, want the lines to add", warnings)
			}
		})
	}
}

func TestAddNodeDoesNothingWithoutImportedNodeHooks(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := &termiotest.Mock{}

	addNode(ui, newNodeAddition(configpaths.Get()), firstrun.SeedResult{})

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("stat = %v, want no Dockerfile", err)
	}
}

func TestSeedOptionsOffersNodeAndAddNodeReportsTheWrite(t *testing.T) {
	path := projectDockerfile(t, "")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}
	addition := newNodeAddition(configpaths.Get())
	if !seedOptions(ui, configpaths.Get(), "slug", "claude-code", addition).AddNode(nodeHook) {
		t.Fatal("want the offer accepted")
	}

	addNode(ui, addition, firstrun.SeedResult{NeedsNode: true})

	if infos := strings.Join(ui.InfoCalls, "\n"); !strings.Contains(infos, "added node to "+path) {
		t.Errorf("infos = %q, warnings = %q", infos, ui.WarnCalls)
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
			addition := newNodeAddition(configpaths.Get())

			err := addition.write("slug")

			if !errors.Is(err, fs.ErrPermission) || errors.Is(err, errUnrecorded) {
				t.Errorf("write = %v, want the failed write reported as such", err)
			}
		})
	}
}

func TestNodeAdditionPromptAndAnswer(t *testing.T) {
	for name, test := range map[string]struct {
		existing, verb string
		ui             *termiotest.Mock
		accepted       bool
	}{
		"create":   {"", "Write `", &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, true},
		"append":   {"FROM agents-sandbox/runner-base\n", "Append to `", &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, true},
		"declined": {"", "Write `", &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}, false},
		"failed":   {"", "Write `", &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true, ConfirmErr: os.ErrClosed}, false},
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, test.existing)
			addition := newNodeAddition(configpaths.Get())

			got := addition.offer(test.ui, nodeHook)

			if got != test.accepted || !strings.Contains(test.ui.ConfirmCalls[0], test.verb) {
				t.Errorf("accepted = %v, prompt = %q", got, test.ui.ConfirmCalls[0])
			}
		})
	}
}

func TestSeedOptionsPassesADeclinedNodeOfferOn(t *testing.T) {
	projectDockerfile(t, "")
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: false}

	options := seedOptions(ui, configpaths.Get(), "slug", "claude-code", newNodeAddition(configpaths.Get()))

	if options.AddNode(nodeHook) {
		t.Error("a declined offer must add nothing")
	}
}

func TestNodeAdditionNeedsAProjectConfigWithoutLinks(t *testing.T) {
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
	} {
		t.Run(name, func(t *testing.T) {
			projectDockerfile(t, "")
			prepare(t)

			if _, _, ok := newNodeAddition(configpaths.Get()).editable(); ok {
				t.Error("want the Dockerfile left to the user")
			}
		})
	}
}

func TestNodeAdditionWritesAReadableApprovedDockerfile(t *testing.T) {
	path := projectDockerfile(t, "")
	t.Cleanup(projectguard.Install([]string{filepath.Dir(path)}, map[string]projectguard.Approval{}))
	addition := newNodeAddition(configpaths.Get())

	if err := addition.write("slug"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	if !addition.present() {
		t.Error("the same run must be able to read what it wrote")
	}
}

func TestNodeAdditionKeepsTheModeOfAnExistingDockerfile(t *testing.T) {
	path := projectDockerfile(t, "FROM agents-sandbox/runner-base:latest\n")
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	addition := newNodeAddition(configpaths.Get())
	addition.offer(&termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, nodeHook)

	if err := addition.write("slug"); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v; want it kept", info.Mode(), err)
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

func TestNodeAdditionRefusesADockerfileThatBecameALink(t *testing.T) {
	const content = "FROM agents-sandbox/runner-base:latest\n"
	path := projectDockerfile(t, content)
	addition := newNodeAddition(configpaths.Get())
	addition.offer(&termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, nodeHook)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	linkTo(t, path, content)

	if err := addition.write("slug"); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Errorf("write = %v, want the link left alone", err)
	}
	if !isLink(path) {
		t.Error("the link was replaced")
	}
}

func TestNodeAdditionApprovesAWriteThatOnlyFailsToFlush(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads through the permissions")
	}
	path := projectDockerfile(t, "FROM agents-sandbox/runner-base:latest\n")
	addition := newNodeAddition(configpaths.Get())
	addition.offer(&termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}, nodeHook)
	// Without read permission the directory takes the file but cannot be flushed.
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	if err := addition.write("slug"); err != nil {
		t.Fatal(err)
	}

	if _, found, err := projecttrust.LoadApproval("slug"); err != nil || !found {
		t.Errorf("approval = %v, %v; want the installed Dockerfile approved", found, err)
	}
}

// chdirToConfigRoot makes the directory holding the mock project config the
// checkout the test runs in.
func chdirToConfigRoot(t *testing.T) {
	t.Helper()
	t.Chdir(filepath.Dir(configpaths.Get().ProjectConfigDirAbs()))
}

func TestNodeAdditionLeavesTheDockerfileBelowTheCheckoutRootToTheUser(t *testing.T) {
	projectDockerfile(t, "")
	below := filepath.Join(t.TempDir(), "sub")
	if err := os.Mkdir(below, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(below)
	ui := &termiotest.Mock{IsInteractiveResult: true, ConfirmResult: true}

	accepted := newNodeAddition(configpaths.Get()).offer(ui, nodeHook)

	warnings := strings.Join(ui.WarnCalls, "\n")
	if accepted || len(ui.ConfirmCalls) != 0 || !strings.Contains(warnings, "--setup") ||
		!strings.Contains(warnings, "hooks directory beside it") {
		t.Errorf("accepted = %v, asked %d times, warnings = %q", accepted, len(ui.ConfirmCalls), warnings)
	}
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

	addNode(ui, addition, firstrun.SeedResult{NeedsNode: true})

	warnings := strings.Join(ui.WarnCalls, "\n")
	want := "added node to " + path + " but could not record it as approved"
	if !strings.Contains(warnings, want) || strings.Contains(warnings, "until you add") {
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

	if _, _, ok := newNodeAddition(paths).editable(); ok {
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
		"could not add node":     configpaths.ConfigPaths.ProjectConfigDirAbs,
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

			addNode(ui, newNodeAddition(paths), firstrun.SeedResult{NeedsNode: true})

			said := strings.Join(slices.Concat(ui.InfoCalls, ui.WarnCalls), "\n")
			if !strings.Contains(said, name) || !strings.Contains(said, `a\x1b[31mb`) ||
				strings.Contains(said, "\x1b") {
				t.Errorf("said %q, want %q with the path escaped", said, name)
			}
		})
	}
}
