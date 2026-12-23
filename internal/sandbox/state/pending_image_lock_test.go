package state

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestPendingImageJobLockIsPerKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj", Agent: "opencode"}
	otherKey := Key{Slug: "proj", Agent: "pi"}

	release, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock(key) = (acquired %v, %v), want acquired",
			acquired, err)
	}
	if secondRelease, acquired, err := TryAcquirePendingImageJobLock(key); err != nil || acquired {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("TryAcquirePendingImageJobLock(second) = (acquired %v, %v), want contention",
			acquired, err)
	}
	otherRelease, acquired, err := TryAcquirePendingImageJobLock(otherKey)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock(otherKey) = (acquired %v, %v), want acquired",
			acquired, err)
	}
	otherRelease()

	release()
	deadRelease, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock after release = (acquired %v, %v), want acquired",
			acquired, err)
	}
	deadRelease()
}

func TestPendingImagePruneLockHonorsContextCancellation(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	release, err := AcquirePendingImagePruneLock(context.Background())
	if err != nil {
		t.Fatalf("AcquirePendingImagePruneLock: %v", err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if secondRelease, err := AcquirePendingImagePruneLock(ctx); !errors.Is(err, context.DeadlineExceeded) {
		if secondRelease != nil {
			secondRelease()
		}
		t.Fatalf("AcquirePendingImagePruneLock(contended) error = %v, want DeadlineExceeded", err)
	}
}

func TestPendingImagePruneLockErrorPaths(t *testing.T) {
	t.Run("prune lock rejects relative root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if _, err := AcquirePendingImagePruneLock(context.Background()); err == nil {
			t.Fatal("AcquirePendingImagePruneLock(relative root) error = nil, want rejection")
		}
	})

	t.Run("prune lock wraps cancellation before acquisition", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := AcquirePendingImagePruneLock(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquirePendingImagePruneLock(canceled) error = %v, want context.Canceled", err)
		}
	})

	t.Run("mutation lock reports directory failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		dir := locksDir()
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatalf("mkdir locks parent: %v", err)
		}
		if err := os.WriteFile(dir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write locks path file: %v", err)
		}
		err := WritePendingImage(Key{Slug: "proj", Agent: "opencode"}, PendingImage{})
		if err == nil {
			t.Fatal("WritePendingImage error = nil, want lock directory failure")
		}
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Fatalf("WritePendingImage error = %v, want wrapped ENOTDIR", err)
		}
	})

	t.Run("mutation lock rejects relative root without creating state dirs", func(t *testing.T) {
		withRelativeStateRoot(t)
		err := WritePendingImage(Key{Slug: "proj", Agent: "opencode"}, PendingImage{})
		if err == nil || !strings.Contains(err.Error(), `state path "state/locks" is not absolute`) {
			t.Fatalf("WritePendingImage error = %v, want the relative locks root rejection", err)
		}
		if _, statErr := os.Stat("state"); !os.IsNotExist(statErr) {
			t.Errorf("relative state dir was created (stat err = %v), want guard to reject before lock writes", statErr)
		}
	})
}

