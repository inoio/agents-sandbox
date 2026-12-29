package guesthelper_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func TestFSVerbsBuildDirectRootArgv(t *testing.T) {
	cases := []struct {
		name string
		run  func(context.Context, *recordingSandbox) error
		want []string
	}{
		{
			name: "chmod",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.Chmod(ctx, sb, 0o755, "/one", "/two")
			},
			want: []string{"chmod", "0755", "/one", "/two"},
		},
		{
			name: "chown",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.Chown(ctx, sb, "dev:dev", "/one", "/two")
			},
			want: []string{"chown", "dev:dev", "/one", "/two"},
		},
		{
			name: "chown recursive",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.ChownRecursive(ctx, sb, "dev:dev", "/home")
			},
			want: []string{"chown", "--recursive", "dev:dev", "/home"},
		},
		{
			name: "mkdir",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.MkdirAll(ctx, sb, "/run/a", "/var/lib/b")
			},
			want: []string{"mkdir", "/run/a", "/var/lib/b"},
		},
		{
			name: "ln",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.SymlinkReplace(ctx, sb, "/run/socket", "/var/run/socket")
			},
			want: []string{"ln", "/run/socket", "/var/run/socket"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var shellCalls []string
			sandbox := newRecordingSandbox()
			sandbox.ShellCalls = &shellCalls
			if err := tc.run(context.Background(), sandbox); err != nil {
				t.Fatalf("%s error = %v", tc.name, err)
			}
			if len(sandbox.execCalls) != 1 {
				t.Fatalf("Exec calls = %d, want 1", len(sandbox.execCalls))
			}
			call := sandbox.execCalls[0]
			if call.command != guest.HelperPath {
				t.Errorf("Exec command = %q, want %q", call.command, guest.HelperPath)
			}
			if diff := cmp.Diff(tc.want, call.args); diff != "" {
				t.Errorf("Exec args = %#v, want %#v (-want +got):\n%s", call.args, tc.want, diff)
			}
			if call.req.User != guest.RootUser {
				t.Errorf("Exec user = %q, want %q", call.req.User, guest.RootUser)
			}
			if call.req.StdinBytes != nil || call.req.StdinPipe {
				t.Errorf("Exec request carries stdin: %+v", call.req)
			}
			if len(shellCalls) != 0 {
				t.Errorf("Shell calls = %#v, want none", shellCalls)
			}
		})
	}
}

func TestChmodFormatsPermissionBitsOnly(t *testing.T) {
	sandbox := newRecordingSandbox()
	if err := guesthelper.Chmod(context.Background(), sandbox, 0o640|os.ModeSetuid, "/file"); err != nil {
		t.Fatalf("Chmod error = %v", err)
	}
	want := []string{"chmod", "0640", "/file"}
	if diff := cmp.Diff(want, sandbox.execCalls[0].args); diff != "" {
		t.Errorf("Exec args = %#v, want %#v (-want +got):\n%s", sandbox.execCalls[0].args, want, diff)
	}
}

func TestFSVerbsMapHelperFailuresToSanitizedErrors(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execResult = msbtest.NewTestResult(false, guest.ExitFailure, "", "chown failed: permission denied", nil)

	err := guesthelper.ChownRecursive(context.Background(), sandbox, "dev:dev", "/home")
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("error = %v, want ErrFailed", err)
	}
	if !strings.Contains(err.Error(), "chown failed: permission denied") {
		t.Errorf("error = %v, want helper diagnostic", err)
	}
}

func TestFSVerbsMapUsageFailureToFailed(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.execResult = msbtest.NewTestResult(false, guest.ExitUsage, "", "invalid request", nil)

	err := guesthelper.MkdirAll(context.Background(), sandbox, "/path")
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("error = %v, want ErrFailed", err)
	}
	if !strings.Contains(err.Error(), "invalid request") {
		t.Errorf("error = %v, want invalid request diagnostic", err)
	}
}

func TestFSVerbsPropagateTransportErrors(t *testing.T) {
	sentinel := errors.New("transport boom")
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	sandbox.execErr = sentinel

	err := guesthelper.SymlinkReplace(context.Background(), sandbox, "/target", "/link")
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want transport cause", err)
	}
}

