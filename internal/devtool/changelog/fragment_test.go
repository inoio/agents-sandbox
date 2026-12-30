package changelog

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/devtool/gh"
	"github.com/inoio/agents-sandbox/internal/devtool/git"
)

type fakeGitRunner struct {
	run func(ctx context.Context, repo string, args []string) (string, error)
}

func (r fakeGitRunner) Run(ctx context.Context, repo string, args ...string) (string, error) {
	if r.run == nil {
		panic("unexpected git Run call")
	}
	return r.run(ctx, repo, args)
}

func (r fakeGitRunner) RunInput(context.Context, string, string, ...string) (string, error) {
	panic("unexpected git RunInput call")
}

func rootGitRunner(root string) fakeGitRunner {
	return fakeGitRunner{run: func(_ context.Context, _ string, args []string) (string, error) {
		if !slices.Equal(args, []string{"rev-parse", "--show-toplevel"}) {
			panic(fmt.Sprintf("unexpected git args: %v", args))
		}
		return root, nil
	}}
}

func unusedGitRunner(t *testing.T) fakeGitRunner {
	t.Helper()
	return fakeGitRunner{run: func(context.Context, string, []string) (string, error) {
		t.Error("git must not be called")
		return "", errors.New("unexpected git call")
	}}
}

func unusedGHRunner(t *testing.T) gh.RunnerFunc {
	t.Helper()
	return func(context.Context, ...string) (string, error) {
		t.Error("gh must not be called")
		return "", errors.New("unexpected gh call")
	}
}

func TestRunNextNumber(t *testing.T) {
	t.Run("creates next numbered fragment", func(t *testing.T) {
		root := t.TempDir()
		var gotRepo string
		gitRunner := fakeGitRunner{run: func(_ context.Context, repo string, args []string) (string, error) {
			gotRepo = repo
			if !slices.Equal(args, []string{"rev-parse", "--show-toplevel"}) {
				t.Fatalf("git args = %v, want rev-parse --show-toplevel", args)
			}
			return root, nil
		}}
		var gotArgs []string
		ghRunner := gh.RunnerFunc(func(_ context.Context, args ...string) (string, error) {
			gotArgs = append([]string(nil), args...)
			return "1052", nil
		})
		var mkdirPath string
		var mkdirMode fs.FileMode
		previous := makeDirectory
		makeDirectory = func(path string, perm fs.FileMode) error {
			mkdirPath = path
			mkdirMode = perm
			return os.MkdirAll(path, perm)
		}
		t.Cleanup(func() { makeDirectory = previous })

		var stdout, stderr strings.Builder
		status := Run(context.Background(), gitRunner, ghRunner, Options{
			Type:        "added",
			Description: "Entry text.",
			Repo:        "/work/repo/sub",
		}, &stdout, &stderr)

		destination := filepath.Join(root, "changelog.d", "1053.added.md")
		if status != 0 {
			t.Fatalf("status = %d, want 0; stderr = %q", status, stderr.String())
		}
		if stdout.String() != destination+"\n" {
			t.Fatalf("stdout = %q, want %q", stdout.String(), destination+"\n")
		}
		if stderr.Len() != 0 {
			t.Fatalf("stderr = %q, want empty", stderr.String())
		}
		if content := readFile(t, destination); content != "Entry text. (#1053)\n" {
			t.Fatalf("fragment = %q, want %q", content, "Entry text. (#1053)\n")
		}
		if gotRepo != "/work/repo/sub" {
			t.Fatalf("git repo = %q, want /work/repo/sub", gotRepo)
		}
		if want := []string{
			"api",
			"repos/{owner}/{repo}/issues?state=all&sort=created&direction=desc&per_page=1",
			"--jq",
			"if length == 0 then 0 else .[0].number end",
		}; !slices.Equal(gotArgs, want) {
			t.Fatalf("gh args = %v, want %v", gotArgs, want)
		}
		if mkdirPath != filepath.Dir(destination) || mkdirMode != 0o755 {
			t.Fatalf("makeDirectory = %q, %o; want %q, 755", mkdirPath, mkdirMode, filepath.Dir(destination))
		}
		if mode := fileMode(t, destination); mode != 0o644 {
			t.Fatalf("mode = %o, want 644", mode)
		}
		assertOnlyFragment(t, filepath.Dir(destination), "1053.added.md")
	})

	t.Run("leading-zero API response is decimal", func(t *testing.T) {
		root := t.TempDir()
		result := run(t, root, "0100", Options{Type: "fixed", Description: "Fix.", Repo: root}, nil)
		destination := filepath.Join(root, "changelog.d", "101.fixed.md")
		if result.status != 0 {
			t.Fatalf("status = %d, want 0; stderr = %q", result.status, result.stderr)
		}
		if result.stdout != destination+"\n" {
			t.Fatalf("stdout = %q, want %q", result.stdout, destination+"\n")
		}
		if content := readFile(t, destination); content != "Fix. (#101)\n" {
			t.Fatalf("fragment = %q, want %q", content, "Fix. (#101)\n")
		}
	})

	t.Run("empty page yields one", func(t *testing.T) {
		root := t.TempDir()
		result := run(t, root, "0", Options{Type: "docs", Description: "First entry.", Repo: root}, nil)
		destination := filepath.Join(root, "changelog.d", "1.docs.md")
		if result.status != 0 {
			t.Fatalf("status = %d, want 0; stderr = %q", result.status, result.stderr)
		}
		if content := readFile(t, destination); content != "First entry. (#1)\n" {
			t.Fatalf("fragment = %q, want %q", content, "First entry. (#1)\n")
		}
	})
}

