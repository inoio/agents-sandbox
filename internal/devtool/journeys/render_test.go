package journeys

import (
	"strings"
	"testing"
)

func floatPointer(value float64) *float64 { return &value }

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
		Wall:  floatPointer(65),
		Cells: []Cell{
			{Journey: "alpha", Harness: "harness|pipe\nnewline", Action: "pass", Duration: "1s", Step: "ok|step\nnext"},
			{Journey: "alpha", Harness: "codex", Action: "fail", Duration: "1s", Step: "fails", Body: "body line\n"},
			{Journey: "beta", Harness: "skip", Action: "skip", Duration: "1s", Step: "skip reason"},
			{Journey: "beta", Harness: "pending", Action: "pending", Duration: "-", Step: ""},
		},
		WallText: "1m 5s",
	}

	markdown := RenderMarkdown(report, "note & raw")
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
		Wall:        floatPointer(18*60 + 13),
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
	for _, want := range []string{
		"<!DOCTYPE html>",
		`<p class="note">⚠️ note &amp; &lt; &gt; &quot; &apos;</p>`,
		"<h2>alpha&apos;one</h2>",
		"<td>harness&quot;two</td>",
		"step &lt;b&gt; &amp; &apos;x&apos;",
		"body &lt;script&gt;alert(1)&lt;/script&gt; &amp; &quot;quotes&quot; &apos;single&apos;",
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
		Wall:        floatPointer(61),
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
	if got := RenderSummary(Report{Cells: []Cell{{Journey: "j", Harness: "h", Action: "pass"}}, Wall: floatPointer(5), WallText: "5s"}, ""); got != "journeys: 1 cell: 1 passed, 0 failed, 0 skipped in 5s\n" {
		t.Errorf("single summary = %q", got)
	}
}
