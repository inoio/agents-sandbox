package guesthelper_test

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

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
			if !slices.Equal(call.args, tc.want) {
				t.Errorf("Exec args = %#v, want %#v", call.args, tc.want)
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
	if !slices.Equal(sandbox.execCalls[0].args, want) {
		t.Errorf("Exec args = %#v, want %#v", sandbox.execCalls[0].args, want)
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

func TestFSVerbsFallBackToLegacyCommandsForRetainedImages(t *testing.T) {
	cases := []struct {
		name     string
		run      func(context.Context, *recordingSandbox) error
		wantCmd  string
		wantArgs []string
	}{
		{
			name: "chmod",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.Chmod(ctx, sb, 0o755, "/one", "/two")
			},
			wantCmd:  "chmod",
			wantArgs: []string{"0755", "/one", "/two"},
		},
		{
			name: "chown",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.Chown(ctx, sb, "dev:dev", "/one", "/two")
			},
			wantCmd:  "chown",
			wantArgs: []string{"dev:dev", "/one", "/two"},
		},
		{
			name: "chown recursive",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.ChownRecursive(ctx, sb, "dev:dev", "/home")
			},
			wantCmd:  "chown",
			wantArgs: []string{"-R", "dev:dev", "/home"},
		},
		{
			name: "mkdir",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.MkdirAll(ctx, sb, "/run/a", "/var/lib/b")
			},
			wantCmd:  "mkdir",
			wantArgs: []string{"-p", "/run/a", "/var/lib/b"},
		},
		{
			name: "ln",
			run: func(ctx context.Context, sb *recordingSandbox) error {
				return guesthelper.SymlinkReplace(ctx, sb, "/run/socket", "/var/run/socket")
			},
			wantCmd:  "ln",
			wantArgs: []string{"-sfn", "/run/socket", "/var/run/socket"},
		},
	}
	for _, tc := range cases {
		for _, helperOutcome := range []string{"exec error", "exit 127"} {
			t.Run(tc.name+"/"+helperOutcome, func(t *testing.T) {
				sandbox := newRecordingSandbox()
				sandbox.FSValue_ = msbtest.NewTestFS(nil)
				helperErr := errors.New("helper absent")
				sandbox.execFn = func(command string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
					if command == guest.HelperPath {
						if helperOutcome == "exec error" {
							return nil, helperErr
						}
						return msbtest.NewTestResult(false, 127, "", "not found", nil), nil
					}
					return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
				}
				if err := tc.run(context.Background(), sandbox); err != nil {
					t.Fatalf("%s error = %v", tc.name, err)
				}
				if len(sandbox.execCalls) != 2 {
					t.Fatalf("Exec calls = %d, want helper attempt plus legacy command", len(sandbox.execCalls))
				}
				legacy := sandbox.execCalls[1]
				if legacy.command != tc.wantCmd || !slices.Equal(legacy.args, tc.wantArgs) {
					t.Errorf("legacy call = %q %#v, want %q %#v", legacy.command, legacy.args, tc.wantCmd, tc.wantArgs)
				}
				if legacy.req.User != guest.RootUser {
					t.Errorf("legacy user = %q, want %q", legacy.req.User, guest.RootUser)
				}
			})
		}
	}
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