func TestNextNumber(t *testing.T) {
	ghRunner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
		return "41", nil
	})
	number, status, ok := nextNumber(context.Background(), ghRunner, io.Discard)
	if number != "42" || status != 0 || !ok {
		t.Fatalf("nextNumber = (%q, %d, %v), want (%q, 0, true)", number, status, ok, "42")
	}
}

func TestRunExplicitNumber(t *testing.T) {
	t.Run("explicit number skips gh", func(t *testing.T) {
		root := t.TempDir()
		result := run(t, root, "", Options{
			Type:        "fixed",
			Description: "Fix.",
			Number:      "700",
			Repo:        root,
		}, unusedGHRunner(t))
		destination := filepath.Join(root, "changelog.d", "700.fixed.md")
		if result.status != 0 {
			t.Fatalf("status = %d, want 0; stderr = %q", result.status, result.stderr)
		}
		if content := readFile(t, destination); content != "Fix. (#700)\n" {
			t.Fatalf("fragment = %q, want %q", content, "Fix. (#700)\n")
		}
	})

	t.Run("existing reference is preserved", func(t *testing.T) {
		for _, description := range []string{"Fix. (#42)", "Fix. (#1234)"} {
			t.Run(description, func(t *testing.T) {
				root := t.TempDir()
				result := run(t, root, "", Options{
					Type:        "fixed",
					Description: description,
					Number:      "700",
					Repo:        root,
				}, unusedGHRunner(t))
				if result.status != 0 {
					t.Fatalf("status = %d, want 0; stderr = %q", result.status, result.stderr)
				}
				destination := filepath.Join(root, "changelog.d", "700.fixed.md")
				if content := readFile(t, destination); content != description+"\n" {
					t.Fatalf("fragment = %q, want %q", content, description+"\n")
				}
			})
		}
	})
}

func TestRunAllTypes(t *testing.T) {
	for _, fragmentType := range []string{"added", "changed", "deprecated", "docs", "fixed"} {
		t.Run(fragmentType, func(t *testing.T) {
			root := t.TempDir()
			result := run(t, root, "", Options{
				Type:        fragmentType,
				Description: "Text.",
				Number:      "42",
				Repo:        root,
			}, unusedGHRunner(t))
			destination := filepath.Join(root, "changelog.d", "42."+fragmentType+".md")
			if result.status != 0 {
				t.Fatalf("status = %d, want 0; stderr = %q", result.status, result.stderr)
			}
			if result.stdout != destination+"\n" {
				t.Fatalf("stdout = %q, want %q", result.stdout, destination+"\n")
			}
			if content := readFile(t, destination); content != "Text. (#42)\n" {
				t.Fatalf("fragment = %q, want %q", content, "Text. (#42)\n")
			}
		})
	}
}

