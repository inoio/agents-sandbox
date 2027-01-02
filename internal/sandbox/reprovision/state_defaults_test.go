package reprovision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const claudeState = "/home/dev/.claude.json"

func workspaceTrust() map[string]any {
	return map[string]any{"projects": map[string]any{"/workspace": map[string]any{"hasTrustDialogAccepted": true}}}
}

func TestMergeStateDefaultFillsMissingKeys(t *testing.T) {
	cases := map[string]struct {
		content     string
		wantChanged bool
		wantOK      bool
	}{
		"a missing state file is created": {"", true, true},
		"other keys and projects are kept": {
			`{"oauthAccount":{"email":"a@b"},"tip":"<a&b>","numStartups":12345678901234567,"projects":{"/other":{"x":1}}}`,
			true,
			true,
		},
		"an accepted trust is left alone": {
			`{"projects":{"/workspace":{"hasTrustDialogAccepted":true,"history":[]}}}`,
			false,
			true,
		},
		"a refused trust is kept": {
			`{"projects":{"/workspace":{"hasTrustDialogAccepted":false}}}`,
			false,
			true,
		},
		"a non-table projects is replaced":          {`{"projects":"x"}`, true, true},
		"an undecodable file is left alone":         {`{not json`, false, false},
		"a non-object document is left alone":       {`[1,2]`, false, false},
		"a null document is left alone":             {`null`, false, false},
		"a one-byte document is left alone":         {`7`, false, false},
		"a trailing-input file is left alone":       {`{"foreign":1} junk`, false, false},
		"a whitespace-only file is an empty object": {"  \n ", true, true},
	}
	for name, tc := range cases {
		merged, changed, ok := mergeStateDefault([]byte(tc.content), nil, StateDefault{Keys: workspaceTrust()})
		if changed != tc.wantChanged || ok != tc.wantOK {
			t.Errorf("%s: changed, ok = %v, %v; want %v, %v", name, changed, ok, tc.wantChanged, tc.wantOK)
			continue
		}
		if !changed {
			continue
		}
		var document map[string]any
		decoder := json.NewDecoder(bytes.NewReader(merged))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			t.Fatalf("%s: merged is not JSON: %v", name, err)
		}
		projects := document["projects"].(map[string]any)
		if projects["/workspace"].(map[string]any)["hasTrustDialogAccepted"] != true {
			t.Errorf("%s: merged = %s, want the trust accepted", name, merged)
		}
		if name == "other keys and projects are kept" {
			if !strings.Contains(string(merged), "\n  \"tip\": \"<a&b>\"") {
				t.Errorf("%s: merged = %s, want two-space indent and no HTML escaping", name, merged)
			}
			if document["oauthAccount"] == nil || projects["/other"] == nil ||
				document["numStartups"].(json.Number).String() != "12345678901234567" {
				t.Errorf("%s: merged = %s, want every other key kept exactly", name, merged)
			}
		}
	}
}

func decodeTestJSON(t *testing.T, content string) map[string]any {
	t.Helper()
	var document map[string]any
	decoder := json.NewDecoder(strings.NewReader(content))
	decoder.UseNumber()
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode test JSON %q: %v", content, err)
	}
	return document
}

func claudeOwnedState(content, base string, owned map[string]any) ([]byte, bool, bool) {
	return mergeStateDefault([]byte(content), []byte(base), StateDefault{
		VMPath: claudeState,
		Table:  claudeLauncherTable(),
		Owned:  owned,
	})
}

// claudeLauncherTable is claude-code's launcher MCP table in the resolved
// StateDefault.
func claudeLauncherTable() *agent.LauncherTable {
	return &agent.LauncherTable{File: "mcp.json", Key: "mcpServers"}
}

func TestMergeStateDefaultOwnedEntriesKeepsForeignKeysAndServers(t *testing.T) {
	merged, changed, ok := claudeOwnedState(
		`{"oauthAccount":{"email":"a@b"},"numStartups":7,`+
			`"mcpServers":{"guest":{"type":"stdio","command":"guest"},"github":{"url":"https://github.example"}}}`,
		`{"mcpServers":{"gone":{"command":"old"}}}`,
		decodeTestJSON(t, `{"context7":{"type":"http","url":"https://context7.example/mcp"}}`),
	)
	if !changed || !ok {
		t.Fatalf("changed, ok = %v, %v; want true, true", changed, ok)
	}
	want := decodeTestJSON(t, `{
		"oauthAccount":{"email":"a@b"},
		"numStartups":7,
		"mcpServers":{
			"guest":{"type":"stdio","command":"guest"},
			"github":{"url":"https://github.example"},
			"context7":{"type":"http","url":"https://context7.example/mcp"}
		}
	}`)
	if diff := cmp.Diff(want, decodeTestJSON(t, string(merged))); diff != "" {
		t.Errorf("merged (-want +got):\n%s", diff)
	}
}

func TestMergeStateDefaultOwnedEntriesPreservesExactNumbers(t *testing.T) {
	const (
		startups = "12345678901234567"
		timeout  = "18446744073709551615"
	)
	merged, changed, ok := claudeOwnedState(
		`{"numStartups":`+startups+`,"mcpServers":{"guest":{"command":"x","timeout":`+timeout+`}}}`,
		"",
		decodeTestJSON(t, `{"added":{"command":"y","timeout":9007199254740993}}`),
	)
	if !changed || !ok {
		t.Fatalf("changed, ok = %v, %v; want true, true", changed, ok)
	}
	document := decodeTestJSON(t, string(merged))
	if got := document["numStartups"].(json.Number).String(); got != startups {
		t.Errorf("numStartups = %s, want %s", got, startups)
	}
	servers := document["mcpServers"].(map[string]any)
	if got := servers["guest"].(map[string]any)["timeout"].(json.Number).String(); got != timeout {
		t.Errorf("guest timeout = %s, want %s", got, timeout)
	}
	if got := servers["added"].(map[string]any)["timeout"].(json.Number).String(); got != "9007199254740993" {
		t.Errorf("added timeout = %s, want 9007199254740993", got)
	}
}

func TestMergeStateDefaultOwnedEntriesReplacesWholeEntry(t *testing.T) {
	merged, changed, ok := claudeOwnedState(
		`{"mcpServers":{"docs":{"command":"old","args":["--old"],"env":{"A":"1"}}}}`,
		`{"mcpServers":{"docs":{"command":"old","args":["--old"],"env":{"A":"1"}}}}`,
		decodeTestJSON(t, `{"docs":{"command":"new"}}`),
	)
	if !changed || !ok {
		t.Fatalf("changed, ok = %v, %v; want true, true", changed, ok)
	}
	want := decodeTestJSON(t, `{"mcpServers":{"docs":{"command":"new"}}}`)
	if diff := cmp.Diff(want, decodeTestJSON(t, string(merged))); diff != "" {
		t.Errorf("merged (-want +got):\n%s", diff)
	}
}

