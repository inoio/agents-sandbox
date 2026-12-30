package braincheck

import "testing"

func TestCatalogEntryFieldUnmatched(t *testing.T) {
	t.Parallel()
	key, maximum, indent, value := catalogEntryField("plain line")
	if key != "" || maximum != 0 || indent != "" || value != "" {
		t.Fatalf("catalogEntryField() = (%q, %d, %q, %q), want zero values", key, maximum, indent, value)
	}
}

func TestContinuesIndented(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		line   string
		indent string
		want   bool
	}{
		{name: "same indent", line: "  - Description", indent: "  ", want: false},
		{name: "empty rest", line: "  ", indent: "  ", want: false},
		{name: "deeper indent", line: "    text", indent: "  ", want: true},
		{name: "blank deeper line", line: "    ", indent: "  ", want: false},
		{name: "less indent", line: " text", indent: "  ", want: false},
		{name: "different indent", line: "\ttext", indent: "  ", want: false},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := continuesIndented(testCase.line, testCase.indent); got != testCase.want {
				t.Fatalf("continuesIndented(%q, %q) = %v, want %v",
					testCase.line, testCase.indent, got, testCase.want)
			}
		})
	}
}