func TestRunInvalidInput(t *testing.T) {
	t.Run("invalid type writes usage", func(t *testing.T) {
		root := t.TempDir()
		var stdout, stderr strings.Builder
		status := Run(context.Background(), unusedGitRunner(t), unusedGHRunner(t), Options{
			Type:        "bogus",
			Description: "Text.",
			Number:      "1",
			Repo:        root,
		}, &stdout, &stderr)
		if status != 2 {
			t.Fatalf("status = %d, want 2", status)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q, want empty", stdout.String())
		}
		for _, want := range []string{"usage:", "added", "changed", "deprecated", "docs", "fixed"} {
			if !strings.Contains(stderr.String(), want) {
				t.Errorf("stderr = %q, want %q", stderr.String(), want)
			}
		}
		if _, err := os.Stat(filepath.Join(root, "changelog.d")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("changelog.d created on invalid type: %v", err)
		}
	})

	t.Run("invalid explicit number", func(t *testing.T) {
		for _, number := range []string{"0", "012", "abc", "-1", "1.5", " 1"} {
			t.Run(number, func(t *testing.T) {
				root := t.TempDir()
				var stdout, stderr strings.Builder
				status := Run(context.Background(), unusedGitRunner(t), unusedGHRunner(t), Options{
					Type:        "fixed",
					Description: "Fix.",
					Number:      number,
					Repo:        root,
				}, &stdout, &stderr)
				if status != 2 {
					t.Fatalf("status = %d, want 2", status)
				}
				want := "new-changelog-fragment: number must be a positive integer: " + number + "\n"
				if stderr.String() != want {
					t.Fatalf("stderr = %q, want %q", stderr.String(), want)
				}
				if _, err := os.Stat(filepath.Join(root, "changelog.d")); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("changelog.d created for invalid number: %v", err)
				}
			})
		}
	})

	t.Run("unusable API response", func(t *testing.T) {
		for _, response := range []string{
			"not-a-number",
			"",
			" 42",
			"+42",
			"42\n",
			"12.3",
			"9223372036854775807",
			"999999999999999999999999999999",
		} {
			t.Run(fmt.Sprintf("%q", response), func(t *testing.T) {
				root := t.TempDir()
				var stdout, stderr strings.Builder
				ghRunner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
					return response, nil
				})
				status := Run(context.Background(), unusedGitRunner(t), ghRunner, Options{
					Type:        "fixed",
					Description: "Fix.",
					Repo:        root,
				}, &stdout, &stderr)
				if status != 1 {
					t.Fatalf("status = %d, want 1", status)
				}
				want := fmt.Sprintf("new-changelog-fragment: unusable API response: %q\n", response)
				if stderr.String() != want {
					t.Fatalf("stderr = %q, want %q", stderr.String(), want)
				}
				if _, err := os.Stat(filepath.Join(root, "changelog.d")); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("changelog.d created on unusable response: %v", err)
				}
			})
		}
	})
}

func TestRunRunnerFailures(t *testing.T) {
	t.Run("gh failure propagates stderr and status", func(t *testing.T) {
		root := t.TempDir()
		var stdout, stderr strings.Builder
		ghRunner := gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			return "", &gh.CommandError{Stderr: "gh: network down\n", ExitCode: 7}
		})
		status := Run(context.Background(), unusedGitRunner(t), ghRunner, Options{
			Type:        "fixed",
			Description: "Fix.",
			Repo:        root,
		}, &stdout, &stderr)
		if status != 7 {
			t.Fatalf("status = %d, want 7", status)
		}
		if stderr.String() != "gh: network down\n" {
			t.Fatalf("stderr = %q, want forwarded gh stderr", stderr.String())
		}
		if _, err := os.Stat(filepath.Join(root, "changelog.d")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("changelog.d created on gh failure: %v", err)
		}
	})

	t.Run("git root failure propagates stderr and status", func(t *testing.T) {
		root := t.TempDir()
		var stdout, stderr strings.Builder
		gitRunner := fakeGitRunner{run: func(context.Context, string, []string) (string, error) {
			return "", &git.CommandError{Stderr: "fatal: not a git repository\n", ExitCode: 128}
		}}
		status := Run(context.Background(), gitRunner, unusedGHRunner(t), Options{
			Type:        "fixed",
			Description: "Fix.",
			Number:      "700",
			Repo:        root,
		}, &stdout, &stderr)
		if status != 128 {
			t.Fatalf("status = %d, want 128", status)
		}
		if stderr.String() != "fatal: not a git repository\n" {
			t.Fatalf("stderr = %q, want forwarded git stderr", stderr.String())
		}
		if _, err := os.Stat(filepath.Join(root, "changelog.d")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("changelog.d created on git failure: %v", err)
		}
	})
}