func TestMergeStateDefaultOwnedEntriesRemovesDroppedBaseEntry(t *testing.T) {
	merged, changed, ok := claudeOwnedState(
		`{"mcpServers":{"gone":{"command":"old"},"guest":{"command":"guest"}}}`,
		`{"mcpServers":{"gone":{"command":"old"}}}`,
		nil,
	)
	if !changed || !ok {
		t.Fatalf("changed, ok = %v, %v; want true, true", changed, ok)
	}
	want := decodeTestJSON(t, `{"mcpServers":{"guest":{"command":"guest"}}}`)
	if diff := cmp.Diff(want, decodeTestJSON(t, string(merged))); diff != "" {
		t.Errorf("merged (-want +got):\n%s", diff)
	}
}

func TestMergeStateDefaultOwnedEntriesLeavesInvalidStateFileAlone(t *testing.T) {
	for name, content := range map[string]string{
		"not JSON":       `{not json`,
		"array":          `[1,2]`,
		"null":           `null`,
		"number":         `7`,
		"string":         `"text"`,
		"trailing input": `{"mcpServers":{"s":{"command":"x"}}} junk`,
	} {
		merged, changed, ok := claudeOwnedState(content, "", decodeTestJSON(t, `{"s":{"command":"x"}}`))
		if changed || ok || merged != nil {
			t.Errorf("%s: merged, changed, ok = %q, %v, %v; want nil, false, false", name, merged, changed, ok)
		}
	}
}

// TestMergeStateDefaultOwnedEntriesAddsANilEntry pins that a present table
// gains an owned entry whose JSON value is null: an absent key is not equal to
// the null value it should receive.
func TestMergeStateDefaultOwnedEntriesAddsANilEntry(t *testing.T) {
	merged, changed, ok := claudeOwnedState(
		`{"mcpServers":{}}`,
		`{"mcpServers":{}}`,
		map[string]any{"s": nil},
	)
	if !changed || !ok {
		t.Fatalf("changed, ok = %v, %v; want true, true", changed, ok)
	}
	want := decodeTestJSON(t, `{"mcpServers":{"s":null}}`)
	if diff := cmp.Diff(want, decodeTestJSON(t, string(merged))); diff != "" {
		t.Errorf("merged (-want +got):\n%s", diff)
	}
}

func TestMergeStateDefaultOwnedEntriesNoChangeWritesNothing(t *testing.T) {
	const state = `{"foreign":1,"mcpServers":{"guest":{"command":"g"},"s":{"command":"x"}}}`
	merged, changed, ok := claudeOwnedState(
		state,
		`{"mcpServers":{"s":{"command":"x"}}}`,
		decodeTestJSON(t, `{"s":{"command":"x"}}`),
	)
	if changed || !ok || merged != nil {
		t.Errorf("merged, changed, ok = %q, %v, %v; want nil, false, true", merged, changed, ok)
	}
}

// TestMergeStateDefaultAddsDefaultsAndOwnedEntriesTogether pins that one state
// document write carries both the missing defaults and the launcher's table
// entries.
func TestMergeStateDefaultAddsDefaultsAndOwnedEntriesTogether(t *testing.T) {
	merged, changed, ok := mergeStateDefault(
		[]byte(`{"foreign":1}`),
		nil,
		StateDefault{
			VMPath: claudeState,
			Keys:   workspaceTrust(),
			Table:  claudeLauncherTable(),
			Owned:  decodeTestJSON(t, `{"s":{"command":"x"}}`),
		},
	)
	if !changed || !ok {
		t.Fatalf("changed, ok = %v, %v; want true, true", changed, ok)
	}
	document := decodeTestJSON(t, string(merged))
	if document["foreign"] == nil || document["projects"] == nil || document["mcpServers"] == nil {
		t.Errorf("merged = %s, want the foreign key, default, and owned entries", merged)
	}
	if document["mcpServers"].(map[string]any)["s"] == nil {
		t.Errorf("merged = %s, want the owned server entry", merged)
	}
}

