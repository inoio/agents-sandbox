package hostlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAcquireExclusiveCreatesPrivateDirAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "locks")

	release, err := AcquireExclusive(dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireExclusive: %v", err)
	}
	defer release()

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
	fileInfo, err := os.Stat(filepath.Join(dir, "test.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode = %o, want 600", got)
	}
}

func TestAcquireExclusiveHoldsLockUntilRelease(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireExclusive(dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireExclusive: %v", err)
	}

	if err := tryLock(t, filepath.Join(dir, "test.lock")); !IsContention(err) {
		t.Fatalf("second lock while held: error = %v, want contention", err)
	}
	release()
	if err := tryLock(t, filepath.Join(dir, "test.lock")); err != nil {
		t.Fatalf("second lock after release: %v", err)
	}
}

func TestAcquireExclusiveMkdirError(t *testing.T) {
	parentFile := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parentFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireExclusive(filepath.Join(parentFile, "dir"), "test.lock")
	if !errors.Is(err, syscall.ENOTDIR) {
		t.Fatalf("AcquireExclusive() error = %v, want the mkdir failure", err)
	}
	if !strings.Contains(err.Error(), "create lock dir") {
		t.Errorf("AcquireExclusive() error = %v, want mkdir context", err)
	}
}

func TestAcquireExclusiveOpenError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "test.lock"), 0o700); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireExclusive(dir, "test.lock")
	if !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("AcquireExclusive() error = %v, want the open failure", err)
	}
	if !strings.Contains(err.Error(), "open lock") {
		t.Errorf("AcquireExclusive() error = %v, want open context", err)
	}
}

func TestAcquireExclusiveFlockError(t *testing.T) {
	wantErr := errors.New("flock failed")
	original := flock
	flock = func(int, int) error { return wantErr }
	t.Cleanup(func() { flock = original })

	dir := t.TempDir()
	_, err := AcquireExclusive(dir, "test.lock")
	if !errors.Is(err, wantErr) {
		t.Fatalf("AcquireExclusive() error = %v, want %v", err, wantErr)
	}
	if want := "flock " + filepath.Join(dir, "test.lock"); !strings.Contains(err.Error(), want) {
		t.Errorf("AcquireExclusive() error = %v, want it to name %q", err, want)
	}
}

func TestExclusiveBlocksNonBlockingSecondLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.lock")
	f := openFile(t, path)
	if err := Exclusive(f); err != nil {
		t.Fatalf("Exclusive: %v", err)
	}

	if err := tryLock(t, path); !IsContention(err) {
		t.Fatalf("ExclusiveNonBlocking while held: error = %v, want contention", err)
	}
}

func TestIsContention(t *testing.T) {
	tests := []struct {
		err  error
		want bool
	}{
		{syscall.EWOULDBLOCK, true},
		{syscall.EAGAIN, true},
		{fmt.Errorf("wrapped: %w", syscall.EWOULDBLOCK), true},
		{syscall.EBADF, false},
		{errors.New("other"), false},
		{nil, false},
	}
	for _, test := range tests {
		if got := IsContention(test.err); got != test.want {
			t.Errorf("IsContention(%v) = %v, want %v", test.err, got, test.want)
		}
	}
}

func tryLock(t *testing.T, path string) error {
	t.Helper()
	return ExclusiveNonBlocking(openFile(t, path))
}

func openFile(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestAcquireSharedAdmitsSharersAndExcludesExclusive(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.lock")
	release, err := AcquireShared(dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireShared: %v", err)
	}

	if err := trySharedLock(t, path); err != nil {
		t.Fatalf("second shared lock while shared is held: %v", err)
	}
	if err := tryLock(t, path); !IsContention(err) {
		t.Fatalf("exclusive lock while shared is held: error = %v, want contention", err)
	}
	release()
}

func TestAcquireSharedReleaseAdmitsExclusive(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireShared(dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireShared: %v", err)
	}
	release()

	if err := tryLock(t, filepath.Join(dir, "test.lock")); err != nil {
		t.Fatalf("exclusive lock after shared release: %v", err)
	}
}

func TestSharedNonBlockingContendsWithExclusive(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.lock")
	if err := Exclusive(openFile(t, path)); err != nil {
		t.Fatalf("Exclusive: %v", err)
	}

	if err := SharedNonBlocking(openFile(t, path)); !IsContention(err) {
		t.Fatalf("shared lock while exclusive is held: error = %v, want contention", err)
	}
}

func TestSharedNonBlockingAdmitsConcurrentSharedHolders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.lock")
	if err := SharedNonBlocking(openFile(t, path)); err != nil {
		t.Fatalf("first SharedNonBlocking: %v", err)
	}
	if err := SharedNonBlocking(openFile(t, path)); err != nil {
		t.Fatalf("second SharedNonBlocking while shared is held: %v", err)
	}
}

func TestSharedNonBlockingFlockError(t *testing.T) {
	wantErr := errors.New("flock failed")
	original := flock
	flock = func(int, int) error { return wantErr }
	t.Cleanup(func() { flock = original })

	if err := SharedNonBlocking(openFile(t, filepath.Join(t.TempDir(), "test.lock"))); !errors.Is(err, wantErr) {
		t.Fatalf("SharedNonBlocking() error = %v, want %v", err, wantErr)
	}
}

