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
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

const claudeState = "/home/dev/.claude.json"

func workspaceTrust() map[string]any {
	return map[string]any{"projects": map[string]any{"/workspace": map[string]any{"hasTrustDialogAccepted": true}}}
}

func TestMergeStateDefaults(t *testing.T) {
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
		"a non-table projects is replaced":    {`{"projects":"x"}`, true, true},
		"an undecodable file is left alone":   {`{not json`, false, false},
		"a non-object document is left alone": {`[1,2]`, false, false},
		"a null document is left alone":       {`null`, false, false},
		"a one-byte document is left alone":   {`7`, false, false},
	}
	for name, tc := range cases {
		merged, changed, ok := mergeStateDefaults([]byte(tc.content), workspaceTrust())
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
	plain, _ := agent.Lookup("codex")
	if got := stateDefaultsFor(plain, "/home/dev"); len(got) != 0 {
		t.Errorf("stateDefaultsFor(codex) = %+v, want none", got)
	}
}

// TestMergeStateDefaultsKeepsStoredEnvKeyAnswers: claude-code's answer about
// the env key sits in customApiKeyResponses, and the launcher's approval is
// declared as a whole value that fills a missing key only: whatever claude-code
// recorded there — a rejection, an approval of another key, or an empty table —
// is kept byte-for-byte through the merge, and only a file without the object
// gains the pre-approval. The trust default fills its missing key regardless.
func TestMergeStateDefaultsKeepsStoredEnvKeyAnswers(t *testing.T) {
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
		// The answer is kept byte-for-byte: with the trust already accepted
		// nothing is missing, so the merge changes nothing and rewrites no file.
		"a stored rejection of the placeholder is left alone": {
			`{"customApiKeyResponses":{"rejected":["${ANTHROPIC_API_KEY}"]},` + acceptedTrust + `}`,
			false,
			nil,
		},
		"a stored approval of another key is left alone": {
			`{"customApiKeyResponses":{"approved":["` + answeredElsewhere + `"]},` + acceptedTrust + `}`,
			false,
			nil,
		},
		"an empty object is left alone": {
			`{"customApiKeyResponses":{},` + acceptedTrust + `}`,
			false,
			nil,
		},
	}
	for name, tc := range cases {
		merged, changed, ok := mergeStateDefaults([]byte(tc.content), defaults[0].Keys)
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
// file holds both the accepted trust and the key answer it recorded; provisioning
// must leave exactly that file on disk, byte-for-byte.
func TestProvisionNeverRewritesAStoredEnvKeyAnswer(t *testing.T) {
	a, _ := agent.Lookup("claude-code")
	stateDefaults := stateDefaultsFor(a, "/home/dev")
	settled := []byte(`{"customApiKeyResponses":{"rejected":["${ANTHROPIC_API_KEY}"]},` +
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
	writeErr, chmodErr := errors.New("write boom"), errors.New("chmod boom")
	writeFailing := newProvisionTestFS(nil)
	writeFailing.WriteErr = writeErr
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
			fs:        writeFailing,
			wantErr:   writeErr,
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
		if _, err := Provision(
			context.Background(),
			&msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}},
			cf,
			testLogger(t),
		); err != nil {
			t.Fatalf("%s: Provision: %v", name, err)
		}
		if _, written := fs.Writes[claudeState+stateTempSuffix]; written {
			t.Errorf("%s: writes = %v, want the unreadable state file left alone", name, fs.Writes)
		}
		if fs.Writes[other+stateTempSuffix] == nil {
			t.Errorf("%s: a later state default was skipped after an unreadable one", name)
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
	renameFailingFS := newProvisionTestFS(nil)
	renameFailingFS.RenameErr = errors.New("rename boom")
	renameFailing := &msbtest.MockSandbox{FSValue_: renameFailingFS, ShellCalls: &[]string{}}
	for name, sb := range map[string]msb.SandboxExecutor{"chmod": chmodFailing, "rename": renameFailing} {
		if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err == nil {
			t.Errorf("%s: a failed rename was not reported", name)
		}
	}
}
