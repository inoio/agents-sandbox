package classify

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestLines(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content string
		want    []string
	}{
		{name: "empty", content: "", want: nil},
		{name: "single line no newline", content: "a.go", want: []string{"a.go"}},
		{name: "single trailing newline", content: "a.go\n", want: []string{"a.go"}},
		{name: "two lines trailing newline", content: "a.go\nb.go\n", want: []string{"a.go", "b.go"}},
		{name: "interior blank line", content: "a.go\n\nb.go\n", want: []string{"a.go", "", "b.go"}},
		{name: "two trailing newlines", content: "a.go\n\n", want: []string{"a.go", ""}},
		{name: "blank line only", content: "\n", want: []string{""}},
		{name: "multiple trailing blank interior", content: "\n\na.go", want: []string{"", "", "a.go"}},
		{name: "carriage return kept", content: "a.go\r\nb.go\r\n", want: []string{"a.go\r", "b.go\r"}},
		{name: "folded line", content: "a.go\n  b.go\n", want: []string{"a.go", "  b.go"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Lines(tc.content)
			if (got == nil) != (tc.want == nil) || !slices.Equal(got, tc.want) {
				t.Fatalf("Lines(%q) = %#v, want %#v", tc.content, got, tc.want)
			}
		})
	}
}

func TestLinesLargeList(t *testing.T) {
	t.Parallel()
	var builder strings.Builder
	for i := range 4000 {
		fmt.Fprintf(&builder, "internal/sandbox/pkg/file_%d.go\n", i)
	}
	lines := Lines(builder.String())
	if len(lines) != 4000 {
		t.Fatalf("len(Lines) = %d, want 4000", len(lines))
	}
	if lines[0] != "internal/sandbox/pkg/file_0.go" || lines[3999] != "internal/sandbox/pkg/file_3999.go" {
		t.Fatalf("first/last = %q/%q", lines[0], lines[3999])
	}
}

func TestPatternsCompileAndMatchEdges(t *testing.T) {
	t.Parallel()
	for name, pattern := range map[string]string{
		"InertPattern":   InertPattern,
		"DocsPattern":    DocsPattern,
		"HarnessPattern": HarnessPattern,
		"ImagePattern":   ImagePattern,
	} {
		if _, err := regexp.Compile(pattern); err != nil {
			t.Errorf("%s does not compile: %v", name, err)
		}
	}
	if !regexp.MustCompile(InertPattern).MatchString("docs/guide.md") {
		t.Error("InertPattern should match docs/guide.md")
	}
	if regexp.MustCompile(InertPattern).MatchString("docsx/file") {
		t.Error("InertPattern should be anchored at docs/")
	}
	if !regexp.MustCompile(HarnessPattern).MatchString("internal/sandbox/image/data/setup.sh") {
		t.Error("HarnessPattern should cover image/data scripts")
	}
	if regexp.MustCompile(HarnessPattern).MatchString("internal/sandbox/state/state.go") {
		t.Error("HarnessPattern should exclude sandbox state")
	}
	if !regexp.MustCompile(ImagePattern).MatchString("internal/sandbox/image/data/Dockerfile") {
		t.Error("ImagePattern should match image build inputs")
	}
	if regexp.MustCompile(ImagePattern).MatchString("internal/sandbox/state/state.go") {
		t.Error("ImagePattern should exclude non-rendering sandbox state")
	}
}

func TestPathsImagePositives(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"internal/sandbox/image/data/Dockerfile",
		"internal/sandbox/image/guestcmd/main.go",
		"internal/agent/opencode2.go",
		"internal/sandbox/guest/helper.go",
		"internal/sandbox/mounts/mounts.go",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			got := Paths([]string{path})
			if !got.Image || !got.Code || !got.Exec {
				t.Fatalf("Paths(%q) = %+v, want Image/Code/Exec true", path, got)
			}
		})
	}
}

func TestPathsImageExclusions(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"go.mod",
		"go.sum",
		"Makefile",
		"internal/notify/assets/icon.png",
		"internal/sandbox/docker/client.go",
		"internal/sandbox/state/state.go",
		"docs/guide.md",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			got := Paths([]string{path})
			if got.Image {
				t.Fatalf("Paths(%q) = %+v, want Image false", path, got)
			}
		})
	}
}

func TestPathsInertAlternatives(t *testing.T) {
	t.Parallel()
	inertPaths := []string{
		"docs/guide.md",
		"docs/configuration/networking.md",
		".operator-shared/specs/ci/ci-pipeline.md",
		"Formula/agents-sandbox.rb",
		".github/ISSUE_TEMPLATE/bug.md",
		".agents-sandbox/Dockerfile",
		".agents/skills/maintain/agents/openai.yaml",
		".idea/workspace.xml",
		"README.md",
		"internal/thing.md",
		".gitignore",
		"opencode.jsonc",
		".coderabbit.yaml",
	}
	for _, path := range inertPaths {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			got := Paths([]string{path})
			want := Result{
				Code:    false,
				Exec:    path == "docs/guide.md" || path == "docs/configuration/networking.md",
				Harness: false,
			}
			if got != want {
				t.Fatalf("Paths(%q) = %+v, want %+v", path, got, want)
			}
		})
	}
}