func TestAcquireSharedFlockError(t *testing.T) {
	wantErr := errors.New("flock failed")
	original := flock
	flock = func(int, int) error { return wantErr }
	t.Cleanup(func() { flock = original })

	if _, err := AcquireShared(t.TempDir(), "test.lock"); !errors.Is(err, wantErr) {
		t.Fatalf("AcquireShared() error = %v, want %v", err, wantErr)
	}
}

func trySharedLock(t *testing.T, path string) error {
	t.Helper()
	return flock(int(openFile(t, path).Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
}

func TestTryAcquireExclusiveCreatesPrivateDirAndFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "locks")

	release, acquired, err := TryAcquireExclusive(dir, "test.lock")
	if err != nil || !acquired {
		t.Fatalf("TryAcquireExclusive = (acquired %v, %v), want acquired", acquired, err)
	}
	defer release()

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("dir mode = %o, want 700", got)
	}
	fileInfo, err := os.Stat(filepath.Join(dir, "test.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if got := fileInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("file mode = %o, want 600", got)
	}
}

func TestTryAcquireExclusiveReportsContentionWithoutError(t *testing.T) {
	dir := t.TempDir()
	release, acquired, err := TryAcquireExclusive(dir, "test.lock")
	if err != nil || !acquired {
		t.Fatalf("TryAcquireExclusive = (acquired %v, %v), want acquired", acquired, err)
	}

	if secondRelease, acquired, err := TryAcquireExclusive(
		dir,
		"test.lock",
	); err != nil || acquired ||
		secondRelease != nil {
		t.Fatalf(
			"second TryAcquireExclusive = (release set=%v, acquired %v, %v), want contention",
			secondRelease != nil,
			acquired,
			err,
		)
	}

	release()
	secondRelease, acquired, err := TryAcquireExclusive(dir, "test.lock")
	if err != nil || !acquired {
		t.Fatalf("TryAcquireExclusive after release = (acquired %v, %v), want acquired", acquired, err)
	}
	secondRelease()
}

func TestTryAcquireExclusiveFlockError(t *testing.T) {
	wantErr := errors.New("flock failed")
	original := flock
	flock = func(int, int) error { return wantErr }
	t.Cleanup(func() { flock = original })

	release, acquired, err := TryAcquireExclusive(t.TempDir(), "test.lock")
	if acquired || release != nil || !errors.Is(err, wantErr) {
		t.Fatalf(
			"TryAcquireExclusive = (release set=%v, acquired %v, %v), want false, false, %v",
			release != nil,
			acquired,
			err,
			wantErr,
		)
	}
}

func TestAcquireWithTakesTheLockItIsGiven(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireExclusive(dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireExclusive: %v", err)
	}

	if _, err := AcquireWith(dir, "test.lock", ExclusiveNonBlocking); !IsContention(err) {
		t.Fatalf("AcquireWith(ExclusiveNonBlocking) on a held lock = %v, want contention", err)
	}
	release()
	second, err := AcquireWith(dir, "test.lock", ExclusiveNonBlocking)
	if err != nil {
		t.Fatalf("AcquireWith(ExclusiveNonBlocking) on a free lock: %v", err)
	}
	second()
}

func TestAcquireExclusiveContextOpenError(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "test.lock"), 0o700); err != nil {
		t.Fatal(err)
	}

	_, err := AcquireExclusiveContext(context.Background(), dir, "test.lock")
	if !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("AcquireExclusiveContext() error = %v, want the open failure", err)
	}
	if !strings.Contains(err.Error(), "open lock") {
		t.Errorf("AcquireExclusiveContext() error = %v, want open context", err)
	}
}

func TestAcquireExclusiveContextFlockError(t *testing.T) {
	wantErr := errors.New("flock failed")
	original := flock
	lockedFd := -1
	flock = func(fd, _ int) error {
		lockedFd = fd
		return wantErr
	}
	t.Cleanup(func() { flock = original })

	dir := t.TempDir()
	_, err := AcquireExclusiveContext(context.Background(), dir, "test.lock")
	if !errors.Is(err, wantErr) {
		t.Fatalf("AcquireExclusiveContext() error = %v, want %v", err, wantErr)
	}
	if want := "flock " + filepath.Join(dir, "test.lock"); !strings.Contains(err.Error(), want) {
		t.Errorf("AcquireExclusiveContext() error = %v, want it to name %q", err, want)
	}
	if _, readErr := syscall.Read(lockedFd, make([]byte, 1)); !errors.Is(readErr, syscall.EBADF) {
		t.Errorf("read on the failed lock fd = %v, want EBADF (the file must be closed)", readErr)
	}
}

func TestAcquireExclusiveContextCancelsWait(t *testing.T) {
	dir := t.TempDir()
	release, err := AcquireExclusive(dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireExclusive: %v", err)
	}
	defer release()

	contended := make(chan struct{}, 1)
	previousHook := SetWaitAttemptHookForTest(func() {
		select {
		case contended <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { SetWaitAttemptHookForTest(previousHook) })

	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		acquired, acquireErr := AcquireExclusiveContext(ctx, dir, "test.lock")
		if acquireErr == nil {
			acquired()
		}
		result <- acquireErr
	}()
	select {
	case <-contended:
	case <-time.After(2 * time.Second):
		t.Fatal("the waiter never reached lock contention")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("AcquireExclusiveContext error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancelling the context did not stop AcquireExclusiveContext")
	}

	release()
	acquired, err := AcquireExclusiveContext(context.Background(), dir, "test.lock")
	if err != nil {
		t.Fatalf("AcquireExclusiveContext after release: %v", err)
	}
	acquired()
}
