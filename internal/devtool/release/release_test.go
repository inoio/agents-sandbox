package release

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	devtoolgit "github.com/inoio/agents-sandbox/internal/devtool/git"
)

type fakeGitRunner struct {
	run func(repo string, args []string) (string, error)
}

func (runner fakeGitRunner) Run(_ context.Context, repo string, args ...string) (string, error) {
	return runner.run(repo, args)
}

func (fakeGitRunner) RunInput(context.Context, string, string, ...string) (string, error) {
	panic("unexpected RunInput call")
}

func stubGit(t *testing.T, handler func(repo string, args ...string) (string, error)) devtoolgit.Runner {
	t.Helper()
	return fakeGitRunner{run: func(repo string, args []string) (string, error) {
		return handler(repo, args...)
	}}
}

func stubReleaseRefs(t *testing.T, output string, err error) devtoolgit.Runner {
	t.Helper()
	return stubGit(t, func(repo string, args ...string) (string, error) {
		want := []string{
			"for-each-ref",
			"--format=%(refname)",
			"refs/heads/release/*",
			"refs/remotes/origin/release/*",
		}
		if repo != "repo" || cmp.Diff(want, args) != "" {
			t.Fatalf("unexpected git command: repo=%q args=%v", repo, args)
		}
		return output, err
	})
}

func TestBranchLine(t *testing.T) {
	branch := Branch{
		Major: "1",
		Minor: "4",
		Ref:   "refs/remotes/origin/release/1.4",
		Name:  "release/1.4",
	}
	want := "1 4 refs/remotes/origin/release/1.4 release/1.4"
	if got := branch.Line(); got != want {
		t.Fatalf("Line() = %q, want %q", got, want)
	}
}