func TestMergeLauncherTablesLastScopeWinsWholeEntry(t *testing.T) {
	generic, perSlug, project := t.TempDir(), t.TempDir(), t.TempDir()
	for dir, content := range map[string]string{
		generic: `{"mcpServers":{"shared":{"command":"generic","args":["--generic"]},"generic":{"command":"g"}}}`,
		perSlug: `{"mcpServers":{"shared":{"command":"per-slug"}}}`,
		project: `{"mcpServers":{"project":{"url":"https://project.example/mcp"}}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ui := termiotest.NewTestMock(t)
	entries, incomplete := loadLauncherTable([]string{generic, perSlug, project}, "mcp.json", "mcpServers", &ui)
	want := decodeTestJSON(t, `{"mcpServers":{
		"shared":{"command":"per-slug"},
		"generic":{"command":"g"},
		"project":{"url":"https://project.example/mcp"}
	}}`)["mcpServers"]
	if diff := cmp.Diff(want, entries); diff != "" {
		t.Errorf("loadLauncherTable (-want +got):\n%s", diff)
	}
	if incomplete {
		t.Error("incomplete = true, want every present decoded file")
	}
}

func TestLoadLauncherTablesSkipsDefaultsWithoutTable(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "mcp.json", `{"mcpServers":{"s":{"command":"x"}}}`)
	ui := termiotest.NewTestMock(t)
	defaults := []StateDefault{
		{VMPath: claudeState},
		{VMPath: "/home/dev/.other.json", Table: claudeLauncherTable()},
	}
	loadLauncherTables(defaults, []string{dir}, &ui)
	if defaults[0].Owned != nil {
		t.Errorf("Owned = %v, want nil for a default without a launcher table", defaults[0].Owned)
	}
	if defaults[0].Incomplete {
		t.Error("Incomplete = true, want it false without a launcher table")
	}
	want := decodeTestJSON(t, `{"s":{"command":"x"}}`)
	if diff := cmp.Diff(want, defaults[1].Owned); diff != "" {
		t.Errorf("a table after a tableless default was skipped; Owned (-want +got):\n%s", diff)
	}
}

// TestLoadLauncherTableIgnoresAnEmptyDirectoryEntry pins that an absent scope
// dir is not joined into a relative read of the working directory.
func TestLoadLauncherTableIgnoresAnEmptyDirectoryEntry(t *testing.T) {
	dir := t.TempDir()
	testutil.WriteFile(t, dir, "mcp.json", `{"mcpServers":{"stray":{"command":"x"}}}`)
	t.Chdir(dir)
	ui := termiotest.NewTestMock(t)
	entries, incomplete := loadLauncherTable([]string{""}, "mcp.json", "mcpServers", &ui)
	if entries != nil || incomplete || len(ui.WarnCalls) != 0 {
		t.Errorf(
			"loadLauncherTable = %v, %v, warnings %v; want no entries and no read of the working directory",
			entries,
			incomplete,
			ui.WarnCalls,
		)
	}
}

func TestStateOwnedFilesSkipsTablelessDefaultsAndDeduplicates(t *testing.T) {
	defaults := []StateDefault{
		{VMPath: claudeState},
		{VMPath: "/home/dev/.one.json", Table: claudeLauncherTable()},
		{VMPath: "/home/dev/.two.json", Table: claudeLauncherTable()},
		{VMPath: "/home/dev/.three.json", Table: &agent.LauncherTable{File: "other.json", Key: "mcpServers"}},
	}
	got := stateOwnedFiles(defaults)
	want := []string{"mcp.json", "other.json"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("stateOwnedFiles (-want +got):\n%s", diff)
	}
}

func TestLoadLauncherTableTellsAnUnreadableFileFromMissingOnes(t *testing.T) {
	emptyTable, noKey, nonTable, readError := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for dir, content := range map[string]string{
		emptyTable: `{"mcpServers":{}}`,
		noKey:      `{}`,
		nonTable:   `{"mcpServers":[]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(readError, "mcp.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := []string{"", t.TempDir(), emptyTable, noKey, nonTable, readError}
	ui := termiotest.NewTestMock(t)
	if entries, incomplete := loadLauncherTable(dirs, "mcp.json", "mcpServers", &ui); entries != nil || !incomplete {
		t.Errorf("loadLauncherTable = %v, %v; want no entries and an incomplete view", entries, incomplete)
	}
	if len(ui.WarnCalls) != 2 {
		t.Errorf("warnings = %v, want the non-table and the unreadable file named", ui.WarnCalls)
	}
}

func TestLoadLauncherTablesFillsOwnedEntriesAndMarksABrokenTable(t *testing.T) {
	good, broken := t.TempDir(), t.TempDir()
	testutil.WriteFile(t, good, "mcp.json", `{"mcpServers":{"s":{"command":"x"}}}`)
	testutil.WriteFile(t, broken, "mcp.json", `{not json`)
	ui := termiotest.NewTestMock(t)
	defaults := []StateDefault{{VMPath: claudeState, Table: claudeLauncherTable()}}
	loadLauncherTables(defaults, []string{good, broken}, &ui)
	want := decodeTestJSON(t, `{"s":{"command":"x"}}`)
	if diff := cmp.Diff(want, defaults[0].Owned); diff != "" {
		t.Errorf("Owned (-want +got):\n%s", diff)
	}
	if !defaults[0].Incomplete {
		t.Error("Incomplete = false, want a broken launcher file marked")
	}
}

func TestEncodeStateDocumentReportsAnUnsupportedValue(t *testing.T) {
	if _, err := encodeStateDocument(map[string]any{"bad": make(chan int)}); err == nil {
		t.Error("encodeStateDocument = nil error, want the unsupported value refused")
	}
}

func TestMergeStateDefaultOwnedEntriesIgnoresAnInvalidBase(t *testing.T) {
	merged, changed, ok := claudeOwnedState(
		`{"mcpServers":{"s":{"command":"x"}}}`,
		`{not json`,
		decodeTestJSON(t, `{"s":{"command":"x"}}`),
	)
	if changed || !ok || merged != nil {
		t.Errorf("merged, changed, ok = %q, %v, %v; want nil, false, true", merged, changed, ok)
	}
}

// TestMergeStateDefaultLeavesTheOwnedTableWhenIncomplete pins the incomplete
// gate: when a launcher file exists but cannot be read or decoded, the merge
// applies neither the other scopes' entries nor a removal from the base, even
// though they differ — the launcher does not know what the broken file holds.
func TestMergeStateDefaultLeavesTheOwnedTableWhenIncomplete(t *testing.T) {
	merged, changed, ok := mergeStateDefault(
		[]byte(`{"mcpServers":{"written":{"command":"old"}}}`),
		[]byte(`{"mcpServers":{"written":{"command":"old"}}}`),
		StateDefault{
			VMPath:     claudeState,
			Table:      claudeLauncherTable(),
			Owned:      decodeTestJSON(t, `{"other":{"command":"new"}}`),
			Incomplete: true,
		},
	)
	if changed || !ok || merged != nil {
		t.Errorf("merged, changed, ok = %q, %v, %v; want nil, false, true", merged, changed, ok)
	}
}

func TestLoadLauncherTableSkipsInvalidFilesWithAWarning(t *testing.T) {
	generic, broken, project := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(
		filepath.Join(generic, "mcp.json"),
		[]byte(`{"mcpServers":{"g":{"command":"g"}}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "mcp.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(
		filepath.Join(project, "mcp.json"),
		[]byte(`{"mcpServers":{"p":{"command":"p"}}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)
	entries, incomplete := loadLauncherTable([]string{generic, broken, project}, "mcp.json", "mcpServers", &ui)
	want := decodeTestJSON(t, `{"mcpServers":{"g":{"command":"g"},"p":{"command":"p"}}}`)["mcpServers"]
	if diff := cmp.Diff(want, entries); diff != "" {
		t.Errorf("loadLauncherTable (-want +got):\n%s", diff)
	}
	if !incomplete {
		t.Error("incomplete = false, want the broken file's entries unknown")
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], filepath.Join(broken, "mcp.json")) {
		t.Errorf("warnings = %v, want one naming %s", ui.WarnCalls, filepath.Join(broken, "mcp.json"))
	}
}

// TestLoadLauncherTableRefusesATruncatedOrEmptyLauncherFile pins the strict
// decode: an empty, whitespace-only, or trailing-input mcp.json holds no table
// — it is invalid like an undecodable one, so it cannot remove the servers a
// base recorded — while the valid scopes' entries still merge.
func TestLoadLauncherTableRefusesATruncatedOrEmptyLauncherFile(t *testing.T) {
	empty, whitespace, trailing, good := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for dir, content := range map[string]string{
		empty:      "",
		whitespace: "  \n\t",
		trailing:   `{"mcpServers":{"t":{"command":"t"}}} junk`,
		good:       `{"mcpServers":{"g":{"command":"g"}}}`,
	} {
		testutil.WriteFile(t, dir, "mcp.json", content)
	}
	ui := termiotest.NewTestMock(t)
	entries, incomplete := loadLauncherTable([]string{empty, whitespace, trailing, good}, "mcp.json", "mcpServers", &ui)
	want := decodeTestJSON(t, `{"g":{"command":"g"}}`)
	if diff := cmp.Diff(want, entries); diff != "" {
		t.Errorf("loadLauncherTable (-want +got):\n%s", diff)
	}
	if !incomplete {
		t.Error("incomplete = false, want the invalid launcher files holding the merge off")
	}
	if len(ui.WarnCalls) != 3 {
		t.Errorf("warnings = %v, want the empty, whitespace-only, and trailing-input files named", ui.WarnCalls)
	}
}

// TestLoadLauncherTableVerifiesTheProjectFile pins the project layer's
// verify-on-read for the launcher table: a project-scope mcp.json whose bytes
// differ from the approved ones is refused — the table stays incomplete and the
// refusal is recorded — while a user dir's file, outside the guard, reads
// through.
func TestLoadLauncherTableVerifiesTheProjectFile(t *testing.T) {
	user, project := t.TempDir(), t.TempDir()
	approved := []byte(`{"mcpServers":{"s":{"command":"x"}}}`)
	testutil.WriteFile(t, user, "mcp.json", `{"mcpServers":{"u":{"command":"u"}}}`)
	testutil.WriteFile(t, project, "mcp.json", string(approved))
	t.Cleanup(projectguard.Install([]string{project}, map[string]projectguard.Approval{
		filepath.Join(project, "mcp.json"): projectguard.ApprovalOf(approved),
	}))
	testutil.WriteFile(t, project, "mcp.json", `{"mcpServers":{"changed":{"command":"c"}}}`)
	ui := termiotest.NewTestMock(t)
	entries, incomplete := loadLauncherTable([]string{user, project}, "mcp.json", "mcpServers", &ui)
	want := decodeTestJSON(t, `{"u":{"command":"u"}}`)
	if diff := cmp.Diff(want, entries); diff != "" {
		t.Errorf("loadLauncherTable (-want +got):\n%s", diff)
	}
	if !incomplete {
		t.Error("incomplete = false, want the changed project file holding the merge off")
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], filepath.Join(project, "mcp.json")) {
		t.Errorf("warnings = %v, want one naming the changed project file", ui.WarnCalls)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the changed project file recorded", projectguard.Violation())
	}
}

// TestLoadLauncherTableTreatsAMissingApprovedProjectFileAsIncomplete pins that
// a project file that vanished after approval reaches the warning path instead
// of looking like an absent file: the guard wraps both errors, and the
// verification failure must win.
func TestLoadLauncherTableTreatsAMissingApprovedProjectFileAsIncomplete(t *testing.T) {
	user, project := t.TempDir(), t.TempDir()
	approved := []byte(`{"mcpServers":{"s":{"command":"x"}}}`)
	testutil.WriteFile(t, user, "mcp.json", `{"mcpServers":{"u":{"command":"u"}}}`)
	projectFile := filepath.Join(project, "mcp.json")
	testutil.WriteFile(t, project, "mcp.json", string(approved))
	t.Cleanup(projectguard.Install([]string{project}, map[string]projectguard.Approval{
		projectFile: projectguard.ApprovalOf(approved),
	}))
	if err := os.Remove(projectFile); err != nil {
		t.Fatal(err)
	}
	ui := termiotest.NewTestMock(t)
	entries, incomplete := loadLauncherTable([]string{user, project}, "mcp.json", "mcpServers", &ui)
	want := decodeTestJSON(t, `{"u":{"command":"u"}}`)
	if diff := cmp.Diff(want, entries); diff != "" {
		t.Errorf("loadLauncherTable (-want +got):\n%s", diff)
	}
	if !incomplete {
		t.Error("incomplete = false, want the vanished approved project file holding the merge off")
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], projectFile) {
		t.Errorf("warnings = %v, want one naming %s", ui.WarnCalls, projectFile)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the vanished approved project file recorded", projectguard.Violation())
	}
}

func TestProvisionAppliesStateDefaultsOnlyWhenTheyChangeSomething(t *testing.T) {
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	fs := newProvisionTestFS(map[string][]byte{claudeState: []byte(`{"oauthAccount":{}}`)})
	var shell, exec []string
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &shell, ExecCalls: &exec}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	temporary := claudeState + stateTempSuffix
	if fs.Writes[temporary] == nil {
		t.Fatal("the state default was not written")
	}
	if len(shell) != 0 {
		t.Errorf("shell = %v, want none", shell)
	}
	// Path resolution execs before the helper calls; skip it and pin the
	// helper sequence instead.
	var helper []string
	for _, call := range exec {
		if call == guest.HelperPath+" "+msbtest.PathResolutionVerb {
			continue
		}
		if strings.HasPrefix(call, guest.HelperPath+" ") {
			helper = append(helper, call)
		}
	}
	if len(helper) != 2 ||
		helper[0] != guest.HelperPath+" chmod 0600 "+temporary ||
		!strings.HasPrefix(helper[1], guest.HelperPath+" chown --recursive dev:dev ") ||
		!strings.HasSuffix(helper[1], " "+claudeState) ||
		!slices.Equal(fs.Renames, []msbtest.MockRenameCall{{Source: temporary, Destination: claudeState}}) {
		t.Errorf(
			"exec = %v, renames = %v; want the state file made private, renamed into place, and chowned",
			exec,
			fs.Renames,
		)
	}

	settled := newProvisionTestFS(map[string][]byte{claudeState: fs.Writes[temporary]})
	sb = &msbtest.MockSandbox{FSValue_: settled, ShellCalls: &[]string{}}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, written := settled.Writes[claudeState]; written {
		t.Error("a state file that already holds the defaults was rewritten")
	}
}

func TestProvisionLeavesAnUndecodableStateFile(t *testing.T) {
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	fs := newProvisionTestFS(map[string][]byte{claudeState: []byte(`{not json`)})
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
		cf,
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, written := fs.Writes[claudeState]; written {
		t.Error("an undecodable state file was overwritten")
	}
}

func TestLoadConfigFilesCarriesTheAgentsStateDefaults(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	got := stateDefaultsFor(a, "/home/dev")
	if len(got) != 1 || got[0].VMPath != claudeState {
		t.Errorf("stateDefaultsFor = %+v, want the VM path of .claude.json", got)
	}
	if got[0].Table == nil || *got[0].Table != (agent.LauncherTable{File: "mcp.json", Key: "mcpServers"}) {
		t.Errorf("Table = %+v, want claude-code's launcher MCP table", got[0].Table)
	}
	if got[0].BasePath != mainConfigBasePath("/home/dev", claudeState) {
		t.Errorf("BasePath = %q, want the record beside the state file", got[0].BasePath)
	}
	plain, _ := agent.Lookup("codex")
	if got := stateDefaultsFor(plain, "/home/dev"); len(got) != 0 {
		t.Errorf("stateDefaultsFor(codex) = %+v, want none", got)
	}
}

// TestMergeStateDefaultKeepsStoredEnvKeyAnswers: claude-code's answer about
// the env key sits in customApiKeyResponses, and the launcher's approval is
// declared as a whole value that fills a missing key only: whatever claude-code
// recorded there — a rejection, an approval of another key, or an empty table —
// is kept byte-for-byte through the merge, and only a file without the object
// gains the pre-approval. The trust default fills its missing key regardless.
func TestMergeStateDefaultKeepsStoredEnvKeyAnswers(t *testing.T) {
	const answeredElsewhere = "claude0000answer0012"
	a, _ := agent.Lookup("claude-code")
	defaults := stateDefaultsFor(a, "/home/dev")
	if len(defaults) != 1 {
		t.Fatalf("stateDefaultsFor = %+v, want one default for .claude.json", defaults)
	}
	acceptedTrust := `"projects":{"/workspace":{"hasTrustDialogAccepted":true}}`
	cases := map[string]struct {
		content     string
		wantChanged bool
		responses   map[string]any
	}{
		// A state file without customApiKeyResponses gains the pre-approval.
		"a state file without the object gains the approval": {
			`{"numStartups":3}`,
			true,
			map[string]any{"approved": []any{"${ANTHROPIC_API_KEY}", "SB_ANTHROPIC_API_KEY"}},
		},
		"a stored answer survives the merge of an otherwise changed file": {
			`{"customApiKeyResponses":{"rejected":["${ANTHROPIC_API_KEY}"],"approved":["` +
				answeredElsewhere + `"]}}`,
			true,
			map[string]any{
				"approved": []any{answeredElsewhere},
				"rejected": []any{"${ANTHROPIC_API_KEY}"},
			},
		},
		// The answers are kept byte-for-byte: with the launcher's onboarding
		// defaults present and the trust already accepted nothing is missing,
		// so the merge changes nothing and rewrites no file.
		"a stored rejection of the placeholder is left alone": {
			`{"hasCompletedOnboarding":true,"installMethod":"native",` +
				`"customApiKeyResponses":{"rejected":["${ANTHROPIC_API_KEY}"]},` + acceptedTrust + `}`,
			false,
			nil,
		},
		"a stored approval of another key is left alone": {
			`{"hasCompletedOnboarding":true,"installMethod":"native",` +
				`"customApiKeyResponses":{"approved":["` + answeredElsewhere + `"]},` + acceptedTrust + `}`,
			false,
			nil,
		},
		"an empty object is left alone": {
			`{"hasCompletedOnboarding":true,"installMethod":"native",` +
				`"customApiKeyResponses":{},` + acceptedTrust + `}`,
			false,
			nil,
		},
	}
	for name, tc := range cases {
		merged, changed, ok := mergeStateDefault([]byte(tc.content), nil, StateDefault{Keys: defaults[0].Keys})
		if changed != tc.wantChanged || !ok {
			t.Errorf("%s: changed, ok = %v, %v; want %v, true", name, changed, ok, tc.wantChanged)
			continue
		}
		if !changed {
			if tc.responses != nil {
				t.Fatalf("%s: nothing was merged, want %v evaluated", name, tc.responses)
			}
			continue
		}
		var document map[string]any
		if err := json.Unmarshal(merged, &document); err != nil {
			t.Fatalf("%s: merged is not JSON: %v", name, err)
		}
		projects, _ := document["projects"].(map[string]any)
		workspace, _ := projects["/workspace"].(map[string]any)
		if workspace["hasTrustDialogAccepted"] != true {
			t.Errorf("%s: merged = %s, want the trust accepted", name, merged)
		}
		if diff := cmp.Diff(tc.responses, document["customApiKeyResponses"]); diff != "" {
			t.Errorf("%s: customApiKeyResponses (-want +got):\n%s", name, diff)
		}
	}
}

// TestProvisionNeverRewritesAStoredEnvKeyAnswer: a settled claude-code state
// file holds the launcher's onboarding and install defaults, the accepted
// trust, and the key answer it recorded; provisioning must leave exactly that
// file on disk, byte-for-byte.
func TestProvisionNeverRewritesAStoredEnvKeyAnswer(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	stateDefaults := stateDefaultsFor(a, "/home/dev")
	settled := []byte(`{"hasCompletedOnboarding":true,"installMethod":"native",` +
		`"customApiKeyResponses":{"rejected":["${ANTHROPIC_API_KEY}"]},` +
		`"projects":{"/workspace":{"hasTrustDialogAccepted":true}}}`)
	cf := &ConfigFiles{StateDefaults: stateDefaults}
	fs := newProvisionTestFS(map[string][]byte{claudeState: settled})
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
		cf,
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, written := fs.Writes[claudeState+stateTempSuffix]; written {
		t.Errorf("a settled state file with a stored answer was rewritten")
	}
	if content, err := fs.Read(context.Background(), claudeState); err != nil ||
		!bytes.Equal(content, settled) {
		t.Errorf("the stored answer changed: %q, %v", content, err)
	}
}

func TestMaterializeAppliesStateDefaults(t *testing.T) {
	target := t.TempDir()
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}

	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	info, err := os.Stat(filepath.Join(target, ".claude.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("state file = %v, %v; want it written private", info, err)
	}
}

func TestSetKeysSetsEveryKey(t *testing.T) {
	document := map[string]any{"a": 1}
	if !setKeys(document, map[string]any{"a": 9, "b": 2, "c": 3}) || document["a"] != 1 || document["b"] != 2 ||
		document["c"] != 3 {
		t.Errorf("document = %v, want every missing key set and the present one kept", document)
	}
}

// TestSetKeysIfAbsentFillIsAChange pins the changed flag on a merge whose only
// fill is an agent.IfAbsent: the flag must rise for the IfAbsent alone, not
// ride on a plain key beside it.
func TestSetKeysIfAbsentFillIsAChange(t *testing.T) {
	document := map[string]any{}
	keys := map[string]any{
		"customApiKeyResponses": agent.IfAbsent{"approved": []any{"${ANTHROPIC_API_KEY}"}},
	}
	if !setKeys(document, keys) {
		t.Fatal("setKeys = false, want the IfAbsent fill reported as a change")
	}
	want := map[string]any{"approved": []any{"${ANTHROPIC_API_KEY}"}}
	if diff := cmp.Diff(want, document["customApiKeyResponses"]); diff != "" {
		t.Errorf("customApiKeyResponses (-want +got):\n%s", diff)
	}
}

// TestSetKeysKeepsAStoredIfAbsent pins the other side of the whole-value
// contract: a value the agent recorded under an IfAbsent key is kept
// byte-for-byte, and a merge that only finds it there changes nothing.
func TestSetKeysKeepsAStoredIfAbsent(t *testing.T) {
	recorded := map[string]any{"rejected": []any{"${ANTHROPIC_API_KEY}"}}
	document := map[string]any{"customApiKeyResponses": recorded}
	keys := map[string]any{
		"customApiKeyResponses": agent.IfAbsent{"approved": []any{"${ANTHROPIC_API_KEY}"}},
	}
	if setKeys(document, keys) {
		t.Error("setKeys = true, want the stored answer left alone")
	}
	if diff := cmp.Diff(recorded, document["customApiKeyResponses"]); diff != "" {
		t.Errorf("customApiKeyResponses (-want +got):\n%s", diff)
	}
}

// TestSetKeysIfAbsentDoesNotStopTheLoop: map iteration order is random, so a
// break where the contract is continue drops the keys after an IfAbsent on some
// runs; repeated merges catch the orders where the IfAbsent comes first.
func TestSetKeysIfAbsentDoesNotStopTheLoop(t *testing.T) {
	keys := map[string]any{
		"customApiKeyResponses": agent.IfAbsent{"approved": []any{"${ANTHROPIC_API_KEY}"}},
		"tip":                   "hello",
		"projects":              map[string]any{"/workspace": map[string]any{"hasTrustDialogAccepted": true}},
	}
	want := map[string]any{
		"customApiKeyResponses": map[string]any{"approved": []any{"${ANTHROPIC_API_KEY}"}},
		"tip":                   "hello",
		"projects":              map[string]any{"/workspace": map[string]any{"hasTrustDialogAccepted": true}},
	}
	for range 50 {
		document := map[string]any{}
		if !setKeys(document, keys) {
			t.Fatal("setKeys = false, want the fill reported as a change")
		}
		if diff := cmp.Diff(want, document); diff != "" {
			t.Fatalf("document (-want +got):\n%s", diff)
		}
	}
}

func TestProvisionRecordsAndRemovesOwnedStateBase(t *testing.T) {
	basePath := mainConfigBasePath(VMHomeDir, claudeState)
	cf := &ConfigFiles{StateDefaults: []StateDefault{{
		VMPath:   claudeState,
		BasePath: basePath,
		Table:    claudeLauncherTable(),
		Owned:    decodeTestJSON(t, `{"s":{"command":"x"}}`),
	}}}
	fs := newProvisionTestFS(map[string][]byte{
		claudeState: []byte(`{"mcpServers":{"guest":{"command":"g"}}}`),
	})
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
		cf,
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if fs.Writes[basePath] == nil {
		t.Fatal("the owned state base was not written")
	}
	wantBase := decodeTestJSON(t, `{"mcpServers":{"s":{"command":"x"}}}`)
	if diff := cmp.Diff(wantBase, decodeStateMap(t, fs.Writes[basePath])); diff != "" {
		t.Errorf("base (-want +got):\n%s", diff)
	}
	state := fs.Writes[claudeState+stateTempSuffix]
	if _, added := claudeServers(t, state)["s"]; !added {
		t.Errorf("state = %s, want the owned server added", state)
	}

	empty := &ConfigFiles{StateDefaults: []StateDefault{{
		VMPath:   claudeState,
		BasePath: basePath,
		Table:    claudeLauncherTable(),
		Owned:    nil,
	}}}
	nextFS := newProvisionTestFS(map[string][]byte{
		claudeState: state,
		basePath:    fs.Writes[basePath],
	})
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: nextFS, ShellCalls: &[]string{}},
		empty,
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision empty: %v", err)
	}
	nextState := nextFS.Writes[claudeState+stateTempSuffix]
	if nextState == nil {
		t.Fatal("the state file was not rewritten for the removal")
	}
	servers := claudeServers(t, nextState)
	if _, dropped := servers["s"]; dropped {
		t.Errorf("servers = %v, want the dropped owned server removed", servers)
	}
	if _, kept := servers["guest"]; !kept {
		t.Errorf("servers = %v, want the foreign server kept", servers)
	}
	if !slices.Contains(nextFS.Removed, basePath) {
		t.Errorf("removed = %v, want the empty launcher's base removed", nextFS.Removed)
	}
}

