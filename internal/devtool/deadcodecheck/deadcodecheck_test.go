package deadcodecheck

import (
	"strconv"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

const sampleReport = `[
  {"Name":"image","Path":"github.com/inoio/agents-sandbox/internal/sandbox/image",
   "Funcs":[{"Name":"WithMockAgentVersion","Position":{"File":"internal/sandbox/image/fetch.go","Line":26,"Col":6},"Generated":false,"Marker":false}]}
]`

func TestParseReport(t *testing.T) {
	got, err := ParseReport([]byte(sampleReport))
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	want := []Finding{{
		Package:  "github.com/inoio/agents-sandbox/internal/sandbox/image",
		Function: "WithMockAgentVersion",
		File:     "internal/sandbox/image/fetch.go",
		Line:     26,
		Column:   6,
	}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ParseReport = %#v; want %#v (-want +got):\n%s", got, want, diff)
	}
}

func TestParseReportOrdersFindings(t *testing.T) {
	data := []byte(`[
	  {"Name":"z","Path":"example.com/z","Funcs":[
	    {"Name":"Later","Position":{"File":"z.go","Line":5,"Col":1}},
	    {"Name":"Earlier","Position":{"File":"a.go","Line":9,"Col":1}}]},
	  {"Name":"a","Path":"example.com/a","Funcs":[
	    {"Name":"Deeper","Position":{"File":"a.go","Line":40,"Col":1}}]}]`)

	got, err := ParseReport(data)
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	var order []string
	for _, f := range got {
		order = append(order, f.File+":"+strconv.Itoa(f.Line)+":"+f.Function)
	}
	want := []string{"a.go:9:Earlier", "a.go:40:Deeper", "z.go:5:Later"}
	if diff := cmp.Diff(want, order); diff != "" {
		t.Errorf("ParseReport order = %v; want %v (-want +got):\n%s", order, want, diff)
	}
}

func TestParseReportAcceptsEmptyFuncList(t *testing.T) {
	got, err := ParseReport([]byte(`[{"Name":"p","Path":"example.com/p","Funcs":[]}]`))
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("ParseReport = %#v; want no findings", got)
	}
}

func TestParseReportRejectsFailedAnalysis(t *testing.T) {
	cases := map[string]string{
		"empty body":                     "",
		"json null":                      "null",
		"object instead of array":        "{}",
		"package without a Path":         `[{"Name":"p","Funcs":[]}]`,
		"package without a Funcs key":    `[{"Name":"p","Path":"example.com/p"}]`,
		"finding without a Position":     `[{"Name":"p","Path":"example.com/p","Funcs":[{"Name":"Dead"}]}]`,
		"finding with an empty Position": `[{"Name":"p","Path":"example.com/p","Funcs":[{"Name":"Dead","Position":{}}]}]`,
		"truncated array":                `[{"Name":"p","Path":"example.com/p","Funcs":[{"Name":"Dead","Position":{"File":"a.go"}}]`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ParseReport([]byte(data))
			if err == nil {
				t.Errorf("ParseReport(%q) = %#v, nil; want an error", data, got)
			}
			if got != nil {
				t.Errorf("ParseReport(%q) returned %#v alongside an error; want nil", data, got)
			}
		})
	}
}