func TestLatestBranch(t *testing.T) {
	t.Run("no release branch", func(t *testing.T) {
		runner := stubReleaseRefs(t, "", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if ok || branch != (Branch{}) {
			t.Fatalf("got %+v, %v; want none", branch, ok)
		}
	})

	t.Run("git failure is reported", func(t *testing.T) {
		gitErr := errors.New("git failed")
		runner := stubReleaseRefs(t, "ignored", gitErr)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if !errors.Is(err, gitErr) {
			t.Fatalf("err = %v, want git failure", err)
		}
		if ok || branch != (Branch{}) {
			t.Fatalf("got %+v, %v; want none", branch, ok)
		}
	})

	t.Run("highest numeric version ignores malformed branches", func(t *testing.T) {
		runner := stubReleaseRefs(t, strings.Join([]string{
			"refs/heads/release/9unversioned",
			"refs/heads/release/0.2",
			"refs/heads/release/0.10",
			"refs/remotes/origin/release/0.9",
			"refs/heads/release/unversioned",
		}, "\n")+"\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		want := Branch{Major: "0", Minor: "10", Ref: "refs/heads/release/0.10", Name: "release/0.10"}
		if branch != want {
			t.Fatalf("got %+v, want %+v", branch, want)
		}
	})

	t.Run("remote ref wins a version tie", func(t *testing.T) {
		runner := stubReleaseRefs(t,
			"refs/heads/release/0.1\nrefs/remotes/origin/release/0.1\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		want := Branch{
			Major: "0",
			Minor: "1",
			Ref:   "refs/remotes/origin/release/0.1",
			Name:  "release/0.1",
		}
		if branch != want {
			t.Fatalf("got %+v, want %+v", branch, want)
		}
	})

	t.Run("remote-only branch is returned with its branch name", func(t *testing.T) {
		runner := stubReleaseRefs(t, "refs/remotes/origin/release/1.4\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		want := Branch{
			Major: "1",
			Minor: "4",
			Ref:   "refs/remotes/origin/release/1.4",
			Name:  "release/1.4",
		}
		if branch != want {
			t.Fatalf("got %+v, want %+v", branch, want)
		}
	})

	t.Run("major versions sort numerically", func(t *testing.T) {
		runner := stubReleaseRefs(t,
			"refs/heads/release/0.9\nrefs/heads/release/1.0\nrefs/heads/release/0.10\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/1.0" {
			t.Fatalf("got %+v, want release/1.0", branch)
		}
	})

	t.Run("numeric tie uses full line lexical order", func(t *testing.T) {
		runner := stubReleaseRefs(t,
			"refs/heads/release/1.01\nrefs/heads/release/1.1\nrefs/heads/release/1.001\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/1.1" {
			t.Fatalf("got %+v, want release/1.1", branch)
		}
	})

	t.Run("overflow-sized numeric refs sort by magnitude", func(t *testing.T) {
		hugeMinor := strings.Repeat("9", 400)
		runner := stubReleaseRefs(t, strings.Join([]string{
			"refs/heads/release/1.2",
			"refs/heads/release/1." + strings.Repeat("8", 200),
			"refs/heads/release/2.0",
			"refs/heads/release/2." + hugeMinor,
		}, "\n")+"\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/2."+hugeMinor {
			t.Fatalf("got %+v, want the overflow-sized minor branch", branch)
		}
	})

	t.Run("leading zeros compare numerically", func(t *testing.T) {
		runner := stubReleaseRefs(t,
			"refs/heads/release/0.010\nrefs/heads/release/0.2\n", nil)
		branch, ok, err := LatestBranch(context.Background(), runner, "repo")
		if err != nil {
			t.Fatalf("LatestBranch: %v", err)
		}
		if !ok {
			t.Fatal("LatestBranch returned no branch")
		}
		if branch.Name != "release/0.010" {
			t.Fatalf("got %+v, want release/0.010", branch)
		}
	})
}

func TestLatestBranchSortNParity(t *testing.T) {
	cases := []struct {
		name string
		refs []string
		want string
	}{
		{
			name: "signed minors select the larger negative",
			refs: []string{"refs/heads/release/1.-1", "refs/heads/release/1.-2"},
			want: "release/1.-1",
		},
		{
			name: "fractional minor beats trailing text",
			refs: []string{"refs/heads/release/1.2rc", "refs/heads/release/1.2.1"},
			want: "release/1.2.1",
		},
		{
			name: "leading decimal point beats smaller fraction",
			refs: []string{"refs/heads/release/1.0.4", "refs/heads/release/1..5"},
			want: "release/1..5",
		},
		{
			name: "numeric equality uses lexical tie-break",
			refs: []string{"refs/heads/release/1.-0", "refs/heads/release/1.0"},
			want: "release/1.0",
		},
		{
			name: "nonnumeric prefix compares as zero",
			refs: []string{"refs/heads/release/1.text", "refs/heads/release/1.0"},
			want: "release/1.text",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			runner := stubReleaseRefs(t, strings.Join(tt.refs, "\n")+"\n", nil)
			branch, ok, err := LatestBranch(context.Background(), runner, "repo")
			if err != nil {
				t.Fatalf("LatestBranch: %v", err)
			}
			if !ok {
				t.Fatal("LatestBranch returned no branch")
			}
			if branch.Name != tt.want {
				t.Fatalf("got %q, want %q", branch.Name, tt.want)
			}
		})
	}
}

func TestCompareNumericPrefix(t *testing.T) {
	cases := []struct {
		a    string
		b    string
		want int
	}{
		{a: "12", b: "9", want: 1},
		{a: "9", b: "12", want: -1},
		{a: "12", b: "11", want: 1},
		{a: "11", b: "12", want: -1},
		{a: "010", b: "10", want: 0},
		{a: "x", b: "0", want: 0},
		{a: "", b: "0", want: 0},
		{a: "", b: "5", want: -1},
		{a: "5", b: "", want: 1},
		{a: "1.2", b: "2.0", want: -1},
		{a: "2.0", b: "1.2", want: 1},
		{a: "12abc", b: "12xyz", want: 0},
		{a: strings.Repeat("9", 400), b: strings.Repeat("1", 400), want: 1},
		{a: strings.Repeat("1", 400), b: strings.Repeat("9", 400), want: -1},
		{a: strings.Repeat("9", 400), b: "12", want: 1},
		{a: "-1", b: "-2", want: 1},
		{a: "-2", b: "-1", want: -1},
		{a: "-1", b: "0", want: -1},
		{a: "0", b: "-1", want: 1},
		{a: "-0", b: "0", want: 0},
		{a: "-", b: "0", want: 0},
		{a: "-.5", b: "0", want: -1},
		{a: "0", b: "-.5", want: 1},
		{a: "-.5", b: "-.4", want: -1},
		{a: "-.4", b: "-.5", want: 1},
		{a: "-.5", b: "-.5", want: 0},
		{a: "2.1", b: "2rc", want: 1},
		{a: "2rc", b: "2.1", want: -1},
		{a: "2rc", b: "2", want: 0},
		{a: "2.10", b: "2.1", want: 0},
		{a: "2.01", b: "2.1", want: -1},
		{a: "2.1", b: "2.01", want: 1},
		{a: ".5", b: "0.4", want: 1},
		{a: "0.4", b: ".5", want: -1},
		{a: "1.", b: "1", want: 0},
		{a: "1", b: "1.", want: 0},
		{a: "+2", b: "1", want: -1},
		{a: "1", b: "+2", want: 1},
		{a: "1.2.3", b: "1.2", want: 0},
		{a: "1x2", b: "1.2", want: -1},
		{a: "1.101", b: "1.10", want: 1},
		{a: "2.1rc", b: "2.10", want: 0},
		{a: "1.9", b: "1.8", want: 1},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprintf("%q_vs_%q", tc.a, tc.b), func(t *testing.T) {
			if got := compareNumericPrefix(tc.a, tc.b); got != tc.want {
				t.Errorf("compareNumericPrefix(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestSplitLines(t *testing.T) {
	cases := []struct {
		name   string
		output string
		want   []string
	}{
		{name: "empty", output: "", want: nil},
		{name: "newline only", output: "\n\n", want: nil},
		{name: "single line", output: "a", want: []string{"a"}},
		{name: "trailing newline trimmed", output: "a\n", want: []string{"a"}},
		{name: "multiple lines", output: "a\nb\n", want: []string{"a", "b"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := splitLines(tt.output)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Fatalf("splitLines(%q) (-want +got):\n%s", tt.output, diff)
			}
		})
	}
}
