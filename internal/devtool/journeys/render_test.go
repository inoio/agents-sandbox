package journeys

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestStatusHelpers(t *testing.T) {
	t.Parallel()
	if got := statusText("pass"); got != "✅ passed" {
		t.Errorf("pass status = %q", got)
	}
	if got := statusText("fail"); got != "❌ failed" {
		t.Errorf("fail status = %q", got)
	}
	if got := statusText("skip"); got != "⏭️ skipped" {
		t.Errorf("skip status = %q", got)
	}
	if got := statusText("pending"); got != "⚠️ no result" {
		t.Errorf("pending status = %q", got)
	}
	if got := cssClass("pass"); got != "pass" {
		t.Errorf("pass class = %q", got)
	}
	if got := cssClass("skip"); got != "skip" {
		t.Errorf("skip class = %q", got)
	}
	if got := cssClass("fail"); got != "bad" {
		t.Errorf("fail class = %q", got)
	}
	if got := cssClass("pending"); got != "bad" {
		t.Errorf("pending class = %q", got)
	}

	zero := Report{}
	if counts := countCells(zero); counts.total != 0 {
		t.Errorf("zero counts = %+v", counts)
	}
	report := Report{Cells: []Cell{
		{Action: "pass"},
		{Action: "fail"},
		{Action: "skip"},
		{Action: "pending"},
		{Action: "pending"},
	}}
	counts := countCells(report)
	if counts.total != 5 || counts.passed != 1 || counts.failed != 1 || counts.skipped != 1 || counts.pending != 2 {
		t.Errorf("counts = %+v", counts)
	}

	if !suiteFailure(Report{Suite: Suite{Action: "fail"}, Cells: []Cell{{Action: "pass"}}}) {
		t.Error("suite fail with all passing cells and no build output is a suite failure")
	}
	if suiteFailure(Report{Suite: Suite{Action: "fail"}, Cells: []Cell{{Action: "fail"}}}) {
		t.Error("a failed cell explains the failure")
	}
	if suiteFailure(Report{Suite: Suite{Action: "fail"}, BuildOutput: []string{"compile error\n"}}) {
		t.Error("build output explains the failure")
	}
	if suiteFailure(Report{Suite: Suite{Action: "pass"}}) {
		t.Error("passing suite is not a failure")
	}
}

