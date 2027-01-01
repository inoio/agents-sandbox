package coveragepatch

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/go-cmp/cmp"
)

const codecovIgnoreConfig = `
ignore:
  - "**/testmock*.go"
  - "**/termiotest/mock.go"
  - "**/msbtest/runtime/*.go"
  - "**/testutil/testgit.go"
  - "test/**"
`

func TestParseCodecovIgnoreAndMatch(t *testing.T) {
	t.Parallel()

	patterns, err := ParseCodecovIgnore([]byte(codecovIgnoreConfig))
	if err != nil {
		t.Fatalf("ParseCodecovIgnore: %v", err)
	}
	wantPatterns := []string{
		"**/testmock*.go",
		"**/termiotest/mock.go",
		"**/msbtest/runtime/*.go",
		"**/testutil/testgit.go",
		"test/**",
	}
	if diff := cmp.Diff(wantPatterns, patterns); diff != "" {
		t.Fatalf("patterns = %q, want %q (-want +got):\n%s", patterns, wantPatterns, diff)
	}

	ignored := newIgnorer(patterns)
	cases := []struct {
		path string
		want bool
	}{
		{"internal/foo/testmock.go", true},
		{"testmock.go", true},
		{"internal/foo/testmock_roles.go", true},
		{"internal/termio/termiotest/mock.go", true},
		{"termiotest/mock.go", true},
		{"internal/sandbox/msb/msbtest/runtime/probe.go", true},
		{"msbtest/runtime/probe.go", true},
		{"internal/testutil/testgit.go", true},
		{"testutil/testgit.go", true},
		{"test/scripts/foo.go", true},
		{"test/msb/driver/foo.go", true},
		{"internal/foo/mock.go", false},
		{"internal/foo/mytestmock.go", false},
		{"internal/termio/mock.go", false},
		{"internal/foo/msbtest/runtime/sub/probe.go", false},
		{"internal/testutil/testgit_test.go", false},
		{"testing/foo.go", false},
	}
	for _, c := range cases {
		if got := ignored.Matches(c.path); got != c.want {
			t.Errorf("Matches(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestParseCheckedInCodecovIgnore(t *testing.T) {
	t.Parallel()

	config, err := os.ReadFile(filepath.Join("..", "..", "..", ".codecov.yml"))
	if err != nil {
		t.Fatalf("read checked-in .codecov.yml: %v", err)
	}
	patterns, err := ParseCodecovIgnore(config)
	if err != nil {
		t.Fatalf("ParseCodecovIgnore: %v", err)
	}
	if len(patterns) == 0 {
		t.Fatal("ParseCodecovIgnore returned no patterns for checked-in .codecov.yml")
	}

	ignored := newIgnorer(patterns)
	cases := []struct {
		path string
		want bool
	}{
		{"internal/sandbox/testmock.go", true},
		{"internal/termio/termiotest/mock.go", true},
		{"internal/sandbox/msb/msbtest/runtime/probe.go", true},
		{"internal/testutil/testgit.go", true},
		{"test/scripts/foo.go", true},
		{"internal/devtool/coveragepatch/ignore.go", false},
	}
	for _, c := range cases {
		if got := ignored.Matches(c.path); got != c.want {
			t.Errorf("checked-in .codecov.yml Matches(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestIgnoreGlobQuestionAndDoubleStarWithoutSlash(t *testing.T) {
	t.Parallel()

	ignored := newIgnorer([]string{"internal/a?c.go", "internal/foo**bar.go"})
	if !ignored.Matches("internal/abc.go") {
		t.Error("? did not match one character")
	}
	if ignored.Matches("internal/ac.go") {
		t.Error("? matched zero characters")
	}
	if !ignored.Matches("internal/foo/x/bar.go") {
		t.Error("** without a trailing slash did not cross directories")
	}
}

func TestParseCodecovIgnoreRejectsMalformedConfig(t *testing.T) {
	t.Parallel()

	if _, err := ParseCodecovIgnore([]byte("coverage: [\n")); err == nil {
		t.Error("ParseCodecovIgnore accepted malformed YAML")
	} else if errors.Unwrap(err) == nil {
		t.Errorf("ParseCodecovIgnore error %v does not wrap the YAML error", err)
	}
}

func TestIgnoreGlobUnicodePattern(t *testing.T) {
	t.Parallel()

	ignored := newIgnorer([]string{"internal/ä/*.go", "internal/?.go"})
	cases := []struct {
		path string
		want bool
	}{
		{"internal/ä/foo.go", true},
		{"internal/Ã¤/foo.go", false},
		{"internal/ö.go", true},
		{"internal/oo.go", false},
	}
	for _, c := range cases {
		if got := ignored.Matches(c.path); got != c.want {
			t.Errorf("Matches(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func TestIgnoreGlobAnchoredAndSingleStarSegment(t *testing.T) {
	t.Parallel()

	ignored := newIgnorer([]string{"a/*/b.go", "internal/foo.go"})
	cases := []struct {
		path string
		want bool
	}{
		{"a/x/b.go", true},
		{"a/b.go", false},
		{"a/x/y/b.go", false},
		{"internal/foo.go", true},
		{"internal/foo.go.orig", false},
		{"prefix/internal/foo.go", false},
	}
	for _, c := range cases {
		if got := ignored.Matches(c.path); got != c.want {
			t.Errorf("Matches(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}
