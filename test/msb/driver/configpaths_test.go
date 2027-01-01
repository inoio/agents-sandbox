package driver

import (
	"reflect"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths"
)

type fixedConfigPaths struct {
	configpaths.ConfigPaths

	stateDir string
}

func (p fixedConfigPaths) UserStateDir() string { return p.stateDir }

// TestUseConfigPathsSerializesAndRestores pins that a scoped swap holds the
// shared lock until its restore runs, restores the factory it replaced, and
// treats a repeated restore as a no-op so it cannot unlock a later swap.
func TestUseConfigPathsSerializesAndRestores(t *testing.T) {
	original := configpaths.Get
	restore := UseConfigPaths(func(previous func() configpaths.ConfigPaths) configpaths.ConfigPaths {
		return fixedConfigPaths{ConfigPaths: previous(), stateDir: "first"}
	})
	t.Cleanup(restore)
	if got := configpaths.Get().UserStateDir(); got != "first" {
		t.Fatalf("installed UserStateDir = %q, want first", got)
	}

	entered := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		restoreSecond := UseConfigPaths(func(previous func() configpaths.ConfigPaths) configpaths.ConfigPaths {
			close(entered)
			return fixedConfigPaths{ConfigPaths: previous(), stateDir: "second"}
		})
		defer restoreSecond()
		if got := configpaths.Get().UserStateDir(); got != "second" {
			t.Errorf("second UserStateDir = %q, want second", got)
		}
	}()
	select {
	case <-entered:
		t.Fatal("a second swap entered while the first held the shared lock")
	case <-time.After(20 * time.Millisecond):
	}
	restore()
	restore()
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the second swap did not finish after the first restored")
	}
	if reflect.ValueOf(configpaths.Get).Pointer() != reflect.ValueOf(original).Pointer() {
		t.Error("configpaths.Get was not restored after the second swap")
	}
}

// TestInstallConfigPathsKeepsTheResolverInstalled pins that the suite's
// permanent resolver stays installed after the shared lock is released.
func TestInstallConfigPathsKeepsTheResolverInstalled(t *testing.T) {
	original := configpaths.Get
	t.Cleanup(func() {
		configPathsLock.Lock()
		defer configPathsLock.Unlock()
		configpaths.Get = original
	})
	installConfigPaths(func() configpaths.ConfigPaths {
		return fixedConfigPaths{ConfigPaths: configpaths.NewRealConfigPaths(), stateDir: "installed"}
	})
	if got := configpaths.Get().UserStateDir(); got != "installed" {
		t.Errorf("installed UserStateDir = %q, want installed", got)
	}
}