func TestRenderMarkdownEscaping(t *testing.T) {
	t.Parallel()
	report := Report{
		Suite: Suite{Action: "fail"},
		Wall:  new(float64(65)),
		Cells: []Cell{
			{Journey: "alpha", Harness: "harness|pipe\nnewline", Action: "pass", Duration: "1s", Step: "ok|step\nnext"},
			{Journey: "alpha", Harness: "codex", Action: "fail", Duration: "1s", Step: "fails", Body: "body line\n"},
			{Journey: "beta", Harness: "skip", Action: "skip", Duration: "1s", Step: "skip reason"},
			{Journey: "beta", Harness: "pending", Action: "pending", Duration: "-", Step: ""},
		},
		WallText: "1m 5s",
	}

	markdown := RenderMarkdown(report, "note & raw")
	if !strings.HasPrefix(markdown, "## Harness journeys\n\n") {
		t.Errorf("markdown header = %q", markdown)
	}
	for _, want := range []string{
		"**4 cells: 1 passed, 1 failed, 1 skipped, 1 with no result** in 1m 5s\n",
		"\n> ⚠️ note & raw\n",
		"| harness\\|pipe newline | ✅ passed | 1s | ok\\|step next |",
		"| codex | ❌ failed | 1s | fails |",
		"| skip | ⏭️ skipped | 1s | skip reason |",
		"| pending | ⚠️ no result | - |  |",
		"~~~~\nbody line\n~~~~",
		"<details>\n<summary><b>alpha / codex</b> - fails</summary>",
		"<summary><b>beta / pending</b> - ⚠️ no result</summary>",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("markdown missing %q:\n%s", want, markdown)
		}
	}
	if got := strings.Count(markdown, "### alpha"); got != 1 {
		t.Errorf("### alpha headings = %d, want 1:\n%s", got, markdown)
	}
	if got := strings.Count(markdown, "### beta"); got != 1 {
		t.Errorf("### beta headings = %d, want 1:\n%s", got, markdown)
	}
	if got := strings.Count(markdown, "| Harness | Result | Duration | Detail |"); got != 2 {
		t.Errorf("journey table headers = %d, want 2:\n%s", got, markdown)
	}
	alphaStart := strings.Index(markdown, "### alpha")
	betaStart := strings.Index(markdown, "### beta")
	failuresStart := strings.Index(markdown, "### Failures")
	if alphaStart < 0 || betaStart < 0 || failuresStart < 0 ||
		alphaStart >= betaStart || betaStart >= failuresStart {
		t.Fatalf("markdown section order wrong:\n%s", markdown)
	}
	alphaSection := markdown[alphaStart:betaStart]
	betaSection := markdown[betaStart:failuresStart]
	if !strings.Contains(alphaSection, "| codex |") ||
		strings.Contains(alphaSection, "| skip |") ||
		!strings.Contains(betaSection, "| skip |") ||
		strings.Contains(betaSection, "| codex |") {
		t.Errorf("journey tables mixed cells:\n%s", markdown)
	}

	singular := Report{Cells: []Cell{{Journey: "only", Harness: "h", Action: "pass", Duration: "1s"}}}
	if !strings.Contains(RenderMarkdown(singular, ""), "**1 cell: 1 passed, 0 failed, 0 skipped**\n") {
		t.Errorf("singular markdown:\n%s", RenderMarkdown(singular, ""))
	}
	empty := RenderMarkdown(Report{Incomplete: true}, "")
	if !strings.Contains(empty, "**No journey cell ran**\n") {
		t.Errorf("empty markdown:\n%s", empty)
	}
}

func TestRenderHTMLStandaloneAndEscaping(t *testing.T) {
	t.Parallel()
	report := Report{
		Incomplete:  true,
		BuildOutput: []string{"build <failure> & more\n"},
		Wall:        new(float64(18*60 + 13)),
		WallText:    "18m 13s",
		Cells: []Cell{
			{
				Journey:  "alpha'one",
				Harness:  `harness"two`,
				Action:   "fail",
				Duration: "1s",
				Step:     "step <b> & 'x'",
				Body:     `body <script>alert(1)</script> & "quotes" 'single'`,
			},
			{Journey: "alpha'one", Harness: "pending", Action: "pending", Duration: "-"},
		},
	}

	html := RenderHTML(report, `note & < > " '`)
	for _, styleLine := range htmlStyleLines {
		if !strings.Contains(html, styleLine) {
			t.Errorf("html missing style line %q", styleLine)
		}
	}
	if !strings.Contains(html, "</style>\n</head>\n<body>\n<h1>Harness journeys</h1>\n") {
		t.Errorf("html missing header markup")
	}
	for _, want := range []string{
		"<!DOCTYPE html>",
		`<p class="note">⚠️ note &amp; &lt; &gt; &quot; &apos;</p>`,
		`<p class="note">⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.</p>`,
		"<h2>alpha&apos;one</h2>",
		"<td>harness&quot;two</td>",
		"step &lt;b&gt; &amp; &apos;x&apos;",
		"body &lt;script&gt;alert(1)&lt;/script&gt; &amp; &quot;quotes&quot; &apos;single&apos;",
		"<summary>alpha&apos;one / harness&quot;two - step &lt;b&gt; &amp; &apos;x&apos;</summary>",
		"<summary>alpha&apos;one / pending - ⚠️ no result</summary>",
		"build &lt;failure&gt; &amp; more",
		"2 cells: 0 passed, 1 failed, 0 skipped, 1 with no result - 18m 13s",
		"Rendered from the suite's test2json stream by devtool journeys-summary.",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("html missing %q:\n%s", want, html)
		}
	}
	for _, unwanted := range []string{"<script", "<link", "src="} {
		if strings.Contains(html, unwanted) {
			t.Errorf("html contains %q", unwanted)
		}
	}
	if !strings.HasSuffix(html, "</html>\n") {
		t.Errorf("html does not end with </html>\\n: %q", html[max(0, len(html)-40):])
	}

	suiteOnly := Report{
		Suite: Suite{Action: "fail", Body: "suite <body> & 'quoted'\n"},
		Cells: []Cell{{Journey: "j", Harness: "h", Action: "pass", Duration: "1s"}},
	}
	suiteHTML := RenderHTML(suiteOnly, "")
	for _, want := range []string{
		"The run failed outside the cells",
		"suite &lt;body&gt; &amp; &apos;quoted&apos;",
	} {
		if !strings.Contains(suiteHTML, want) {
			t.Errorf("suite html missing %q:\n%s", want, suiteHTML)
		}
	}
}

