package main

import (
	"io"
	"os"
	"testing"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func TestMainUsesRunAndExitStatus(t *testing.T) {
	originalRun, originalExit := run, exit
	t.Cleanup(func() {
		run = originalRun
		exit = originalExit
	})

	gotStatus := -1
	exit = func(status int) {
		gotStatus = status
	}
	run = func(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
		if len(args) != 1 || args[0] != "--help" {
			t.Errorf("run args = %v, want [--help]", args)
		}
		if stdin == nil || stdout == nil || stderr == nil {
			t.Error("run streams must not be nil")
		}
		return 7
	}

	originalArgs := append([]string(nil), os.Args...)
	os.Args = []string{"coveragepatch", "--help"}
	defer func() {
		os.Args = originalArgs
	}()

	main()

	if gotStatus != 7 {
		t.Errorf("exit status = %d, want 7", gotStatus)
	}
}