func TestPathsCodeAndDocs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		paths []string
		want  Result
	}{
		{name: "empty", paths: nil, want: Result{}},
		{name: "docs only", paths: []string{"docs/guide.md"}, want: Result{Exec: true}},
		{name: "all inert", paths: []string{"README.md", ".operator-shared/note.md"}, want: Result{}},
		{name: "code only", paths: []string{"internal/thing.go"}, want: Result{Code: true, Exec: true}},
		{
			name:  "mixed code and docs",
			paths: []string{"docs/guide.md", "internal/thing.go"},
			want:  Result{Code: true, Exec: true},
		},
		{
			name:  "interior blank line is code",
			paths: []string{"README.md", "", "README.md"},
			want:  Result{Code: true, Exec: true},
		},
		{
			name:  "testutil is code",
			paths: []string{"internal/testutil/testgit.go"},
			want:  Result{Code: true, Exec: true},
		},
		{
			name:  "non-harness code",
			paths: []string{"internal/devtool/classify/classify.go"},
			want:  Result{Code: true, Exec: true},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Paths(tc.paths); got != tc.want {
				t.Fatalf("Paths(%v) = %+v, want %+v", tc.paths, got, tc.want)
			}
		})
	}
}

func TestPathsHarnessPositives(t *testing.T) {
	t.Parallel()
	positive := []string{
		"cmd/agents-sandbox/main.go",
		"internal/agent/opencode2.go",
		"internal/runoptions/options.go",
		"internal/termio/ui.go",
		"internal/configpaths/paths.go",
		"internal/git/git.go",
		"internal/hostlock/lock.go",
		"internal/sysinfo/memory.go",
		"internal/sandbox/analyser/observation.go",
		"internal/sandbox/channel/channel.go",
		"internal/sandbox/detached/job.go",
		"internal/sandbox/docker/client.go",
		"internal/sandbox/image/data/shim.sh",
		"internal/sandbox/learn/learn.go",
		"internal/sandbox/learnapply/apply.go",
		"internal/sandbox/msb/msb.go",
		"internal/sandbox/naming/naming.go",
		"internal/sandbox/options/options.go",
		"internal/sandbox/prepare/prepare.go",
		"internal/sandbox/pressure/pressure.go",
		"internal/sandbox/readback/readback.go",
		"internal/sandbox/reprovision/config_files.go",
		"internal/sandbox/runtime/runtime.go",
		"internal/sandbox/session/session.go",
		"internal/sandbox/transfer/transfer.go",
		"internal/sandbox/vm/vm_lifecycle.go",
		"test/msb/driver/root.go",
		"scripts/with-run-lock.sh",
		"Makefile",
		".github/workflows/msb-suite.yml",
		".github/workflows/msb-pr.yml",
		"go.mod",
		"go.sum",
	}
	for _, path := range positive {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			if got := Paths([]string{path}); !got.Harness || !got.Code || !got.Exec {
				t.Fatalf("Paths(%q) = %+v, want Code/Exec/Harness true", path, got)
			}
		})
	}
}

func TestPathsHarnessExclusions(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"internal/sandbox/state/state.go",
		"internal/sandbox/volume/commit.go",
		"internal/sandbox/volume/prune.go",
		"internal/devtool/classify/classify.go",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			got := Paths([]string{path})
			if !got.Code || !got.Exec || got.Harness {
				t.Fatalf("Paths(%q) = %+v, want Code/Exec true and Harness false", path, got)
			}
		})
	}
	for _, path := range []string{"docs/guide.md", "README.md", ".operator-shared/note.md"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			got := Paths([]string{path})
			if got.Code || got.Harness {
				t.Fatalf("Paths(%q) = %+v, want inert for code and harness", path, got)
			}
		})
	}
}

func TestIsInert(t *testing.T) {
	t.Parallel()
	inert := []string{
		"docs/guide.md",
		"docs/configuration/networking.md",
		".operator-shared/specs/ci/ci-pipeline.md",
		"Formula/agents-sandbox.rb",
		".github/ISSUE_TEMPLATE/bug.md",
		".agents-sandbox/Dockerfile",
		".agents/skills/maintain/agents/openai.yaml",
		".idea/workspace.xml",
		"README.md",
		"internal/thing.md",
		".gitignore",
		"opencode.jsonc",
		".coderabbit.yaml",
	}
	for _, path := range inert {
		if !IsInert(path) {
			t.Errorf("IsInert(%q) = false, want true", path)
		}
	}
	nonInert := []string{
		"internal/thing.go",
		"internal/thing_test.go",
		"docsx/guide.txt",
		".gitignorex",
		"Makefile",
		"",
	}
	for _, path := range nonInert {
		if IsInert(path) {
			t.Errorf("IsInert(%q) = true, want false", path)
		}
	}
}