func TestRenderSummary(t *testing.T) {
	t.Parallel()
	report := Report{
		Incomplete:  true,
		BuildOutput: []string{"build line\n"},
		Wall:        new(float64(61)),
		WallText:    "1m 1s",
		Cells: []Cell{
			{Journey: "alpha", Harness: "codex", Action: "fail", Step: "Then it works"},
			{Journey: "alpha", Harness: "pi", Action: "fail", Step: ""},
			{Journey: "beta", Harness: "opencode2", Action: "pending"},
			{Journey: "gamma", Harness: "codex", Action: "pass"},
		},
	}

	summary := RenderSummary(report, "note text")
	want := "journeys: 4 cells: 1 passed, 2 failed, 0 skipped, 1 no result in 1m 1s\n" +
		"journeys: warning: note text\n" +
		"journeys: warning: the suite did not report a complete result\n" +
		"journeys: the suite did not build:\n" +
		"build line\n" +
		"journeys: fail alpha/codex: Then it works\n" +
		"journeys: fail alpha/pi\n" +
		"journeys: no result beta/opencode2\n"
	if summary != want {
		t.Errorf("summary:\n%s\nwant:\n%s", summary, want)
	}

	outside := Report{
		Suite: Suite{Action: "fail", Body: "outside diagnostic\n"},
		Cells: []Cell{{Journey: "j", Harness: "h", Action: "pass"}},
	}
	outsideWant := "journeys: 1 cell: 1 passed, 0 failed, 0 skipped\n" +
		"journeys: the run failed outside the cells\n"
	if got := RenderSummary(outside, ""); got != outsideWant {
		t.Errorf("outside summary:\n%s\nwant:\n%s", got, outsideWant)
	}

	if got := RenderSummary(Report{}, ""); got != "journeys: no journey cell ran\n" {
		t.Errorf("empty summary = %q", got)
	}
	if got := RenderSummary(
		Report{Cells: []Cell{{Journey: "j", Harness: "h", Action: "pass"}}, Wall: new(float64(5)), WallText: "5s"},
		"",
	); got != "journeys: 1 cell: 1 passed, 0 failed, 0 skipped in 5s\n" {
		t.Errorf("single summary = %q", got)
	}
}