func TestRunExistingDestination(t *testing.T) {
	t.Run("existing destination refuses before directory creation", func(t *testing.T) {
		root := t.TempDir()
		destination := filepath.Join(root, "changelog.d", "700.fixed.md")
		if err := os.MkdirAll(filepath.Dir(destination), 0o755); err != nil {
			t.Fatalf("create changelog.d: %v", err)
		}
		if err := os.WriteFile(destination, []byte("Existing.\n"), 0o644); err != nil {
			t.Fatalf("seed fragment: %v", err)
		}
		previous := makeDirectory
		makeDirectory = func(string, fs.FileMode) error {
			t.Fatal("makeDirectory must not be called when destination exists")
			return nil
		}
		t.Cleanup(func() { makeDirectory = previous })

		result := run(t, root, "", Options{
			Type:        "fixed",
			Description: "Fix.",
			Number:      "700",
			Repo:        root,
		}, unusedGHRunner(t))
		if result.status != 1 {
			t.Fatalf("status = %d, want 1", result.status)
		}
		want := "new-changelog-fragment: already exists: " + destination + "\n"
		if result.stderr != want {
			t.Fatalf("stderr = %q, want %q", result.stderr, want)
		}
		if content := readFile(t, destination); content != "Existing.\n" {
			t.Fatalf("fragment = %q, want unchanged", content)
		}
		assertOnlyFragment(t, filepath.Dir(destination), "700.fixed.md")
	})

	t.Run("existing directory at destination refuses", func(t *testing.T) {
		root := t.TempDir()
		destination := filepath.Join(root, "changelog.d", "700.fixed.md")
		if err := os.MkdirAll(destination, 0o755); err != nil {
			t.Fatalf("create destination directory: %v", err)
		}
		result := run(t, root, "", Options{
			Type:        "fixed",
			Description: "Fix.",
			Number:      "700",
			Repo:        root,
		}, unusedGHRunner(t))
		if result.status != 1 {
			t.Fatalf("status = %d, want 1", result.status)
		}
		want := "new-changelog-fragment: already exists: " + destination + "\n"
		if result.stderr != want {
			t.Fatalf("stderr = %q, want %q", result.stderr, want)
		}
	})

	t.Run("concurrently planted destination is preserved", func(t *testing.T) {
		root := t.TempDir()
		destination := filepath.Join(root, "changelog.d", "700.fixed.md")
		previous := makeDirectory
		makeDirectory = func(path string, perm fs.FileMode) error {
			if err := os.MkdirAll(path, perm); err != nil {
				return err
			}
			return os.WriteFile(destination, []byte("raced (#700)\n"), 0o644)
		}
		t.Cleanup(func() { makeDirectory = previous })

		result := run(t, root, "", Options{
			Type:        "fixed",
			Description: "Fix.",
			Number:      "700",
			Repo:        root,
		}, unusedGHRunner(t))
		if result.status != 1 {
			t.Fatalf("status = %d, want 1", result.status)
		}
		want := "new-changelog-fragment: already exists: " + destination + "\n"
		if result.stderr != want {
			t.Fatalf("stderr = %q, want %q", result.stderr, want)
		}
		if content := readFile(t, destination); content != "raced (#700)\n" {
			t.Fatalf("fragment = %q, want concurrently created content intact", content)
		}
		assertOnlyFragment(t, filepath.Dir(destination), "700.fixed.md")
	})
}

func TestRunDirectoryCreationFailure(t *testing.T) {
	root := t.TempDir()
	previous := makeDirectory
	makeDirectory = func(string, fs.FileMode) error {
		return errors.New("permission denied")
	}
	t.Cleanup(func() { makeDirectory = previous })

	result := run(t, root, "", Options{
		Type:        "fixed",
		Description: "Fix.",
		Number:      "700",
		Repo:        root,
	}, unusedGHRunner(t))
	if result.status != 1 {
		t.Fatalf("status = %d, want 1", result.status)
	}
	if !strings.Contains(result.stderr, "permission denied") {
		t.Fatalf("stderr = %q, want error reported", result.stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "changelog.d")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("changelog.d exists despite makeDirectory failure: %v", err)
	}
}

func TestRunDestinationInspectionFailure(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "changelog.d"), []byte("not a directory\n"), 0o644); err != nil {
		t.Fatalf("write changelog.d file: %v", err)
	}
	result := run(t, root, "", Options{
		Type:        "fixed",
		Description: "Fix.",
		Number:      "700",
		Repo:        root,
	}, unusedGHRunner(t))
	if result.status != 1 {
		t.Fatalf("status = %d, want 1", result.status)
	}
	if !strings.Contains(result.stderr, "lstat") {
		t.Fatalf("stderr = %q, want lstat failure", result.stderr)
	}
}

