package reprovision

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// claudeTestLink returns the resolved guest home link a claude-code run
// declares: the launcher's pinned claude wrapped at the VM-home install path
// claude-code's own install checks name.
func claudeTestLink(t *testing.T) guestHomeLink {
	t.Helper()
	a, _ := agent.Lookup("claude-code")
	linker, ok := agent.AsGuestHomeLinker(a)
	if !ok {
		t.Fatal("claude-code has no GuestHomeLinker")
	}
	declared := linker.GuestHomeLinks()[0]
	return guestHomeLink{
		Path:   filepath.Join(mounts.VMHomeDir, declared.Link),
		Target: declared.Target,
	}
}

// claudeGuestLinksCF builds ConfigFiles holding only the guest home link, so
// each test's provisioning run is about the link.
func claudeGuestLinksCF(t *testing.T) *ConfigFiles {
	return &ConfigFiles{GuestHomeLinks: []guestHomeLink{claudeTestLink(t)}}
}

// claudeInstallWrapper is the exec laying claude-code's wrapper runs through
// the guest helper.
func claudeInstallWrapper(link guestHomeLink) string {
	return guest.HelperPath + " ln " + link.Target + " " + link.Path
}

// resolutionExecOverride composes the identity resolution a provisioning test
// needs with per-path answers: override holds one path whose location and
// symlink the reply names instead of the identity answer.
func resolutionExecOverride(
	calls *[]string, overridePath, location, symlink string,
) func(context.Context, string, []string, msb.ExecRequest) (msb.ShellResult, error) {
	return func(_ context.Context, command string, args []string, req msb.ExecRequest) (msb.ShellResult, error) {
		if resolutionExec(command, args) {
			pairs := make([][2]string, 0, len(msbtest.PathResolutionPaths(req.StdinBytes)))
			for _, path := range msbtest.PathResolutionPaths(req.StdinBytes) {
				if path == overridePath && overridePath != "" {
					pairs = append(pairs, [2]string{location, symlink})
					continue
				}
				pairs = append(pairs, [2]string{path, ""})
			}
			return msbtest.NewTestResult(true, guest.ExitOK, resolutionReply(pairs...), "", nil), nil
		}
		*calls = append(*calls, command+" "+strings.Join(args, " "))
		return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
	}
}

// TestProvisionLaysAMissingGuestHomeLink pins that provisioning creates the
// launcher's wrapper when nothing holds the link's path, so the agent's own
// install checks name its command at the path they expect.
func TestProvisionLaysAMissingGuestHomeLink(t *testing.T) {
	link := claudeTestLink(t)
	var calls []string
	sb := &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS {
			return newProvisionTestFS(map[string][]byte{link.Target: []byte("claude")})
		},
		ExecFn: resolutionExecOverride(&calls, "", "", ""),
	}

	outcome, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !outcome.HomeProvisioned {
		t.Error("HomeProvisioned = false after a provisioning that only laid a link")
	}
	if !slices.Contains(calls, claudeInstallWrapper(link)) {
		t.Errorf("install wrapper exec missing from %v", calls)
	}
}

// TestProvisionKeepsAPathItDidNotPutThere pins that the launcher lays its
// wrapper only where nothing is: a foreign link (claude-code's own installer
// or the user's own) and a plain file or directory at the path stay.
func TestProvisionKeepsAPathItDidNotPutThere(t *testing.T) {
	link := claudeTestLink(t)
	for name, setup := range map[string]struct {
		files    map[string][]byte
		location string
		symlink  string
	}{
		"foreign link into claude's versions tree": {
			location: filepath.Join(mounts.VMHomeDir, ".local/share/claude/versions/2.1.358/claude"),
			symlink:  link.Path,
		},
		"foreign symlink": {
			location: "/home/dev/bin/claude-real",
			symlink:  link.Path,
		},
		"plain file at the wrapper path": {
			files:    map[string][]byte{link.Target: []byte("claude"), link.Path: []byte("wrapper script")},
			location: link.Path,
		},
	} {
		t.Run(name, func(t *testing.T) {
			var calls []string
			sb := &msbtest.MockSandboxExecutor{
				FSFn:   mockFSForFn(setup.files),
				ExecFn: resolutionExecOverride(&calls, link.Path, setup.location, setup.symlink),
			}
			outcome, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
			if err != nil {
				t.Fatalf("Provision: %v", err)
			}
			if !outcome.HomeProvisioned {
				t.Errorf("HomeProvisioned = false; a kept path must not fail provisioning")
			}
			if slices.Contains(calls, claudeInstallWrapper(link)) {
				t.Errorf("install wrapper exec ran although the path held %s", name)
			}
		})
	}
}

