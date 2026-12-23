package guesthelper

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func TestSplitHeaderRejectsOversizedPrefixAtBoundary(t *testing.T) {
	prefix := append(bytes.Repeat([]byte("a"), curlMaxHeaderBytes+1), "\r\n\r"...)
	block, rest, found, tooLarge := splitHeader(prefix, []byte("\nbody"))
	if !tooLarge || found || block != nil || rest != nil {
		t.Fatalf(
			"splitHeader() = (%q, %q, found=%v, tooLarge=%v), want tooLarge rejection",
			block, rest, found, tooLarge,
		)
	}
}

type legacyFSTestSandbox struct {
	result msb.ShellResult
	err    error
	calls  int
}

func (*legacyFSTestSandbox) Shell(context.Context, string, msb.ExecRequest) (msb.ShellResult, error) {
	panic("Shell must not be called")
}

func (s *legacyFSTestSandbox) Exec(
	context.Context,
	string,
	[]string,
	msb.ExecRequest,
) (msb.ShellResult, error) {
	s.calls++
	return s.result, s.err
}

func (*legacyFSTestSandbox) FS() msb.SandboxFS { return nil }

func TestRunLegacyFSReportsInvalidAndFailedCommands(t *testing.T) {
	t.Run("invalid request", func(t *testing.T) {
		sb := &legacyFSTestSandbox{}
		err := runLegacyFS(context.Background(), sb, []string{"disk"})
		if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "invalid request") {
			t.Fatalf("runLegacyFS error = %v, want invalid request failure", err)
		}
		if sb.calls != 0 {
			t.Errorf("Exec calls = %d, want none for an invalid request", sb.calls)
		}
	})

	t.Run("exec error", func(t *testing.T) {
		sentinel := errors.New("exec boom")
		sb := &legacyFSTestSandbox{err: sentinel}
		err := runLegacyFS(context.Background(), sb, []string{"chmod", "0755", "/path"})
		if !errors.Is(err, sentinel) {
			t.Fatalf("runLegacyFS error = %v, want exec error", err)
		}
	})

	t.Run("nonzero exit", func(t *testing.T) {
		sb := &legacyFSTestSandbox{
			result: msbtest.NewTestResult(false, guest.ExitFailure, "", "permission denied", nil),
		}
		err := runLegacyFS(context.Background(), sb, []string{"chmod", "0755", "/path"})
		if !errors.Is(err, ErrFailed) || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("runLegacyFS error = %v, want failed command diagnostic", err)
		}
	})
}

func TestLegacyFSCommandMapsHelperArgs(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantCmd   string
		wantArgs  []string
		wantValid bool
	}{
		{
			name:      "chmod",
			args:      []string{"chmod", "0755", "/a"},
			wantCmd:   "chmod",
			wantArgs:  []string{"0755", "/a"},
			wantValid: true,
		},
		{
			name:      "chown",
			args:      []string{"chown", "dev:dev", "/a"},
			wantCmd:   "chown",
			wantArgs:  []string{"dev:dev", "/a"},
			wantValid: true,
		},
		{
			name:      "chown recursive",
			args:      []string{"chown", "--recursive", "dev:dev", "/a"},
			wantCmd:   "chown",
			wantArgs:  []string{"-R", "dev:dev", "/a"},
			wantValid: true,
		},
		{
			name:      "mkdir",
			args:      []string{"mkdir", "/a", "/b"},
			wantCmd:   "mkdir",
			wantArgs:  []string{"-p", "/a", "/b"},
			wantValid: true,
		},
		{
			name:      "ln",
			args:      []string{"ln", "/target", "/link"},
			wantCmd:   "ln",
			wantArgs:  []string{"-sfn", "/target", "/link"},
			wantValid: true,
		},
		{name: "no args", args: nil, wantValid: false},
		{name: "chmod without paths", args: []string{"chmod", "0755"}, wantValid: false},
		{name: "chown without paths", args: []string{"chown", "dev:dev"}, wantValid: false},
		{name: "chown recursive without path", args: []string{"chown", "--recursive", "dev:dev"}, wantValid: false},
		{name: "mkdir without paths", args: []string{"mkdir"}, wantValid: false},
		{name: "ln wrong arity", args: []string{"ln", "/target"}, wantValid: false},
		{name: "unknown verb", args: []string{"disk"}, wantValid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			command, args, valid := legacyFSCommand(tc.args)
			if valid != tc.wantValid || command != tc.wantCmd || !slices.Equal(args, tc.wantArgs) {
				t.Errorf(
					"legacyFSCommand(%v) = (%q, %v, %v), want (%q, %v, %v)",
					tc.args, command, args, valid, tc.wantCmd, tc.wantArgs, tc.wantValid,
				)
			}
		})
	}
}