func TestScanMarkers(t *testing.T) {
	cases := []struct {
		name string
		src  string
		want []Marker
	}{
		{
			name: "on the package doc comment",
			src: `//deadcode:ignore reason="test support"
package main

func live() {}
`,
			want: []Marker{{File: "a.go", Line: 1, Reason: "test support", Scope: ScopeFile}},
		},
		{
			name: "on a function's doc comment",
			src: `package main

//deadcode:ignore reason="test seam"
func dead() {}
`,
			want: []Marker{{File: "a.go", Line: 3, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 4}},
		},
		{
			name: "trailing a one-line function",
			src: `package main

func dead() {} //deadcode:ignore reason="test seam"
`,
			want: []Marker{{File: "a.go", Line: 3, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 3}},
		},
		{
			name: "inside a multi-line doc block",
			src: `package main

// dead is a helper.
//
//deadcode:ignore reason="test seam"
func dead() {
}
`,
			want: []Marker{{File: "a.go", Line: 5, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 6}},
		},
		{
			name: "trailing a multi-line body",
			src: `package main

func dead() {
	_ = 1
} //deadcode:ignore reason="test seam"
`,
			want: []Marker{{File: "a.go", Line: 5, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 3}},
		},
		{
			name: "several markers in source order",
			src: `package main

//deadcode:ignore reason="first"
func a() {}

func b() {} //deadcode:ignore reason="second"
`,
			want: []Marker{
				{File: "a.go", Line: 3, Reason: "first", Scope: ScopeDeclaration, SiteLine: 4},
				{File: "a.go", Line: 6, Reason: "second", Scope: ScopeDeclaration, SiteLine: 6},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ScanMarkers("a.go", []byte(tc.src))
			if err != nil {
				t.Fatalf("ScanMarkers: %v", err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("ScanMarkers = %#v; want %#v (-want +got):\n%s", got, tc.want, diff)
			}
		})
	}
}

func TestScanMarkersRejectsUnusable(t *testing.T) {
	cases := map[string]string{
		"bare directive": `package main

//deadcode:ignore
func dead() {}
`,
		"empty reason": `package main

//deadcode:ignore reason=""
func dead() {}
`,
		"reason followed by prose": `package main

//deadcode:ignore reason="x" because the linter is wrong
func dead() {}
`,
		"above a type": `package main

//deadcode:ignore reason="x"
type T struct{}
`,
		"above a variable": `package main

//deadcode:ignore reason="x"
var v = 1
`,
		"separated from its function by a blank line": `package main

//deadcode:ignore reason="x"

func dead() {}
`,
		"two markers on one declaration": `package main

//deadcode:ignore reason="a"
//deadcode:ignore reason="b"
func dead() {}
`,
		"a doc and a trailing marker on one declaration": `package main

//deadcode:ignore reason="a"
func dead() {} //deadcode:ignore reason="b"
`,
		"unparsable source": `package main

func (
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := ScanMarkers("a.go", []byte(src))
			if err == nil {
				t.Errorf("ScanMarkers = %#v, nil; want an error", got)
			}
			if got != nil {
				t.Errorf("ScanMarkers returned %#v alongside an error; want nil", got)
			}
		})
	}
}

func TestScanMarkersInTestFileIsNotSpecial(t *testing.T) {
	src := `package main

//deadcode:ignore reason="test seam"
func dead() {}
`
	got, err := ScanMarkers("a_test.go", []byte(src))
	if err != nil {
		t.Fatalf("ScanMarkers: %v", err)
	}
	if len(got) != 1 || got[0].File != "a_test.go" {
		t.Errorf("ScanMarkers = %#v; want one marker recorded against a_test.go", got)
	}
}

func TestCheck(t *testing.T) {
	dead := Finding{File: "a.go", Line: 10, Function: "Dead", Column: 6, Source: "default"}
	covering := Marker{File: "a.go", Line: 9, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 10}
	elsewhere := Marker{File: "a.go", Line: 11, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 12}
	fileWide := Marker{File: "a.go", Line: 1, Reason: "test support", Scope: ScopeFile}

	cases := []struct {
		name         string
		markers      []Marker
		wantUnmarked int
		wantStale    int
	}{
		{name: "no marker", wantUnmarked: 1},
		{name: "declaration marker covering the finding", markers: []Marker{covering}},
		{name: "file marker covering the finding", markers: []Marker{fileWide}},
		{
			name:         "declaration marker covering something else",
			markers:      []Marker{elsewhere},
			wantUnmarked: 1,
			wantStale:    1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Check([]Finding{dead}, tc.markers, true)
			if len(got.Unmarked) != tc.wantUnmarked {
				t.Errorf("Unmarked = %#v; want %d entries", got.Unmarked, tc.wantUnmarked)
			}
			if len(got.Stale) != tc.wantStale {
				t.Errorf("Stale = %#v; want %d entries", got.Stale, tc.wantStale)
			}
			if want := tc.wantUnmarked == 0 && tc.wantStale == 0; got.Empty() != want {
				t.Errorf("Empty() = %v; want %v", got.Empty(), want)
			}
		})
	}
}

func TestCheckMergesSourcesAcrossConfigurations(t *testing.T) {
	first := Finding{File: "a.go", Line: 10, Function: "Dead", Source: "integration"}
	second := Finding{File: "a.go", Line: 10, Function: "Dead", Source: "default"}

	got := Check([]Finding{first, second}, nil, true)
	if len(got.Unmarked) != 1 {
		t.Fatalf("Unmarked = %#v; want one merged entry", got.Unmarked)
	}
	if want := "default,integration"; got.Unmarked[0].Source != want {
		t.Errorf("Source = %q; want %q", got.Unmarked[0].Source, want)
	}
}

func TestCheckScopedSkipsStale(t *testing.T) {
	dead := Finding{File: "a.go", Line: 10, Function: "Dead"}
	covering := Marker{File: "a.go", Line: 9, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 10}
	stale := Marker{File: "b.go", Line: 2, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 3}

	scoped := Check([]Finding{dead}, []Marker{covering, stale}, false)
	if len(scoped.Stale) != 0 || !scoped.Empty() {
		t.Errorf("Check(checkStale=false) = %#v; want a clean diagnosis", scoped)
	}
	if full := Check([]Finding{dead}, []Marker{covering, stale}, true); len(full.Stale) != 1 {
		t.Errorf("Check(checkStale=true).Stale = %#v; want the stale marker reported", full.Stale)
	}
}

func TestDiagnosisReportNamesTheTools(t *testing.T) {
	diag := Diagnosis{
		Unmarked: []Finding{{File: "a.go", Line: 10, Column: 6, Function: "Dead", Source: "integration+msb"}},
		Stale:    []Marker{{File: "b.go", Line: 12, Reason: "test seam", Scope: ScopeDeclaration, SiteLine: 13}},
		Unusable: []string{"c.go:3: malformed //deadcode:ignore"},
	}
	report := diag.Report()
	for _, want := range []string{"a.go:10:6", "unreachable func: Dead", "integration+msb", "b.go:12", "c.go:3"} {
		if !strings.Contains(report, want) {
			t.Errorf("Report() = %q; want it to mention %q", report, want)
		}
	}
}

func TestScopeNameLabelsBothScopes(t *testing.T) {
	for _, tc := range []struct {
		scope Scope
		want  string
	}{
		{ScopeFile, "file"},
		{ScopeDeclaration, "declaration"},
	} {
		if got := scopeName(tc.scope); got != tc.want {
			t.Errorf("scopeName(%v) = %q; want %q", tc.scope, got, tc.want)
		}
	}
}

// TestMergeSourcesOrdersAcrossFilesAndLines drives the comparator's file and
// line branches; the end-to-end tests never merge findings across both.
func TestMergeSourcesOrdersAcrossFilesAndLines(t *testing.T) {
	got := mergeSources([]Finding{
		{File: "b.go", Line: 1, Source: "default"},
		{File: "a.go", Line: 9, Source: "default"},
		{File: "a.go", Line: 2, Source: "msb"},
	})
	want := []Finding{
		{File: "a.go", Line: 2, Source: "msb"},
		{File: "a.go", Line: 9, Source: "default"},
		{File: "b.go", Line: 1, Source: "default"},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mergeSources = %#v; want %#v (-want +got):\n%s", got, want, diff)
	}
}

func TestMergeSourceNames(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing string
		added    string
		want     string
	}{
		{"first source wins an absent existing", "", "default", "default"},
		{"an absent addition keeps the existing", "default", "", "default"},
		{"distinct names are unioned in sorted order", "default", "msb", "default,msb"},
		{"a repeated name is not duplicated", "default,msb", "msb", "default,msb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := mergeSourceNames(tc.existing, tc.added); got != tc.want {
				t.Errorf("mergeSourceNames(%q, %q) = %q; want %q", tc.existing, tc.added, got, tc.want)
			}
		})
	}
}