func mockFSForFn(files map[string][]byte) func() msb.SandboxFS {
	return func() msb.SandboxFS { return newProvisionTestFS(files) }
}

// TestProvisionDoesNotReLayItsOwnWrapper pins that a wrapper the launcher
// already laid at an earlier start stays: provisioning runs again on every VM
// start and must not replace its own link each time.
func TestProvisionDoesNotReLayItsOwnWrapper(t *testing.T) {
	link := claudeTestLink(t)
	var calls []string
	sb := &msbtest.MockSandboxExecutor{
		FSFn:   mockFSForFn(map[string][]byte{link.Target: []byte("claude")}),
		ExecFn: resolutionExecOverride(&calls, link.Path, link.Target, link.Path),
	}

	outcome, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !outcome.HomeProvisioned {
		t.Error("HomeProvisioned = false")
	}
	if slices.Contains(calls, claudeInstallWrapper(link)) {
		t.Errorf("the launcher's own wrapper was laid again: %v", calls)
	}
}

// TestProvisionSkipsAGuestHomeLinkBeneathABindMount pins that a link path
// resolving into a configured bind mount is never laid: the mount's content is
// not the launcher's to write through, like a state file below one.
func TestProvisionSkipsAGuestHomeLinkBeneathABindMount(t *testing.T) {
	link := claudeTestLink(t)
	cf := claudeGuestLinksCF(t)
	cf.BindMounts = mounts.Mounts{filepath.Dir(filepath.Dir(link.Path)): {}}
	var calls []string
	sb := &msbtest.MockSandboxExecutor{
		FSFn:   mockFSForFn(map[string][]byte{link.Target: []byte("claude")}),
		ExecFn: resolutionExecOverride(&calls, "", "", ""),
	}

	outcome, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !outcome.HomeProvisioned {
		t.Error("HomeProvisioned = false")
	}
	if slices.Contains(calls, claudeInstallWrapper(link)) {
		t.Errorf("install wrapper exec ran although %s resolves beneath a bind mount", link.Path)
	}
}

// TestProvisionSkipsAGuestHomeLinkWithoutItsTarget pins that provisioning
// does not lay a wrapper to a binary the VM does not carry: a dangling link
// would hand the agent's own checks an install that does not run.
func TestProvisionSkipsAGuestHomeLinkWithoutItsTarget(t *testing.T) {
	link := claudeTestLink(t)
	var calls []string
	sb := &msbtest.MockSandboxExecutor{
		FSFn:   mockFSForFn(nil),
		ExecFn: resolutionExecOverride(&calls, "", "", ""),
	}

	outcome, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !outcome.HomeProvisioned {
		t.Error("HomeProvisioned = false; a skipped link must not fail provisioning")
	}
	if slices.Contains(calls, claudeInstallWrapper(link)) {
		t.Errorf("install wrapper exec ran although %s is absent", link.Target)
	}
}