func TestFSVerbsReportMissingHelperAndRunNoLegacyCommand(t *testing.T) {
	cases := []struct {
		name string
		run  func(context.Context, *recordingSandbox) error
	}{
		{
			name: "chmod",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.Chmod(ctx, sb, 0o755, "/one", "/two")
			},
		},
		{
			name: "chown",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.Chown(ctx, sb, "dev:dev", "/one", "/two")
			},
		},
		{
			name: "chown recursive",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.ChownRecursive(ctx, sb, "dev:dev", "/home")
			},
		},
		{
			name: "mkdir",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.MkdirAll(ctx, sb, "/run/a", "/var/lib/b")
			},
		},
		{
			name: "ln",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.SymlinkReplace(ctx, sb, "/run/socket", "/var/run/socket")
			},
		},
	}
	for _, tc := range cases {
		for _, helperOutcome := range []string{"exec error", "exit 127"} {
			t.Run(tc.name+"/"+helperOutcome, func(t *testing.T) {
				sandbox := newRecordingSandbox()
				sandbox.FSValue_ = msbtest.NewTestFS(nil)
				helperErr := errors.New("helper absent")
				sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
					if command != guest.HelperPath {
						t.Fatalf("unexpected guest command %q", command)
					}
					if helperOutcome == "exec error" {
						return nil, helperErr
					}
					return msbtest.NewTestResult(false, 127, "", "not found", nil), nil
				}
				err := tc.run(context.Background(), sandbox)
				if !errors.Is(err, guesthelper.ErrFailed) {
					t.Fatalf("%s error = %v, want ErrFailed", tc.name, err)
				}
				if !strings.Contains(err.Error(), "guest helper missing") ||
					!strings.Contains(err.Error(), "rebuild the runner image") {
					t.Errorf("%s error = %v, want helper-missing rebuild guidance", tc.name, err)
				}
				if len(sandbox.execCalls) != 1 {
					t.Fatalf("Exec calls = %d, want only the helper attempt", len(sandbox.execCalls))
				}
				if command := sandbox.execCalls[0].command; command != guest.HelperPath {
					t.Errorf("Exec command = %q, want %q", command, guest.HelperPath)
				}
				for _, legacy := range []string{"chmod", "chown", "mkdir", "ln"} {
					if sandbox.execCalls[0].command == legacy {
						t.Errorf("missing helper must not execute legacy %q command", legacy)
					}
				}
			})
		}
	}
}

func TestFSVerbsMapNotFoundExitToHelperFailureWhenHelperIsPresent(t *testing.T) {
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	sandbox.execResult = msbtest.NewTestResult(false, 127, "", "not found", nil)

	err := guesthelper.Chmod(context.Background(), sandbox, 0o755, "/one")
	if !errors.Is(err, guesthelper.ErrFailed) {
		t.Fatalf("error = %v, want ErrFailed", err)
	}
	if strings.Contains(err.Error(), "guest helper missing") {
		t.Errorf("error = %v, want the helper exit failure rather than missing-helper guidance", err)
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error = %v, want the helper diagnostic", err)
	}
	if len(sandbox.execCalls) != 1 {
		t.Fatalf("Exec calls = %d, want only the helper attempt", len(sandbox.execCalls))
	}
}

func TestRequireReportsInstalledAndMissingHelper(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
		if err := guesthelper.Require(context.Background(), sandbox); err != nil {
			t.Fatalf("Require error = %v, want nil", err)
		}
		if len(sandbox.execCalls) != 0 {
			t.Errorf("Exec calls = %d, want none for the filesystem existence probe", len(sandbox.execCalls))
		}
	})

	t.Run("missing", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		sandbox.FSValue_ = msbtest.NewTestFS(nil)
		err := guesthelper.Require(context.Background(), sandbox)
		if !errors.Is(err, guesthelper.ErrHelperMissing) || !errors.Is(err, guesthelper.ErrFailed) {
			t.Fatalf("Require error = %v, want helper-missing and failed sentinels", err)
		}
		if !strings.Contains(err.Error(), "rebuild the runner image") {
			t.Errorf("Require error = %v, want rebuild guidance", err)
		}
	})

	t.Run("check error", func(t *testing.T) {
		sandbox := newRecordingSandbox()
		cause := errors.New("exists boom")
		sandbox.FSValue_ = existsErrorFS{TestFS: msbtest.NewTestFS(nil), err: cause}
		err := guesthelper.Require(context.Background(), sandbox)
		if errors.Is(err, guesthelper.ErrHelperMissing) {
			t.Fatalf("Require error = %v, want probe failure without helper-missing sentinel", err)
		}
		if !errors.Is(err, cause) {
			t.Fatalf("Require error = %v, want wrapped probe failure %v", err, cause)
		}
	})
}

func TestFSVerbsDoNotFallBackWhenHelperIsPresent(t *testing.T) {
	sentinel := errors.New("helper failed")
	sandbox := newRecordingSandbox()
	sandbox.FSValue_ = msbtest.NewTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	sandbox.execErr = sentinel

	err := guesthelper.Chmod(context.Background(), sandbox, 0o755, "/one")
	if !errors.Is(err, sentinel) {
		t.Fatalf("error = %v, want helper failure", err)
	}
	if len(sandbox.execCalls) != 1 {
		t.Fatalf("Exec calls = %d, want only the helper attempt", len(sandbox.execCalls))
	}
}