// TestProvisionLeavesOwnedStateAloneWhenItsBaseIsInBindMount mirrors the main
// config's rule for the owned table's base: when the base sits at or beneath a
// configured bind mount, the state file and the base stay untouched instead of
// the base being written through the mount.
func TestProvisionLeavesOwnedStateAloneWhenItsBaseIsInBindMount(t *testing.T) {
	basePath := mainConfigBasePath(VMHomeDir, claudeState)
	state := `{"mcpServers":{"s":{"command":"x"}}}`
	base := `{"mcpServers":{"old":{"command":"old"}}}`
	fs := newProvisionTestFS(map[string][]byte{
		claudeState: []byte(state),
		basePath:    []byte(base),
	})
	cf := &ConfigFiles{
		StateDefaults: []StateDefault{{
			VMPath:   claudeState,
			BasePath: basePath,
			Table:    claudeLauncherTable(),
			Owned:    decodeTestJSON(t, `{"new":{"command":"y"}}`),
		}},
		BindMounts: mounts.Mounts{filepath.Dir(basePath): {}},
	}
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
		cf,
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if fs.Writes[claudeState+stateTempSuffix] != nil {
		t.Error("the state file was rewritten while its base is in a bind mount")
	}
	if fs.Writes[basePath] != nil {
		t.Error("the base was written through the bind mount")
	}
	if slices.Contains(fs.Removed, basePath) {
		t.Error("the mounted base was removed")
	}
	if got := string(fs.Contents[claudeState]); got != state {
		t.Errorf("state file = %q, want it unchanged", got)
	}
	if got := string(fs.Contents[basePath]); got != base {
		t.Errorf("base = %q, want %q unchanged", got, base)
	}
}