func TestPendingImageJobLockErrorPaths(t *testing.T) {
	assertFailedTry := func(t *testing.T, release func(), acquired bool, err error, wantSubstr string) {
		t.Helper()
		if err == nil {
			t.Fatal("TryAcquirePendingImageJobLock error = nil, want failure")
		}
		if acquired || release != nil {
			t.Errorf("TryAcquirePendingImageJobLock = (release set=%v, acquired=%v), want (nil, false)",
				release != nil, acquired)
		}
		if wantSubstr != "" && !strings.Contains(err.Error(), wantSubstr) {
			t.Errorf("TryAcquirePendingImageJobLock error = %v, want it to contain %q", err, wantSubstr)
		}
	}

	t.Run("job lock rejects relative root", func(t *testing.T) {
		withRelativeStateRoot(t)
		release, acquired, err := TryAcquirePendingImageJobLock(Key{Slug: "proj", Agent: "opencode"})
		assertFailedTry(t, release, acquired, err, "not absolute")
	})

	t.Run("job lock reports mkdir failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj", Agent: "opencode"}
		lockDir := ProjectVMLockDir(k)
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
			t.Fatalf("mkdir lock parent: %v", err)
		}
		if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write lock dir file: %v", err)
		}
		baseErr := errors.Unwrap(os.MkdirAll(lockDir, 0o700))
		release, acquired, err := TryAcquirePendingImageJobLock(k)
		assertFailedTry(t, release, acquired, err, "create background job lock dir")
		if baseErr != nil && !errors.Is(err, baseErr) {
			t.Errorf("TryAcquirePendingImageJobLock error = %v, want it to wrap %v", err, baseErr)
		}
	})

	t.Run("job lock reports open failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj", Agent: "opencode"}
		lockPath := filepath.Join(ProjectVMLockDir(k), pendingImageJobLockName)
		if err := os.MkdirAll(lockPath, 0o700); err != nil {
			t.Fatalf("mkdir lock path: %v", err)
		}
		release, acquired, err := TryAcquirePendingImageJobLock(k)
		assertFailedTry(t, release, acquired, err, "open background job lock")
		if !errors.Is(err, syscall.EISDIR) {
			t.Errorf("TryAcquirePendingImageJobLock error = %v, want it to wrap EISDIR", err)
		}
	})

	t.Run("job lock reports prune contention distinctly without waiting", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		releasePrune, err := AcquirePendingImagePruneLock(context.Background())
		if err != nil {
			t.Fatalf("AcquirePendingImagePruneLock: %v", err)
		}
		defer releasePrune()
		type acquireResult struct {
			release  func()
			acquired bool
			err      error
		}
		done := make(chan acquireResult, 1)
		go func() {
			release, acquired, err := TryAcquirePendingImageJobLock(Key{Slug: "proj", Agent: "opencode"})
			done <- acquireResult{release: release, acquired: acquired, err: err}
		}()
		var got acquireResult
		select {
		case got = <-done:
		case <-time.After(time.Second):
			releasePrune()
			got = <-done
			if got.release != nil {
				got.release()
			}
			t.Fatal("TryAcquirePendingImageJobLock blocked on the held prune lock, want immediate error")
		}
		if got.release != nil || got.acquired {
			t.Errorf("TryAcquirePendingImageJobLock = (release set=%v, acquired=%v), want (nil, false)",
				got.release != nil, got.acquired)
		}
		if !errors.Is(got.err, ErrPendingImagePruneInProgress) {
			t.Fatalf("TryAcquirePendingImageJobLock error = %v, want ErrPendingImagePruneInProgress", got.err)
		}
	})

	t.Run("job lock wraps non-contention coordination lock failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		dir := locksDir()
		if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
			t.Fatalf("mkdir locks parent: %v", err)
		}
		if err := os.WriteFile(dir, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write locks path file: %v", err)
		}
		release, acquired, err := TryAcquirePendingImageJobLock(Key{Slug: "proj", Agent: "opencode"})
		assertFailedTry(t, release, acquired, err, "acquire pending image lock")
		if errors.Is(err, ErrPendingImagePruneInProgress) {
			t.Errorf("TryAcquirePendingImageJobLock error = %v, want a non-contention acquire error", err)
		}
		if !errors.Is(err, syscall.ENOTDIR) {
			t.Errorf("TryAcquirePendingImageJobLock error = %v, want wrapped ENOTDIR", err)
		}
	})

	t.Run("job lock reports flock failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		flockErr := errors.New("flock boom")
		orig := flockPendingImageJobLock
		flockPendingImageJobLock = func(*os.File) error { return flockErr }
		t.Cleanup(func() { flockPendingImageJobLock = orig })

		release, acquired, err := TryAcquirePendingImageJobLock(Key{Slug: "proj", Agent: "opencode"})
		assertFailedTry(t, release, acquired, err, "flock background job lock")
		if !errors.Is(err, flockErr) {
			t.Fatalf("TryAcquirePendingImageJobLock error = %v, want %v", err, flockErr)
		}
	})

	t.Run("job lock creates private lock dir and file", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		k := Key{Slug: "proj", Agent: "opencode"}
		release, acquired, err := TryAcquirePendingImageJobLock(k)
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		defer release()
		dirInfo, err := os.Stat(ProjectVMLockDir(k))
		if err != nil {
			t.Fatalf("stat lock dir: %v", err)
		}
		if got := dirInfo.Mode().Perm(); got != 0o700 {
			t.Errorf("lock dir mode = %o, want 0700", got)
		}
		fileInfo, err := os.Stat(filepath.Join(ProjectVMLockDir(k), pendingImageJobLockName))
		if err != nil {
			t.Fatalf("stat lock file: %v", err)
		}
		if got := fileInfo.Mode().Perm(); got != 0o600 {
			t.Errorf("lock file mode = %o, want 0600", got)
		}
	})
}