func TestRenderBuildTimings(t *testing.T) {
	t.Parallel()
	report := Report{
		Builds: []Build{
			{Agent: "opencode2", Project: "opencode2-selected", Duration: "21.133s"},
			{Agent: "pi", Project: "pi&more", Duration: "2m 4s"},
		},
		FirstCell: "2m3s",
		Cells:     []Cell{{Journey: "j", Harness: "opencode2", Action: "pass", Duration: "1s"}},
	}

	markdown := RenderMarkdown(report, "")
	for _, want := range []string{
		"### Build timings",
		"First journey cell started 2m3s after suite start.",
		"| opencode2 | opencode2-selected | 21.133s |",
		"| pi | pi&more | 2m 4s |",
	} {
		if !strings.Contains(markdown, want) {
			t.Errorf("markdown missing %q:\n%s", want, markdown)
		}
	}
	if strings.Index(markdown, "### Build timings") > strings.Index(markdown, "### j") {
		t.Errorf("build timings should render before the journey tables:\n%s", markdown)
	}

	html := RenderHTML(report, "")
	for _, want := range []string{
		"<h2>Build timings</h2>",
		"<p>First journey cell started 2m3s after suite start.</p>",
		"<td>opencode2</td><td>opencode2-selected</td><td>21.133s</td>",
		"<td>pi</td><td>pi&amp;more</td><td>2m 4s</td>",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("html missing %q:\n%s", want, html)
		}
	}

	summary := RenderSummary(report, "")
	for _, want := range []string{
		"journeys: build opencode2 image for project opencode2-selected in 21.133s\n",
		"journeys: build pi image for project pi&more in 2m 4s\n",
		"journeys: first cell 2m3s after suite start\n",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary missing %q:\n%s", want, summary)
		}
	}

	empty := Report{Cells: []Cell{{Journey: "j", Harness: "h", Action: "pass", Duration: "1s"}}}
	for name, rendered := range map[string]string{
		"markdown": RenderMarkdown(empty, ""),
		"html":     RenderHTML(empty, ""),
		"summary":  RenderSummary(empty, ""),
	} {
		if strings.Contains(rendered, "Build timings") || strings.Contains(rendered, "first cell") ||
			strings.Contains(rendered, "journeys: build") {
			t.Errorf("%s rendered timing output without timing data:\n%s", name, rendered)
		}
	}
}