func TestMaterializeOwnedStateEntriesAndBase(t *testing.T) {
	target := t.TempDir()
	settled := `{"mcpServers":{"guest":{"command":"g"}}}`
	if err := os.WriteFile(filepath.Join(target, ".claude.json"), []byte(settled), 0o600); err != nil {
		t.Fatal(err)
	}
	stateDefault := StateDefault{
		VMPath:   claudeState,
		BasePath: mainConfigBasePath(VMHomeDir, claudeState),
		Table:    claudeLauncherTable(),
		Owned:    decodeTestJSON(t, `{"s":{"command":"x"}}`),
	}
	cf := &ConfigFiles{StateDefaults: []StateDefault{stateDefault}}
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	content, err := os.ReadFile(filepath.Join(target, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	servers := claudeServers(t, content)
	if servers["s"] == nil || servers["guest"] == nil {
		t.Errorf("servers = %v, want the owned and foreign servers", servers)
	}
	baseFile := filepath.Join(target, ".local/state/agents-sandbox/config-base/.claude.json")
	baseInfo, err := os.Stat(baseFile)
	if err != nil || baseInfo.Mode().Perm() != 0o600 {
		t.Errorf("base file = %v, %v; want it recorded private", baseInfo, err)
	}
	// A second materialization with the same entries leaves state and base alone.
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize settled: %v", err)
	}
	stateDefault.Owned = nil
	cf.StateDefaults = []StateDefault{stateDefault}
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize empty: %v", err)
	}
	content, err = os.ReadFile(filepath.Join(target, ".claude.json"))
	if err != nil {
		t.Fatal(err)
	}
	servers = claudeServers(t, content)
	if _, dropped := servers["s"]; dropped {
		t.Errorf("servers = %v, want the dropped owned server removed", servers)
	}
	if _, kept := servers["guest"]; !kept {
		t.Errorf("servers = %v, want the foreign server kept", servers)
	}
	if _, err := os.Stat(baseFile); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("base file stat = %v, want the empty launcher's base removed", err)
	}
}