// TestProvisionWithoutGuestHomeLinks runs nothing for the launcher's wrapper:
// an agent without declared links costs no exec.
func TestProvisionWithoutGuestHomeLinks(t *testing.T) {
	var calls []string
	sb := &msbtest.MockSandboxExecutor{
		FSFn:   mockFSForFn(nil),
		ExecFn: resolutionExecOverride(&calls, "", "", ""),
	}

	_, err := Provision(context.Background(), sb, &ConfigFiles{}, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if slices.ContainsFunc(calls, func(call string) bool {
		return strings.Contains(call, " ln ")
	}) {
		t.Errorf("Provision laid a link without declared ones: %v", calls)
	}
}

// TestProvisionReportsAFailedGuestHomeLink pins that a failed helper exec
// surfaces as a provisioning error naming the link.
func TestProvisionReportsAFailedGuestHomeLink(t *testing.T) {
	link := claudeTestLink(t)
	sb := &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS {
			return newProvisionTestFS(map[string][]byte{link.Target: []byte("claude")})
		},
		ExecFn: func(_ context.Context, command string, args []string, req msb.ExecRequest) (msb.ShellResult, error) {
			if resolutionExec(command, args) {
				pairs := make([][2]string, 0, len(msbtest.PathResolutionPaths(req.StdinBytes)))
				for _, path := range msbtest.PathResolutionPaths(req.StdinBytes) {
					pairs = append(pairs, [2]string{path, ""})
				}
				return msbtest.NewTestResult(true, guest.ExitOK, resolutionReply(pairs...), "", nil), nil
			}
			if len(args) > 0 && args[0] == "ln" {
				return nil, errors.New("exec refused")
			}
			return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
		},
	}

	_, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
	if err == nil {
		t.Fatal("Provision succeeded; want the failed helper exec surfaced")
	}
	if !strings.Contains(err.Error(), link.Path) {
		t.Errorf("error %v does not name the link %s", err, link.Path)
	}
}

// failingExistsFS is a filesystem whose Exists probe of the named paths
// reports a set error (the guest helper's own stays readable, so the
// provisioning preflight passes), letting a test exercise the branch that
// depends on an unreadable path.
type failingExistsFS struct {
	*msbtest.TestFS

	// existsErr is the error the failing Exists probes of the of-paths return.
	existsErr error
	// of are the paths whose Exists probes fail.
	of map[string]bool
}

func (f *failingExistsFS) Exists(ctx context.Context, path string) (bool, error) {
	if f.of != nil && f.of[path] {
		return false, f.existsErr
	}
	return f.TestFS.Exists(ctx, path)
}

// TestProvisionReportsARefusedLinkTargetCheck pins that a failed filesystem
// probe of the target binary surfaces as a provisioning error naming the link,
// instead of a silently laid or silently missing wrapper.
func TestProvisionReportsARefusedLinkTargetCheck(t *testing.T) {
	link := claudeTestLink(t)
	var calls []string
	inner := newProvisionTestFS(map[string][]byte{link.Target: []byte("claude")})
	sb := &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS {
			return &failingExistsFS{
				TestFS:    inner,
				existsErr: errors.New("probe refused"),
				of:        map[string]bool{link.Target: true},
			}
		},
		ExecFn: resolutionExecOverride(&calls, "", "", ""),
	}

	_, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
	if err == nil {
		t.Fatal("Provision succeeded; want the failed target probe surfaced")
	}
	if !strings.Contains(err.Error(), link.Path) {
		t.Errorf("error %v does not name the link %s", err, link.Path)
	}
}

// TestProvisionReportsAFailedWrapperParent pins that a parent directory the
// launcher cannot create surfaces as a provisioning error naming the link.
func TestProvisionReportsAFailedWrapperParent(t *testing.T) {
	link := claudeTestLink(t)
	var calls []string
	inner := newProvisionTestFS(map[string][]byte{link.Target: []byte("claude")})
	inner.MkdirErr = errors.New("mkdir refused")
	sb := &msbtest.MockSandboxExecutor{
		FSFn:   func() msb.SandboxFS { return inner },
		ExecFn: resolutionExecOverride(&calls, "", "", ""),
	}

	_, err := Provision(context.Background(), sb, claudeGuestLinksCF(t), testLogger(t))
	if err == nil {
		t.Fatal("Provision succeeded; want the failed parent creation surfaced")
	}
	if !strings.Contains(err.Error(), link.Path) {
		t.Errorf("error %v does not name the link %s", err, link.Path)
	}
}
