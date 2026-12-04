package loginshell_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/loginshell"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestResolveReadsTheUsersShell(t *testing.T) {
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"root:x:0:0:root:/root:/bin/bash\n" +
			"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
	)})
	got, err := loginshell.Resolve(context.Background(), fs, "dev")
	if err != nil || got != "/usr/bin/zsh" {
		t.Fatalf("Resolve = (%q, %v), want /usr/bin/zsh", got, err)
	}
}

func TestResolveRejectsUnusableEntries(t *testing.T) {
	for name, passwd := range map[string]string{
		"missing user":   "root:x:0:0:root:/root:/bin/bash\n",
		"empty shell":    "dev:x:1000:1000::/home/dev:\n",
		"relative shell": "dev:x:1000:1000::/home/dev:sh\n",
		"nologin shell":  "dev:x:1000:1000::/home/dev:/usr/sbin/nologin\n",
		"false shell":    "dev:x:1000:1000::/home/dev:/bin/false\n",
		"malformed line": "dev:x:1000\n",
	} {
		t.Run(name, func(t *testing.T) {
			fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(passwd)})
			if _, err := loginshell.Resolve(context.Background(), fs, "dev"); err == nil {
				t.Fatal("Resolve error = nil, want an unusable-entry error")
			}
		})
	}
}

func TestResolveReportsAReadFailure(t *testing.T) {
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("boom")
	if _, err := loginshell.Resolve(context.Background(), fs, "dev"); err == nil {
		t.Fatal("Resolve error = nil, want the read failure")
	}
}

func TestEnsureResolvesAndRecordsOnAMiss(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
	)})

	got := loginshell.Ensure(context.Background(), k, fs, "sha256:one", "dev", &termiotest.Mock{})
	if got != "/usr/bin/zsh" {
		t.Fatalf("Ensure = %q, want /usr/bin/zsh", got)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := state.LoginShellState{ImageDigest: "sha256:one", Shell: "/usr/bin/zsh"}
	if hs.LoginShell == nil || *hs.LoginShell != want {
		t.Errorf("LoginShell = %+v, want %+v", hs.LoginShell, want)
	}
}

func TestEnsureReusesTheRecordedShellWithoutReading(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	recordLoginShell(t, k, state.LoginShellState{ImageDigest: "sha256:one", Shell: "/bin/dash"})
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("must not be read")

	if got := loginshell.Ensure(
		context.Background(),
		k,
		fs,
		"sha256:one",
		"dev",
		&termiotest.Mock{},
	); got != "/bin/dash" {
		t.Fatalf("Ensure = %q, want the recorded /bin/dash", got)
	}
}

func TestEnsureReResolvesForAChangedImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	recordLoginShell(t, k, state.LoginShellState{ImageDigest: "sha256:old", Shell: "/bin/dash"})
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/usr/bin/bash\n",
	)})

	if got := loginshell.Ensure(
		context.Background(),
		k,
		fs,
		"sha256:new",
		"dev",
		&termiotest.Mock{},
	); got != "/usr/bin/bash" {
		t.Fatalf("Ensure = %q, want /usr/bin/bash", got)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := state.LoginShellState{ImageDigest: "sha256:new", Shell: "/usr/bin/bash"}
	if hs.LoginShell == nil || *hs.LoginShell != want {
		t.Errorf("LoginShell = %+v, want %+v", hs.LoginShell, want)
	}
}

func TestEnsureResolvesWithoutCreatingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/usr/bin/zsh\n",
	)})

	if got := loginshell.Ensure(
		context.Background(),
		k,
		fs,
		"sha256:one",
		"dev",
		&termiotest.Mock{},
	); got != "/usr/bin/zsh" {
		t.Fatalf("Ensure = %q, want /usr/bin/zsh", got)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want no state created", err)
	}
}

func TestEnsureFallsBackWhenResolutionFails(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	fs := msbtest.NewTestFS(nil)
	fs.ReadErr = errors.New("boom")

	if got := loginshell.Ensure(
		context.Background(),
		k,
		fs,
		"",
		"dev",
		&termiotest.Mock{},
	); got != loginshell.DefaultShell {
		t.Fatalf("Ensure = %q, want %q", got, loginshell.DefaultShell)
	}
	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want no state created", err)
	}
}

func TestEnsureSurvivesAnUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	if err := os.MkdirAll(state.KeyDir(k), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(state.KeyDir(k), "state.yaml"), []byte("schema: 99\n"), 0o644); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/bin/sh\n",
	)})

	if got := loginshell.Ensure(
		context.Background(),
		k,
		fs,
		"sha256:one",
		"dev",
		&termiotest.Mock{},
	); got != "/bin/sh" {
		t.Fatalf("Ensure = %q, want the resolved /bin/sh", got)
	}
}

func TestEnsureSkipsTheCacheWithoutADigest(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode"}
	seedHome(t, k)
	recordLoginShell(t, k, state.LoginShellState{ImageDigest: "", Shell: "/bin/false"})
	fs := msbtest.NewTestFS(map[string][]byte{"/etc/passwd": []byte(
		"dev:x:1000:1000::/home/dev:/bin/sh\n",
	)})

	if got := loginshell.Ensure(context.Background(), k, fs, "", "dev", &termiotest.Mock{}); got != "/bin/sh" {
		t.Fatalf("Ensure = %q, want /bin/sh (empty digest bypasses the cache)", got)
	}
}

func seedHome(t *testing.T, k state.Key) {
	t.Helper()
	if err := state.RecoverHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.HomeVolume = "vol"
		return true, nil
	}); err != nil {
		t.Fatalf("seed state: %v", err)
	}
}

func recordLoginShell(t *testing.T, k state.Key, recorded state.LoginShellState) {
	t.Helper()
	if err := state.WithHomeState(k, func(cur *state.HomeState, _ bool) (bool, error) {
		cur.LoginShell = &recorded
		return true, nil
	}); err != nil {
		t.Fatalf("record login shell: %v", err)
	}
}