func TestMaterializeStateDefaultLeavesAnInvalidStateFileAlone(t *testing.T) {
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, ".claude.json"), []byte(`{not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	content, _ := os.ReadFile(filepath.Join(target, ".claude.json"))
	if string(content) != `{not json` {
		t.Errorf("state file = %s, want it untouched", content)
	}
}

// TestMaterializeLeavesAStateFileInBindMountUntouched pins the lexical half of
// the mount skip: Materialize has no VM resolution, so a state file at or
// beneath a configured bind mount is left alone, as the main config is, while
// a later default outside the mount still applies.
func TestMaterializeLeavesAStateFileInBindMountUntouched(t *testing.T) {
	target := t.TempDir()
	const (
		mountedState = "/home/dev/.mounted/state.json"
		otherState   = "/home/dev/.other.json"
	)
	cf := &ConfigFiles{
		StateDefaults: []StateDefault{
			{VMPath: mountedState, Keys: workspaceTrust()},
			{VMPath: otherState, Keys: map[string]any{"x": true}},
		},
		BindMounts: mounts.Mounts{filepath.Dir(mountedState): {}},
	}
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".mounted/state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("state file stat = %v, want the mounted state file left untouched", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".other.json")); err != nil {
		t.Errorf("a later state default was skipped after a mounted one: %v", err)
	}
}

// TestRecordOwnedBaseRemovesAnUnreadableBase pins that a base that cannot be
// read still gets removed when the launcher owns no entries any more.
func TestRecordOwnedBaseRemovesAnUnreadableBase(t *testing.T) {
	basePath := mainConfigBasePath(VMHomeDir, claudeState)
	store := newMemoryMainConfigStore(map[string][]byte{
		basePath: []byte(`{"mcpServers":{"s":{"command":"x"}}}`),
	})
	baseReadable := false
	def := StateDefault{VMPath: claudeState, BasePath: basePath, Table: claudeLauncherTable()}
	if err := recordOwnedBase(store, def, nil, baseReadable); err != nil {
		t.Fatalf("recordOwnedBase: %v", err)
	}
	if _, present := store.files[basePath]; present {
		t.Error("an unreadable base stayed in place; want it removed when the launcher owns no entries")
	}
}

// TestMaterializeReportsAnUnwritableBase pins that an owned table whose base
// cannot be written fails the run instead of leaving the record stale.
func TestMaterializeReportsAnUnwritableBase(t *testing.T) {
	target := t.TempDir()
	blocker := filepath.Join(target, ".local")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cf := &ConfigFiles{StateDefaults: []StateDefault{{
		VMPath:   claudeState,
		BasePath: mainConfigBasePath(VMHomeDir, claudeState),
		Table:    claudeLauncherTable(),
		Owned:    decodeTestJSON(t, `{"s":{"command":"x"}}`),
	}}}
	if err := Materialize(cf, VMHomeDir, target); err == nil {
		t.Error("Materialize = nil error, want the unwritable base reported")
	}
}

func TestProvisionAppliesEveryStateDefault(t *testing.T) {
	other := "/home/dev/.other.json"
	cf := &ConfigFiles{StateDefaults: []StateDefault{
		{VMPath: claudeState, Keys: workspaceTrust()},
		{VMPath: other, Keys: map[string]any{"x": true}},
	}}
	fs := newProvisionTestFS(
		map[string][]byte{claudeState: []byte(`{"projects":{"/workspace":{"hasTrustDialogAccepted":true}}}`)},
	)
	var exec []string
	if _, err := Provision(
		context.Background(),
		&msbtest.MockSandbox{FSValue_: fs, ExecCalls: &exec},
		cf,
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if fs.Writes[other+stateTempSuffix] == nil {
		t.Error("a later state default was skipped after a settled one")
	}
	wantChown := guest.HelperPath + " chown --recursive dev:dev /home /home/dev /home/dev/.other.json"
	if !slices.Contains(exec, wantChown) {
		t.Errorf("exec = %v, want %q", exec, wantChown)
	}
}

func TestProvisionReportsStateDefaultFailures(t *testing.T) {
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	chmodErr := errors.New("chmod boom")
	cases := map[string]struct {
		fs        msb.SandboxFS
		failVerb  string
		execErr   error
		wantErr   error
		wantChown string
	}{
		"mkdir": {
			fs:        pathFailingFS{TestFS: newProvisionTestFS(nil), failPath: "/home/dev"},
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home",
		},
		"write": {
			fs:        writeFailingFS{TestFS: newProvisionTestFS(nil), failPath: claudeState + stateTempSuffix},
			wantErr:   errWriteBoom,
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home /home/dev",
		},
		"chmod": {
			fs:        newProvisionTestFS(nil),
			failVerb:  "chmod",
			execErr:   chmodErr,
			wantErr:   chmodErr,
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home /home/dev",
		},
	}
	for name, tc := range cases {
		var exec []string
		mock := &msbtest.MockSandbox{FSValue_: tc.fs, ExecCalls: &exec}
		var sb msb.SandboxExecutor = mock
		if tc.failVerb != "" {
			mock.FSValue_ = newProvisionTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
			sb = &failingExecSandbox{MockSandbox: mock, verb: tc.failVerb, err: tc.execErr}
		}
		_, err := Provision(context.Background(), sb, cf, testLogger(t))
		if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
			t.Errorf("%s: Provision = %v, want the wrapped failure", name, err)
		}
		if !slices.Contains(exec, tc.wantChown) {
			t.Errorf("%s: exec = %v, want %q for what was made before the failure", name, exec, tc.wantChown)
		}
	}
}

func TestMaterializeLeavesASettledStateFile(t *testing.T) {
	target := t.TempDir()
	settled := `{"projects":{"/workspace":{"hasTrustDialogAccepted":true}}}`
	if err := os.WriteFile(filepath.Join(target, ".claude.json"), []byte(settled), 0o644); err != nil {
		t.Fatal(err)
	}
	cf := &ConfigFiles{StateDefaults: []StateDefault{
		{VMPath: claudeState, Keys: workspaceTrust()},
		{VMPath: "/home/dev/.other.json", Keys: map[string]any{"x": true}},
	}}

	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	if content, _ := os.ReadFile(filepath.Join(target, ".claude.json")); string(content) != settled {
		t.Errorf("state file = %s, want it untouched", content)
	}
	if _, err := os.Stat(filepath.Join(target, ".other.json")); err != nil {
		t.Errorf("a later state default was skipped after a settled one: %v", err)
	}
}

func TestMaterializeReportsStateDefaultFailures(t *testing.T) {
	cases := map[string]struct {
		vmPath, target string
	}{
		"outside the home": {"/etc/state.json", t.TempDir()},
	}
	for name, tc := range cases {
		cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: tc.vmPath, Keys: workspaceTrust()}}}
		if err := Materialize(cf, VMHomeDir, tc.target); err == nil || errors.Unwrap(err) == nil {
			t.Errorf("%s: Materialize = %v, want the wrapped failure", name, err)
		}
	}
}

// failingStateFS fails Exists or Read for claudeState only.
type failingStateFS struct {
	*msbtest.TestFS

	existsErr, readErr error
}

func (f failingStateFS) Exists(ctx context.Context, path string) (bool, error) {
	if f.existsErr != nil && path == claudeState {
		return false, f.existsErr
	}
	return f.TestFS.Exists(ctx, path)
}

func (f failingStateFS) Read(ctx context.Context, path string) ([]byte, error) {
	if f.readErr != nil && path == claudeState {
		return nil, f.readErr
	}
	return f.TestFS.Read(ctx, path)
}

// TestProvisionNeverReplacesAStateFileItCannotRead: a state file holds the
// agent's login and history, so a failed read must not look like a missing file.
func TestProvisionNeverReplacesAStateFileItCannotRead(t *testing.T) {
	other := "/home/dev/.other.json"
	cf := &ConfigFiles{StateDefaults: []StateDefault{
		{VMPath: claudeState, Keys: workspaceTrust()},
		{VMPath: other, Keys: map[string]any{"x": true}},
	}}
	for name, fs := range map[string]failingStateFS{
		"read":   {TestFS: newProvisionTestFS(map[string][]byte{claudeState: []byte(`{"oauthAccount":{}}`)}), readErr: errors.New("stream boom")},
		"exists": {TestFS: newProvisionTestFS(nil), existsErr: errors.New("exists boom")},
	} {
		ui := testLogger(t)
		if _, err := Provision(
			context.Background(),
			&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
			cf,
			ui,
		); err != nil {
			t.Fatalf("%s: Provision: %v", name, err)
		}
		if _, written := fs.Writes[claudeState+stateTempSuffix]; written {
			t.Errorf("%s: writes = %v, want the unreadable state file left alone", name, fs.Writes)
		}
		if fs.Writes[other+stateTempSuffix] == nil {
			t.Errorf("%s: a later state default was skipped after an unreadable one", name)
		}
		if !slices.ContainsFunc(ui.WarnCalls, func(warning string) bool {
			return strings.Contains(warning, claudeState) && strings.Contains(warning, "cannot be read")
		}) {
			t.Errorf("%s: warnings = %v, want the unreadable state named", name, ui.WarnCalls)
		}
	}
}

func TestProvisionRemovesTheTemporaryStateFileOnAFailedRename(t *testing.T) {
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	fs := newProvisionTestFS(nil)
	fs.RenameErr = errors.New("mv failed")
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}
	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err == nil || !strings.Contains(err.Error(), "mv failed") {
		t.Errorf("Provision = %v, want the rename failure", err)
	}
	if !slices.Contains(fs.Removed, claudeState+stateTempSuffix) {
		t.Errorf("removed = %v, want the temporary file cleaned up", fs.Removed)
	}
}

func TestMaterializeNeverReplacesAStateFileItCannotRead(t *testing.T) {
	target := t.TempDir()
	if err := os.Mkdir(filepath.Join(target, ".claude.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	cf := &ConfigFiles{StateDefaults: []StateDefault{
		{VMPath: claudeState, Keys: workspaceTrust()},
		{VMPath: "/home/dev/.other.json", Keys: map[string]any{"x": true}},
	}}
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Errorf("Materialize = %v, want the unreadable state file skipped", err)
	}
	if _, err := os.Stat(filepath.Join(target, ".other.json")); err != nil {
		t.Errorf("a later state default was skipped after an unreadable one: %v", err)
	}
}

func TestMaterializeMergesIntoAnExistingStateFile(t *testing.T) {
	target := t.TempDir()
	if err := os.WriteFile(
		filepath.Join(target, ".claude.json"),
		[]byte(`{"oauthAccount":{"email":"a@b"}}`),
		0o600,
	); err != nil {
		t.Fatal(err)
	}
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	if err := Materialize(cf, VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}
	content, _ := os.ReadFile(filepath.Join(target, ".claude.json"))
	if !strings.Contains(string(content), "a@b") || !strings.Contains(string(content), "hasTrustDialogAccepted") {
		t.Errorf("state file = %s, want the trust merged beside the account", content)
	}
}

func TestProvisionReportsRenameFailures(t *testing.T) {
	cf := &ConfigFiles{StateDefaults: []StateDefault{{VMPath: claudeState, Keys: workspaceTrust()}}}
	chmodFailing := &msbtest.MockSandbox{
		FSValue_: newProvisionTestFS(nil),
		ExecOut: map[string]msb.ShellResult{
			guest.HelperPath + " chmod 0600 " + claudeState + stateTempSuffix: msbtest.NewTestResult(
				false, 1, "", "chmod failed", nil,
			),
		},
	}
	renameErr := errors.New("rename boom")
	renameFailingFS := newProvisionTestFS(nil)
	renameFailingFS.RenameErr = renameErr
	renameFailing := &msbtest.MockSandbox{FSValue_: renameFailingFS, ShellCalls: &[]string{}}
	for name, tc := range map[string]struct {
		sb      msb.SandboxExecutor
		wantErr error
	}{
		"chmod":  {sb: chmodFailing},
		"rename": {sb: renameFailing, wantErr: renameErr},
	} {
		_, err := Provision(context.Background(), tc.sb, cf, testLogger(t))
		if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
			t.Errorf("%s: Provision = %v, want the failure wrapped", name, err)
		}
	}
}
