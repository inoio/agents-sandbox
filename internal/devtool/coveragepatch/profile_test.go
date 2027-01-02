package coveragepatch

import (
	"errors"
	"strings"
	"testing"
)

func TestParseProfileParsesBlocksAndSkipsBlankLines(t *testing.T) {
	t.Parallel()

	data := "mode: set\n\nexample.com/fixture/a.go:2.3,4.5 6 7\n"
	blocks, err := ParseProfile([]byte(data), "example.com/fixture")
	if err != nil {
		t.Fatalf("ParseProfile: %v", err)
	}
	got := blocks["a.go"]
	want := block{startLine: 2, startCol: 3, endLine: 4, endCol: 5, statements: 6, count: 7}
	if len(got) != 1 || got[0] != want {
		t.Errorf("blocks for a.go = %+v, want [%+v]", got, want)
	}
}

func TestParseProfileErrors(t *testing.T) {
	t.Parallel()

	for _, profile := range []string{
		"example.com/fixture/a.go:1.1,1.3 1 1\n",
		"mode: \n",
		"mode:   \n",
	} {
		if _, err := ParseProfile([]byte(profile), "example.com/fixture"); err == nil {
			t.Errorf("ParseProfile accepted missing or empty mode in %q", profile)
		}
	}

	_, err := ParseProfile([]byte("mode: set\nbad line\n"), "example.com/fixture")
	if err == nil {
		t.Fatal("ParseProfile accepted malformed block")
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Errorf("error = %q, want line 2", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("ParseProfile error %v does not wrap parseProfileLine error", err)
	}

	_, err = parseProfileLine(
		"example.com/fixture/a.go:1.1,1.3 999999999999999999999999999999 1",
		"example.com/fixture",
	)
	if err == nil {
		t.Fatal("parseProfileLine accepted invalid number")
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("parseProfileLine error %v does not wrap strconv error", err)
	}
}

func TestNormalizeProfilePath(t *testing.T) {
	t.Parallel()

	cases := []struct {
		path       string
		modulePath string
		want       string
	}{
		{"example.com/fixture/internal/a.go", "example.com/fixture", "internal/a.go"},
		{"internal/a.go", "", "internal/a.go"},
		{"/abs/a.go", "", "/abs/a.go"},
		{"other.example/b.go", "example.com/fixture", "other.example/b.go"},
	}
	for _, c := range cases {
		if got := normalizeProfilePath(c.path, c.modulePath); got != c.want {
			t.Errorf("normalizeProfilePath(%q, %q) = %q, want %q", c.path, c.modulePath, got, c.want)
		}
	}
}