func TestLivePendingImageJobKeysDoesNotCreateLockFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	free := Key{Slug: "proj", Agent: "pi"}
	live, err := LivePendingImageJobKeys([]Key{free})
	if err != nil {
		t.Fatalf("LivePendingImageJobKeys: %v", err)
	}
	if len(live) != 0 {
		t.Errorf("live = %v, want an absent lock reported free", live)
	}
	if _, statErr := os.Stat(ProjectVMLockDir(free)); !os.IsNotExist(statErr) {
		t.Errorf("probe created lock dir (stat err = %v), want read-only probe", statErr)
	}
}

func TestLivePendingImageJobKeysFreeExistingLockFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	key := Key{Slug: "proj", Agent: "opencode"}
	release, acquired, err := TryAcquirePendingImageJobLock(key)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	release()

	live, err := LivePendingImageJobKeys([]Key{key})
	if err != nil {
		t.Fatalf("LivePendingImageJobKeys: %v", err)
	}
	if len(live) != 0 {
		t.Errorf("live = %v, want released lock reported free", live)
	}
}

func TestProbePendingImageJobLockBranches(t *testing.T) {
	flockErr := errors.New("probe flock boom")
	cases := []struct {
		name            string
		arrange         func(t *testing.T, key Key)
		wantHeld        bool
		wantErr         error
		wantErrContains string
		wantNoLockDir   bool
	}{
		{
			name:          "missing lock file reports free without creating it",
			wantHeld:      false,
			wantNoLockDir: true,
		},
		{
			name: "held lock reports contention",
			arrange: func(t *testing.T, key Key) {
				t.Helper()
				release, acquired, err := TryAcquirePendingImageJobLock(key)
				if err != nil || !acquired {
					t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
				}
				t.Cleanup(release)
			},
			wantHeld: true,
		},
		{
			name: "flock failure reports an error",
			arrange: func(t *testing.T, key Key) {
				t.Helper()
				release, acquired, err := TryAcquirePendingImageJobLock(key)
				if err != nil || !acquired {
					t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
				}
				release()
				original := flockPendingImageJobLock
				flockPendingImageJobLock = func(*os.File) error { return flockErr }
				t.Cleanup(func() { flockPendingImageJobLock = original })
			},
			wantHeld:        false,
			wantErr:         flockErr,
			wantErrContains: "flock background job lock",
		},
		{
			name: "open failure reports an error",
			arrange: func(t *testing.T, key Key) {
				t.Helper()
				lockDir := ProjectVMLockDir(key)
				if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
					t.Fatalf("mkdir lock parent: %v", err)
				}
				if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
					t.Fatalf("write lock dir blocker: %v", err)
				}
			},
			wantHeld:        false,
			wantErr:         syscall.ENOTDIR,
			wantErrContains: "open background job lock",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			key := Key{Slug: "probe", Agent: "opencode"}
			if tc.arrange != nil {
				tc.arrange(t, key)
			}

			held, err := probePendingImageJobLock(key)
			if held != tc.wantHeld {
				t.Errorf("probePendingImageJobLock() held = %v, want %v", held, tc.wantHeld)
			}
			if tc.wantErr == nil {
				if err != nil {
					t.Errorf("probePendingImageJobLock() error = %v, want nil", err)
				}
			} else {
				if !errors.Is(err, tc.wantErr) {
					t.Errorf("probePendingImageJobLock() error = %v, want it to wrap %v", err, tc.wantErr)
				}
				if tc.wantErrContains != "" && !strings.Contains(err.Error(), tc.wantErrContains) {
					t.Errorf("probePendingImageJobLock() error = %v, want it to contain %q",
						err, tc.wantErrContains)
				}
			}
			if tc.wantNoLockDir {
				if _, statErr := os.Stat(ProjectVMLockDir(key)); !os.IsNotExist(statErr) {
					t.Errorf("probe created lock dir (stat err = %v), want read-only probe", statErr)
				}
				lockPath := filepath.Join(ProjectVMLockDir(key), pendingImageJobLockName)
				if _, statErr := os.Stat(lockPath); !os.IsNotExist(statErr) {
					t.Errorf("probe created lock file (stat err = %v), want read-only probe", statErr)
				}
			}
		})
	}
}