// TestWriteBuildsSections compares the exact Build timings section of each
// renderer across the four timing combinations, pinning every header, row,
// and closing tag the section emits.
func TestWriteBuildsSections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		report       Report
		markdownWant string
		htmlWant     string
	}{
		{
			name:         "only builds",
			report:       Report{Builds: []Build{{Agent: "pi", Project: "pi-proj", Duration: "2m 4s"}}},
			markdownWant: "\n### Build timings\n\n| Harness | Project | Duration |\n| --- | --- | --- |\n| pi | pi-proj | 2m 4s |\n\n",
			htmlWant: "\n<section>\n<h2>Build timings</h2>\n" +
				"<table>\n<tr><th>Harness</th><th>Project</th><th>Duration</th></tr>\n" +
				"<tr><td>pi</td><td>pi-proj</td><td>2m 4s</td></tr>\n" +
				"</table>\n</section>\n",
		},
		{
			name:         "only first cell",
			report:       Report{FirstCell: "2m3s"},
			markdownWant: "\n### Build timings\n\nFirst journey cell started 2m3s after suite start.\n\n",
			htmlWant: "\n<section>\n<h2>Build timings</h2>\n" +
				"<p>First journey cell started 2m3s after suite start.</p>\n" +
				"</section>\n",
		},
		{
			name:   "both",
			report: Report{Builds: []Build{{Agent: "pi", Project: "pi-proj", Duration: "2m 4s"}}, FirstCell: "2m3s"},
			markdownWant: "\n### Build timings\n\nFirst journey cell started 2m3s after suite start.\n\n" +
				"\n| Harness | Project | Duration |\n| --- | --- | --- |\n| pi | pi-proj | 2m 4s |\n\n",
			htmlWant: "\n<section>\n<h2>Build timings</h2>\n" +
				"<p>First journey cell started 2m3s after suite start.</p>\n" +
				"<table>\n<tr><th>Harness</th><th>Project</th><th>Duration</th></tr>\n" +
				"<tr><td>pi</td><td>pi-proj</td><td>2m 4s</td></tr>\n" +
				"</table>\n</section>\n",
		},
		{
			name:         "neither",
			report:       Report{},
			markdownWant: "",
			htmlWant:     "",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			var markdown strings.Builder
			writeMarkdownBuilds(&markdown, testCase.report)
			if diff := cmp.Diff(testCase.markdownWant, markdown.String()); diff != "" {
				t.Errorf("markdown build timings mismatch (-want +got):\n%s", diff)
			}
			var html strings.Builder
			writeHTMLBuilds(&html, testCase.report)
			if diff := cmp.Diff(testCase.htmlWant, html.String()); diff != "" {
				t.Errorf("html build timings mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestRenderMarkdownOptionalSections(t *testing.T) {
	t.Parallel()
	if got, want := RenderMarkdown(Report{}, ""),
		"## Harness journeys\n\n**No journey cell ran**\n\n"; got != want {
		t.Errorf("empty markdown = %q, want %q", got, want)
	}
	if got, want := RenderMarkdown(Report{Incomplete: true}, ""),
		"## Harness journeys\n\n**No journey cell ran**\n\n"+
			"\n> ⚠️ The suite did not report a complete result (an interrupted or timed-out run), so the report may be missing what came after.\n\n"; got != want {
		t.Errorf("incomplete markdown = %q, want %q", got, want)
	}
	if got, want := RenderMarkdown(Report{BuildOutput: []string{"compile error\n"}}, ""),
		"## Harness journeys\n\n**No journey cell ran**\n\n"+
			"\nThe suite did not build:\n\n~~~~\ncompile error\n~~~~\n\n"; got != want {
		t.Errorf("build markdown = %q, want %q", got, want)
	}

	single := Report{Cells: []Cell{
		{Journey: "j", Harness: "h", Action: "fail", Duration: "1s", Step: "boom", Body: "trace\n"},
	}}
	singleMarkdown := RenderMarkdown(single, "")
	if !strings.Contains(singleMarkdown, "\n### Failures\n") ||
		!strings.Contains(singleMarkdown, "<summary><b>j / h</b> - boom</summary>\n\n~~~~\ntrace\n~~~~") {
		t.Errorf("single-failure markdown:\n%s", singleMarkdown)
	}

	const marker = "### The run failed outside the cells"
	suiteCases := []struct {
		name    string
		report  Report
		present bool
	}{
		{
			"suite failure with body",
			Report{Suite: Suite{Action: "fail", Body: "x"}, Cells: []Cell{{Action: "pass"}}},
			true,
		},
		{
			"suite failure empty body",
			Report{Suite: Suite{Action: "fail"}, Cells: []Cell{{Action: "pass"}}},
			false,
		},
		{
			"body without suite failure",
			Report{Suite: Suite{Action: "pass", Body: "x"}, Cells: []Cell{{Action: "pass"}}},
			false,
		},
		{
			"failed cell explains body",
			Report{Suite: Suite{Action: "fail", Body: "x"}, Cells: []Cell{{Action: "fail"}}},
			false,
		},
	}
	for _, testCase := range suiteCases {
		got := RenderMarkdown(testCase.report, "")
		if strings.Contains(got, marker) != testCase.present {
			t.Errorf("%s: contains %q = %v, want %v:\n%s",
				testCase.name, marker, strings.Contains(got, marker), testCase.present, got)
		}
		if testCase.present && !strings.Contains(got, "~~~~\nx~~~~") {
			t.Errorf("%s: missing suite body:\n%s", testCase.name, got)
		}
	}
}

func TestRenderHTMLSections(t *testing.T) {
	t.Parallel()
	empty := RenderHTML(Report{}, "")
	if !strings.Contains(empty, "<p>No journey cell ran</p>") {
		t.Errorf("empty html count line missing:\n%s", empty)
	}
	for _, unwanted := range []string{"<section>", "</section>", "The suite did not build", "did not report a complete result"} {
		if strings.Contains(empty, unwanted) {
			t.Errorf("empty html contains %q:\n%s", unwanted, empty)
		}
	}

	single := RenderHTML(Report{Cells: []Cell{
		{Journey: "alpha", Harness: "alpha-harness", Action: "pass", Duration: "1s"},
		{Journey: "beta", Harness: "beta-harness", Action: "skip", Duration: "1s"},
	}}, "")
	if !strings.Contains(single, "<p>2 cells: 1 passed, 0 failed, 1 skipped</p>") {
		t.Errorf("single html count line wrong:\n%s", single)
	}
	if strings.Contains(single, ", 0 with no result") {
		t.Errorf("zero pending rendered a pending clause:\n%s", single)
	}
	if strings.Contains(single, "No journey cell ran") {
		t.Errorf("non-empty html says no journey cell ran:\n%s", single)
	}
	alphaSection := strings.Index(single, "<h2>alpha</h2>")
	betaSection := strings.Index(single, "<h2>beta</h2>")
	if alphaSection < 0 || betaSection < 0 || alphaSection >= betaSection {
		t.Fatalf("journey section order wrong:\n%s", single)
	}
	if !strings.Contains(single[alphaSection:betaSection], "<td>alpha-harness</td>") ||
		strings.Contains(single[alphaSection:betaSection], "<td>beta-harness</td>") ||
		!strings.Contains(single[betaSection:], "<td>beta-harness</td>") ||
		strings.Contains(single[betaSection:], "<td>alpha-harness</td>") {
		t.Errorf("journey sections mixed cells:\n%s", single)
	}
	if strings.Count(single, "</table>\n</section>") != 2 {
		t.Errorf("journey table closing count wrong:\n%s", single)
	}

	oneFailure := RenderHTML(Report{Cells: []Cell{
		{Journey: "j", Harness: "h", Action: "fail", Duration: "1s", Body: "trace\n"},
	}}, "")
	if !strings.Contains(oneFailure, "<section>\n<h2>Failures</h2>") {
		t.Errorf("one-failure html missing Failures heading:\n%s", oneFailure)
	}
	if strings.Count(oneFailure, "</section>") != 2 {
		t.Errorf("one-failure html section closing count wrong:\n%s", oneFailure)
	}
	if !strings.Contains(oneFailure, "<summary>j / h</summary>") {
		t.Errorf("empty-step failure label wrong:\n%s", oneFailure)
	}

	singleCell := RenderHTML(Report{Cells: []Cell{
		{Journey: "j", Harness: "h", Action: "pass", Duration: "1s"},
	}}, "")
	if !strings.Contains(singleCell, "<p>1 cell: 1 passed, 0 failed, 0 skipped</p>") {
		t.Errorf("one-cell html count line wrong:\n%s", singleCell)
	}

	const marker = "The run failed outside the cells"
	suiteCases := []struct {
		name    string
		report  Report
		present bool
	}{
		{
			"suite failure with body",
			Report{Suite: Suite{Action: "fail", Body: "x"}, Cells: []Cell{{Action: "pass"}}},
			true,
		},
		{
			"suite failure empty body",
			Report{Suite: Suite{Action: "fail"}, Cells: []Cell{{Action: "pass"}}},
			false,
		},
		{
			"body without suite failure",
			Report{Suite: Suite{Action: "pass", Body: "x"}, Cells: []Cell{{Action: "pass"}}},
			false,
		},
		{
			"failed cell explains body",
			Report{Suite: Suite{Action: "fail", Body: "x"}, Cells: []Cell{{Action: "fail"}}},
			false,
		},
	}
	for _, testCase := range suiteCases {
		got := RenderHTML(testCase.report, "")
		if strings.Contains(got, marker) != testCase.present {
			t.Errorf("%s: contains %q = %v, want %v",
				testCase.name, marker, strings.Contains(got, marker), testCase.present)
		}
		if testCase.present && !strings.Contains(got, "<pre>x</pre>") {
			t.Errorf("%s: missing suite body", testCase.name)
		}
	}

	summaryCases := []struct {
		name    string
		report  Report
		present bool
	}{
		{
			"suite failure with one-char body",
			Report{Suite: Suite{Action: "fail", Body: "x"}, Cells: []Cell{{Action: "pass"}}},
			true,
		},
		{
			"suite failure empty body",
			Report{Suite: Suite{Action: "fail"}, Cells: []Cell{{Action: "pass"}}},
			false,
		},
		{
			"body without suite failure",
			Report{Suite: Suite{Action: "pass", Body: "x"}, Cells: []Cell{{Action: "pass"}}},
			false,
		},
	}
	for _, testCase := range summaryCases {
		got := RenderSummary(testCase.report, "")
		found := strings.Contains(got, "journeys: the run failed outside the cells")
		if found != testCase.present {
			t.Errorf("%s: outside-cells line = %v, want %v: %q",
				testCase.name, found, testCase.present, got)
		}
	}
}