func TestRunFilesystemFailures(t *testing.T) {
	cases := []struct {
		name string
		stub func(t *testing.T)
		want string
	}{
		{
			name: "temporary creation failure",
			stub: func(t *testing.T) {
				previous := createTemporary
				createTemporary = func(string, string) (*os.File, error) {
					return nil, errors.New("temporary creation failed")
				}
				t.Cleanup(func() { createTemporary = previous })
			},
			want: "temporary creation failed",
		},
		{
			name: "write failure",
			stub: func(t *testing.T) {
				previous := createTemporary
				createTemporary = func(directory, pattern string) (*os.File, error) {
					file, err := os.CreateTemp(directory, pattern)
					if err != nil {
						return nil, err
					}
					if err := file.Close(); err != nil {
						return nil, err
					}
					return file, nil
				}
				t.Cleanup(func() { createTemporary = previous })
			},
			want: "file already closed",
		},
		{
			name: "chmod failure",
			stub: func(t *testing.T) {
				previous := chmodFile
				chmodFile = func(string, fs.FileMode) error {
					return errors.New("chmod denied")
				}
				t.Cleanup(func() { chmodFile = previous })
			},
			want: "chmod denied",
		},
		{
			name: "link failure",
			stub: func(t *testing.T) {
				previous := linkFile
				linkFile = func(string, string) error {
					return errors.New("link denied")
				}
				t.Cleanup(func() { linkFile = previous })
			},
			want: "link denied",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.stub(t)
			root := t.TempDir()
			result := run(t, root, "", Options{
				Type:        "fixed",
				Description: "Fix.",
				Number:      "700",
				Repo:        root,
			}, unusedGHRunner(t))
			if result.status != 1 {
				t.Fatalf("status = %d, want 1; stderr = %q", result.status, result.stderr)
			}
			if !strings.Contains(result.stderr, "new-changelog-fragment: ") ||
				!strings.Contains(result.stderr, tc.want) {
				t.Fatalf("stderr = %q, want error containing %q", result.stderr, tc.want)
			}
			if result.stdout != "" {
				t.Fatalf("stdout = %q, want empty", result.stdout)
			}
			entries, err := os.ReadDir(filepath.Join(root, "changelog.d"))
			if err != nil {
				t.Fatalf("read changelog.d: %v", err)
			}
			if len(entries) != 0 {
				t.Fatalf("changelog.d entries = %v, want empty (no temporary file left)", entries)
			}
		})
	}
}

type fakeWriteCloser struct {
	writeErr error
	closeErr error
	written  strings.Builder
	closed   bool
}

func (writer *fakeWriteCloser) Write(p []byte) (int, error) {
	if writer.writeErr != nil {
		return 0, writer.writeErr
	}
	return writer.written.Write(p)
}

func (writer *fakeWriteCloser) Close() error {
	writer.closed = true
	return writer.closeErr
}

func TestWriteFragment(t *testing.T) {
	t.Run("writes text with newline and closes", func(t *testing.T) {
		file := &fakeWriteCloser{}
		if err := writeFragment(file, "Entry text."); err != nil {
			t.Fatalf("writeFragment: %v", err)
		}
		if file.written.String() != "Entry text.\n" {
			t.Fatalf("written = %q, want %q", file.written.String(), "Entry text.\n")
		}
		if !file.closed {
			t.Fatal("file was not closed")
		}
	})

	t.Run("write failure closes file and returns write error", func(t *testing.T) {
		writeErr := errors.New("write failed")
		file := &fakeWriteCloser{writeErr: writeErr}
		err := writeFragment(file, "Entry text.")
		if !errors.Is(err, writeErr) {
			t.Fatalf("err = %v, want %v", err, writeErr)
		}
		if !file.closed {
			t.Fatal("file was not closed after write failure")
		}
	})

	t.Run("close failure is returned", func(t *testing.T) {
		closeErr := errors.New("close failed")
		file := &fakeWriteCloser{closeErr: closeErr}
		err := writeFragment(file, "Entry text.")
		if !errors.Is(err, closeErr) {
			t.Fatalf("err = %v, want %v", err, closeErr)
		}
		if !file.closed {
			t.Fatal("file was not closed")
		}
	})
}

type runResult struct {
	stdout string
	stderr string
	status int
}

func run(t *testing.T, root, apiResponse string, options Options, ghRunner gh.Runner) runResult {
	t.Helper()
	if ghRunner == nil {
		ghRunner = gh.RunnerFunc(func(context.Context, ...string) (string, error) {
			return apiResponse, nil
		})
	}
	var stdout, stderr strings.Builder
	status := Run(
		context.Background(),
		rootGitRunner(root),
		ghRunner,
		options,
		&stdout,
		&stderr,
	)
	return runResult{stdout: stdout.String(), stderr: stderr.String(), status: status}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}

func fileMode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return info.Mode().Perm()
}

func assertOnlyFragment(t *testing.T, directory, fragment string) {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read %s: %v", directory, err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if !slices.Equal(names, []string{fragment}) {
		t.Fatalf("directory entries = %v, want only %s (no temporary file left)", names, fragment)
	}
}