func TestLivePendingImageJobKeysErrorPaths(t *testing.T) {
	t.Run("rejects relative state root", func(t *testing.T) {
		withRelativeStateRoot(t)
		live, err := LivePendingImageJobKeys([]Key{{Slug: "proj", Agent: "opencode"}})
		if err == nil || !strings.Contains(err.Error(), "is not absolute") {
			t.Fatalf("LivePendingImageJobKeys error = %v, want absolute-path rejection", err)
		}
		if live != nil {
			t.Errorf("live = %v, want nil map on probe failure", live)
		}
		if _, statErr := os.Stat("state"); !os.IsNotExist(statErr) {
			t.Errorf("relative state dir was created (stat err = %v), want read-only rejection", statErr)
		}
	})

	t.Run("reports non-contention flock failure", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		key := Key{Slug: "proj", Agent: "opencode"}
		release, acquired, err := TryAcquirePendingImageJobLock(key)
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
		}
		release()

		flockErr := errors.New("flock boom")
		orig := flockPendingImageJobLock
		flockPendingImageJobLock = func(*os.File) error { return flockErr }
		t.Cleanup(func() { flockPendingImageJobLock = orig })

		live, err := LivePendingImageJobKeys([]Key{key})
		if !errors.Is(err, flockErr) {
			t.Fatalf("LivePendingImageJobKeys error = %v, want wrapped %v", err, flockErr)
		}
		if !strings.Contains(err.Error(), "flock background job lock") {
			t.Errorf("LivePendingImageJobKeys error = %v, want flock context", err)
		}
		if live != nil {
			t.Errorf("live = %v, want nil map on probe failure", live)
		}
	})
}

func TestLivePendingImageJobKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	held := Key{Slug: "proj", Agent: "opencode"}
	free := Key{Slug: "proj", Agent: "pi"}
	release, acquired, err := TryAcquirePendingImageJobLock(held)
	if err != nil || !acquired {
		t.Fatalf("TryAcquirePendingImageJobLock = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()

	live, err := LivePendingImageJobKeys([]Key{held, free})
	if err != nil {
		t.Fatalf("LivePendingImageJobKeys: %v", err)
	}
	if _, ok := live[held]; !ok {
		t.Errorf("live keys = %v, want %v reported held", live, held)
	}
	if _, ok := live[free]; ok {
		t.Errorf("live keys = %v, want %v reported free", live, free)
	}

	lockDir := ProjectVMLockDir(Key{Slug: "broken", Agent: "opencode"})
	if err := os.MkdirAll(filepath.Dir(lockDir), 0o700); err != nil {
		t.Fatalf("mkdir lock parent: %v", err)
	}
	if err := os.WriteFile(lockDir, []byte("not a dir"), 0o600); err != nil {
		t.Fatalf("write lock dir file: %v", err)
	}
	if _, err := LivePendingImageJobKeys([]Key{{Slug: "broken", Agent: "opencode"}}); err == nil ||
		!errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("LivePendingImageJobKeys error = %v, want wrapped ENOTDIR lock error", err)
	}
}

func TestPendingImageJobLockKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	keys, err := PendingImageJobLockKeys()
	if err != nil || len(keys) != 0 {
		t.Fatalf("PendingImageJobLockKeys with no locks dir = (%v, %v), want empty", keys, err)
	}
	first := Key{Slug: "alpha", Agent: "opencode"}
	second := Key{Slug: "proj", Agent: "pi"}
	third := Key{Slug: "proj", Agent: "opencode"}
	for _, key := range []Key{first, second, third} {
		release, acquired, err := TryAcquirePendingImageJobLock(key)
		if err != nil || !acquired {
			t.Fatalf("TryAcquirePendingImageJobLock(%v) = (acquired %v, %v), want acquired", key, acquired, err)
		}
		defer release()
	}
	if err := os.MkdirAll(filepath.Join(locksDir(), "proj", "empty-agent"), 0o700); err != nil {
		t.Fatalf("mkdir empty agent lock dir: %v", err)
	}
	stray := filepath.Join(locksDir(), "proj", "stray-file")
	if err := os.WriteFile(stray, []byte("ignore"), 0o600); err != nil {
		t.Fatalf("write stray lock-dir file: %v", err)
	}

	keys, err = PendingImageJobLockKeys()
	if err != nil {
		t.Fatalf("PendingImageJobLockKeys: %v", err)
	}
	want := []Key{first, third, second}
	if len(keys) != len(want) || keys[0] != want[0] || keys[1] != want[1] || keys[2] != want[2] {
		t.Fatalf("PendingImageJobLockKeys = %v, want %v", keys, want)
	}
}

func TestPendingImageJobLockKeysErrorPaths(t *testing.T) {
	t.Run("rejects relative state root", func(t *testing.T) {
		withRelativeStateRoot(t)
		if keys, err := PendingImageJobLockKeys(); err == nil || keys != nil {
			t.Fatalf("PendingImageJobLockKeys = (%v, %v), want absolute-path rejection", keys, err)
		}
	})
	t.Run("reports locks root read error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		root := locksDir()
		if err := os.MkdirAll(filepath.Dir(root), 0o700); err != nil {
			t.Fatalf("mkdir state root: %v", err)
		}
		if err := os.WriteFile(root, []byte("not a dir"), 0o600); err != nil {
			t.Fatalf("write locks file: %v", err)
		}
		if _, err := PendingImageJobLockKeys(); err == nil {
			t.Fatal("PendingImageJobLockKeys error = nil, want locks root read error")
		}
	})
	t.Run("reports slug dir read errors", func(t *testing.T) {
		for _, missing := range []bool{false, true} {
			t.Run(map[bool]string{false: "hard error", true: "disappeared"}[missing], func(t *testing.T) {
				configpathstest.WithMockConfigPaths(t)
				if err := os.MkdirAll(filepath.Join(locksDir(), "proj"), 0o700); err != nil {
					t.Fatalf("mkdir slug lock dir: %v", err)
				}
				realReadDir := readPendingImageLockDir
				readPendingImageLockDir = func(path string) ([]os.DirEntry, error) {
					if filepath.Base(path) == "proj" {
						if missing {
							return nil, os.ErrNotExist
						}
						return nil, errors.New("read boom")
					}
					return realReadDir(path)
				}
				t.Cleanup(func() { readPendingImageLockDir = realReadDir })
				keys, err := PendingImageJobLockKeys()
				if missing {
					if err != nil || len(keys) != 0 {
						t.Fatalf("PendingImageJobLockKeys = (%v, %v), want empty for disappeared slug dir", keys, err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "read boom") {
					t.Fatalf("PendingImageJobLockKeys error = %v, want slug read error", err)
				}
			})
		}
	})
	t.Run("reports lock file stat error", func(t *testing.T) {
		configpathstest.WithMockConfigPaths(t)
		agentDir := filepath.Join(locksDir(), "proj", "opencode")
		if err := os.MkdirAll(agentDir, 0o700); err != nil {
			t.Fatalf("mkdir agent lock dir: %v", err)
		}
		realStat := statPendingImageLockFile
		statPendingImageLockFile = func(string) (os.FileInfo, error) {
			return nil, errors.New("stat boom")
		}
		t.Cleanup(func() { statPendingImageLockFile = realStat })
		if _, err := PendingImageJobLockKeys(); err == nil || !strings.Contains(err.Error(), "stat boom") {
			t.Fatalf("PendingImageJobLockKeys error = %v, want stat error", err)
		}
	})
}
