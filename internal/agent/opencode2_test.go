package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
)

func TestOpencode2LookupAndName(t *testing.T) {
	a, ok := agent.Lookup("opencode2")
	if !ok {
		t.Fatal("Lookup(\"opencode2\") returned not-ok")
	}
	if a.Name() != "opencode2" {
		t.Errorf("Name() = %q, want opencode2", a.Name())
	}
	found := false
	for _, n := range agent.Names() {
		if n == "opencode2" {
			found = true
		}
	}
	if !found {
		t.Errorf("Names() = %v, want to include opencode2", agent.Names())
	}
}

func TestOpencode2Version(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	provider, ok := agent.AsVersionProvider(a)
	if !ok {
		t.Fatal("opencode2 should implement VersionProvider")
	}
	if got := provider.VersionCmd(); got != "opencode2 --version" {
		t.Errorf("VersionCmd = %q, want opencode2 --version", got)
	}
	// The real output is "opencode vX.Y.Z"; the parser takes the first semver, so
	// it must skip the leading product name and the v prefix.
	got, err := provider.ParseVersion("opencode v2.2.1\n")
	if err != nil || got != "2.2.1" {
		t.Errorf("ParseVersion = %q, %v, want 2.2.1", got, err)
	}
}

func TestOpencode2ConfigDirName(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	if a.ConfigDirName() != "opencode2" {
		t.Errorf("ConfigDirName = %q, want opencode2 (v2 has its own config namespace)", a.ConfigDirName())
	}
}

func TestOpencode2ConfigDirAliases(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	al, ok := agent.AsConfigDirAliaser(a)
	if !ok {
		t.Fatal("opencode2 should declare config dir aliases")
	}
	if got := al.ConfigDirAliases(); !slices.Equal(got, []string{"opencode"}) {
		t.Errorf("ConfigDirAliases = %v, want [opencode]", got)
	}
}

func TestOpencode2WorktreeCreatesDetachedHead(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	reporter, ok := agent.AsDetachedWorktreeReporter(a)
	if !ok {
		t.Fatal("opencode2 should implement DetachedWorktreeReporter")
	}
	if !reporter.WorktreeCreatesDetachedHead() {
		t.Error("WorktreeCreatesDetachedHead = false, want true (v2 leaves a detached HEAD)")
	}
}

func TestOpencode2ImageSpec(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	spec := a.ImageSpec()
	if spec.VersionArg != "OPENCODE2_VERSION" {
		t.Errorf("VersionArg = %q, want OPENCODE2_VERSION", spec.VersionArg)
	}
	if _, ok := spec.AgentEnv["OPENCODE_DISABLE_AUTOUPDATE"]; !ok {
		t.Errorf("AgentEnv = %v, want OPENCODE_DISABLE_AUTOUPDATE key", spec.AgentEnv)
	}
	// v2's serve enforces basic auth on /api/* (auto-generating a password when
	// unset), so the daemon, the health probe, and the in-VM client must share a
	// fixed credential.
	if got := spec.AgentEnv["OPENCODE_SERVER_PASSWORD"]; got != "opencode" {
		t.Errorf("AgentEnv[OPENCODE_SERVER_PASSWORD] = %q, want opencode", got)
	}
	wantInstall := `curl -fsSL https://opencode.ai/v2/install | bash -s -- --version "$OPENCODE2_VERSION" && cp /root/.opencode/bin/opencode /opt/agents-sandbox/bin/opencode2 && ln -s opencode2 /opt/agents-sandbox/bin/opencode`
	if spec.InstallCommand != wantInstall {
		t.Errorf("InstallCommand = %q, want %q", spec.InstallCommand, wantInstall)
	}
	if spec.RequiresNode {
		t.Error("RequiresNode = true, want false (opencode2 ships a native binary)")
	}
}

func TestOpencode2AttachCommand(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	runner, ok := agent.AsAttachRunner(a)
	if !ok {
		t.Fatal("opencode2 should implement AttachRunner")
	}
	got := runner.AttachCommand("/workspace", []string{"--print-logs"})
	want := "opencode2 --server http://127.0.0.1:4096 '/workspace' '--print-logs'"
	if got != want {
		t.Errorf("AttachCommand = %q, want %q", got, want)
	}
}

func TestOpencode2AttachCommandQuotesTarget(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	runner, _ := agent.AsAttachRunner(a)
	got := runner.AttachCommand("/workspace/my notes", nil)
	want := "opencode2 --server http://127.0.0.1:4096 '/workspace/my notes'"
	if got != want {
		t.Errorf("AttachCommand = %q, want %q", got, want)
	}
}

func TestOpencode2DaemonCommand(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	daemon := mustDaemon(t, a)
	local := daemon.DaemonCommand(false)
	if local.Binary != "opencode2" || !slices.Contains(local.Args, "serve") {
		t.Errorf("local DaemonCommand = %+v, want opencode2 serve", local)
	}
	if !slices.Contains(local.Args, "--hostname") || !slices.Contains(local.Args, "127.0.0.1") {
		t.Errorf("local DaemonCommand = %+v, want --hostname 127.0.0.1", local)
	}
	if !slices.Contains(local.Args, "--port") || !slices.Contains(local.Args, "4096") {
		t.Errorf("local DaemonCommand = %+v, want --port 4096", local)
	}
	serve := daemon.DaemonCommand(true)
	if !slices.Contains(serve.Args, "0.0.0.0") {
		t.Errorf("serve DaemonCommand = %+v, want hostname 0.0.0.0", serve)
	}
}

func TestOpencode2DaemonHealthRequest(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	daemon := mustDaemon(t, a)
	got := daemon.DaemonHealthRequest()
	want := guest.HTTPRequest{
		Method: http.MethodGet,
		URL:    "http://127.0.0.1:4096/api/info",
		Header: http.Header{
			"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
		},
		Timeout:      2 * time.Second,
		FailOnStatus: false,
		Body:         nil,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("DaemonHealthRequest() = %+v, want %+v (-want +got):\n%s", got, want, diff)
	}
	if hint := daemon.DaemonAuthHint(); !strings.Contains(hint, `user "opencode"`) ||
		!strings.Contains(hint, `password "opencode"`) {
		t.Errorf("DaemonAuthHint = %q, want the baked opencode:opencode credential", hint)
	}
}

func TestOpencode2DirectoryLoadRequest(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	loader, ok := agent.AsDirectoryLoader(a)
	if !ok {
		t.Fatal("opencode2 should implement DirectoryLoader")
	}
	got := loader.DirectoryLoadRequest("/workspace/a b")
	want := guest.HTTPRequest{
		Method: http.MethodGet,
		URL:    "http://127.0.0.1:4096/api/plugin?location%5Bdirectory%5D=%2Fworkspace%2Fa+b",
		Header: http.Header{
			"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
		},
		Timeout:      5 * time.Second,
		FailOnStatus: false,
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("DirectoryLoadRequest() = %+v, want %+v (-want +got):\n%s", got, want, diff)
	}
}

func TestOpencode2DaemonHealthParse(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	daemon := mustDaemon(t, a)
	// v2's health endpoint is /api/info, which returns ServerInfo (no healthy
	// field); a decoded response carrying a version means the server is ready.
	ok, err := daemon.DaemonHealthParse(
		`{"version":"2.0.32","pid":1,"urls":["http://127.0.0.1:4096"],"paths":{"tmp":"/tmp"}}`,
	)
	if err != nil || !ok {
		t.Errorf("DaemonHealthParse(server info) = %v, %v, want true, nil", ok, err)
	}
	notOK, err := daemon.DaemonHealthParse(`{"error":{"name":"UnauthorizedError"}}`)
	if err != nil || notOK {
		t.Errorf("DaemonHealthParse(error body) = %v, %v, want false, nil", notOK, err)
	}
	parsed, err := daemon.DaemonHealthParse("not json")
	if parsed {
		t.Error("DaemonHealthParse(invalid) ok = true, want false")
	}
	if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
		t.Errorf("DaemonHealthParse(invalid) error = %v, want *json.SyntaxError", err)
	}
}

func TestOpencode2WorktreeRequests(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	worktree := mustWorktree(t, a)
	basicAuth := http.Header{
		"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
	}
	resolve := worktree.WorktreeResolveRequest("/workspace/a b")
	wantResolve := guest.HTTPRequest{
		Method:  http.MethodGet,
		URL:     "http://127.0.0.1:4096/api/location?location%5Bdirectory%5D=%2Fworkspace%2Fa+b",
		Header:  basicAuth,
		Timeout: 30 * time.Second,
		Include: true,
	}
	if diff := cmp.Diff(wantResolve, resolve); diff != "" {
		t.Errorf("WorktreeResolveRequest() = %+v, want %+v (-want +got):\n%s", resolve, wantResolve, diff)
	}

	list := worktree.WorktreeListRequest(agent.WorktreeProject{ID: "abc"})
	wantList := guest.HTTPRequest{
		Method:  http.MethodGet,
		URL:     "http://127.0.0.1:4096/api/worktree?projectID=abc",
		Header:  basicAuth,
		Timeout: 30 * time.Second,
		Include: true,
	}
	if diff := cmp.Diff(wantList, list); diff != "" {
		t.Errorf("WorktreeListRequest() = %+v, want %+v (-want +got):\n%s", list, wantList, diff)
	}

	create := worktree.WorktreeCreateRequest(
		agent.WorktreeSpec{Name: "feature-x"}, agent.WorktreeProject{ID: "abc"},
	)
	wantCreate := guest.HTTPRequest{
		Method: http.MethodPost,
		URL:    "http://127.0.0.1:4096/api/worktree",
		Header: http.Header{
			"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
			"Content-Type":  {"application/json"},
		},
		Body:    []byte(`{"projectID":"abc","name":"feature-x"}`),
		Timeout: 30 * time.Second,
		Include: true,
	}
	if diff := cmp.Diff(wantCreate, create); diff != "" {
		t.Errorf("WorktreeCreateRequest() = %+v, want %+v (-want +got):\n%s", create, wantCreate, diff)
	}

	createWithBase := worktree.WorktreeCreateRequest(
		agent.WorktreeSpec{Name: "feature-x", Base: "main"}, agent.WorktreeProject{ID: "abc"},
	)
	if got, want := string(createWithBase.Body), `{"projectID":"abc","name":"feature-x","branch":"main"}`; got != want {
		t.Errorf("WorktreeCreateRequest(with base) body = %q, want %q", got, want)
	}
	if createWithBase.Method != http.MethodPost || createWithBase.URL != wantCreate.URL ||
		createWithBase.Timeout != 30*time.Second || createWithBase.FailOnStatus || !createWithBase.Include {
		t.Errorf(
			"WorktreeCreateRequest(with base) = %+v, want POST %s with 30s and the complete response",
			createWithBase,
			wantCreate.URL,
		)
	}
}

// TestParseOpencode2WorktreeProject pins the fail-closed resolution: an empty or
// missing id would send an invalid projectID, and an empty canonical would
// filter the list against "" and keep the main checkout.
func TestParseOpencode2WorktreeProject(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	worktree := mustWorktree(t, a)
	cases := []struct {
		name string
		in   string
		want agent.WorktreeProject
		ok   bool
	}{
		{
			name: "valid",
			in:   `{"project":{"id":"abc","canonical":"/repo"}}`,
			want: agent.WorktreeProject{ID: "abc", Canonical: "/repo"},
			ok:   true,
		},
		{name: "empty id", in: `{"project":{"id":"","canonical":"/repo"}}`, ok: false},
		{name: "empty canonical", in: `{"project":{"id":"abc","canonical":""}}`, ok: false},
		{name: "missing project", in: `{}`, ok: false},
		{name: "invalid json", in: `not json`, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := worktree.WorktreeParseProject(tc.in)
			if ok != tc.ok || got != tc.want {
				t.Errorf("WorktreeParseProject(%q) = %+v, %v; want %+v, %v", tc.in, got, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestParseOpencode2WorktreeList pins the strict list parser: the canonical root
// is dropped, and a non-array payload or an entry without a non-empty string
// directory fails the whole list rather than being silently ignored.
func TestParseOpencode2WorktreeList(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	worktree := mustWorktree(t, a)
	project := agent.WorktreeProject{ID: "abc", Canonical: "/repo"}
	cases := []struct {
		name string
		in   string
		want []string
		ok   bool
	}{
		{
			name: "drops canonical",
			in:   `[{"directory":"/repo"},{"directory":"/wt/feat-x"}]`,
			want: []string{"/wt/feat-x"},
			ok:   true,
		},
		{
			name: "server-suffixed survives",
			in:   `[{"directory":"/repo"},{"directory":"/wt/feat-x-2"}]`,
			want: []string{"/wt/feat-x-2"},
			ok:   true,
		},
		{name: "canonical only", in: `[{"directory":"/repo"}]`, want: []string{}, ok: true},
		{name: "empty array", in: `[]`, want: []string{}, ok: true},
		{name: "non-array object", in: `{"directory":"/repo"}`, ok: false},
		{name: "null", in: `null`, ok: false},
		{name: "renamed field", in: `[{"directory":"/repo"},{"path":"/wt/feat-x"}]`, ok: false},
		{name: "string entry", in: `["/wt/feat-x"]`, ok: false},
		{name: "missing directory", in: `[{}]`, ok: false},
		{name: "null directory", in: `[{"directory":null}]`, ok: false},
		{name: "array entry", in: `[["/wt/feat-x"]]`, ok: false},
		{name: "stringified object", in: `["{\"directory\":\"/wt/feat-x\"}"]`, ok: false},
		{name: "blank directory", in: `[{"directory":""}]`, ok: false},
		{name: "numeric directory", in: `[{"directory":123}]`, ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := worktree.WorktreeParseList(tc.in, project)
			if ok != tc.ok || cmp.Diff(tc.want, got) != "" {
				t.Errorf(
					"WorktreeParseList(%q) = %v, %v; want %v, %v (-want +got):\n%s",
					tc.in,
					got,
					ok,
					tc.want,
					tc.ok,
					cmp.Diff(tc.want, got),
				)
			}
		})
	}
}

// TestOpencode2WorktreeParseError pins the daemon's error shapes: WorktreeError
// nests its message, every other error carries it at the top.
func TestOpencode2WorktreeParseError(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	worktree := mustWorktree(t, a)
	for _, tc := range []struct {
		name, body, want string
	}{
		{
			name: "worktree error",
			body: `{"_tag":"WorktreeError","name":"WorktreeError","data":{"message":"fatal: invalid reference: HEAD","forceRequired":false}}`,
			want: "fatal: invalid reference: HEAD",
		},
		{
			name: "project not found",
			body: `{"_tag":"ProjectNotFoundError","projectID":"abc","message":"Project not found: abc"}`,
			want: "Project not found: abc",
		},
		{name: "other data", body: `{"message":"refused","data":"detail"}`, want: "refused"},
		{name: "no message", body: `{"_tag":"Other"}`},
		{name: "not JSON", body: `oops`},
		{name: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := worktree.WorktreeParseError(tc.body); got != tc.want {
				t.Errorf("WorktreeParseError = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestOpencode2WorktreeParseDir(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	worktree := mustWorktree(t, a)
	dir, ok := worktree.WorktreeParseDir(`{"directory":"/home/dev/ws","strategy":"git_worktree"}`)
	if !ok || dir != "/home/dev/ws" {
		t.Errorf("WorktreeParseDir = %q, %v, want /home/dev/ws, true", dir, ok)
	}
	if _, ok := worktree.WorktreeParseDir("not json"); ok {
		t.Error("WorktreeParseDir(invalid) should return not-ok")
	}
	if _, ok := worktree.WorktreeParseDir(`{"directory":""}`); ok {
		t.Error("WorktreeParseDir(empty) should return not-ok")
	}
}

func TestOpencode2LatestVersionCancelledCtx(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("opencode2 should implement UpgradeChecker")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := checker.LatestVersion(ctx); err == nil {
		t.Error("LatestVersion with cancelled ctx should error")
	}
}

func TestOpencode2AcceptsVersionRejectsPreGABeta(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	acceptor, ok := a.(agent.VersionAcceptor)
	if !ok {
		t.Fatal("opencode2 must implement agent.VersionAcceptor for cached pre-GA versions")
	}
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{version: "2.2.6", want: true},
		{version: "v2.2.6", want: true},
		{version: "0.0.0-beta-18866", want: false},
		{version: "v0.0.0-beta-5", want: false},
		{version: "1.19.6", want: true},
		{version: "", want: true},
	} {
		if got := acceptor.AcceptsVersion(tc.version); got != tc.want {
			t.Errorf("AcceptsVersion(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}

func TestOpencode2NewerThanUsesPlainSemver(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("opencode2 should implement UpgradeChecker")
	}
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{name: "newer release", a: "2.2.7", b: "2.2.6", want: true},
		{name: "older release", a: "2.2.6", b: "2.2.7", want: false},
		{name: "GA newer than beta", a: "2.2.6", b: "0.0.0-beta-18866", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := checker.NewerThan(tc.a, tc.b)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("NewerThan(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestOpencode2NewerThanInvalidVersion(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	checker := mustChecker(t, a)
	if _, err := checker.NewerThan("not-a-version", "0.0.0-beta-18866"); err == nil {
		t.Error("NewerThan(invalid latest) should error")
	}
	if _, err := checker.NewerThan("2.2.6", "not-a-version"); err == nil {
		t.Error("NewerThan(invalid current) should error")
	}
}

func TestOpencode2ConfigMerger(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	merger, ok := agent.AsConfigMerger(a)
	if !ok {
		t.Fatal("opencode2 should implement ConfigMerger")
	}
	if merger.SnippetPattern() != "opencode*.json*" {
		t.Errorf("SnippetPattern = %q", merger.SnippetPattern())
	}
	if merger.VMConfigPath("/home/user") != filepath.Join("/home/user", ".config", "opencode", "opencode.jsonc") {
		t.Errorf("VMConfigPath = %q", merger.VMConfigPath("/home/user"))
	}
}

func TestOpencode2ConfigFileNames(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	merger, ok := agent.AsConfigMerger(a)
	if !ok {
		t.Fatal("opencode2 should implement ConfigMerger")
	}
	names := merger.ConfigFileNames()
	want := []string{
		"config.json",
		"opencode.json",
		"opencode.jsonc",
		"opencode.json5",
		"opencode.yaml",
		"opencode.yml",
	}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("ConfigFileNames = %v, want %v (-want +got):\n%s", names, want, diff)
	}
}

func TestOpencode2ProvisionRules(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	provisioner, ok := agent.AsProvisioner(a)
	if !ok {
		t.Fatal("opencode2 should implement Provisioner")
	}
	rules := provisioner.ProvisionRules()
	if len(rules) == 0 {
		t.Fatal("ProvisionRules must not be empty")
	}
	found := false
	for _, r := range rules {
		if r.Dir == ".config/opencode" {
			found = true
		}
	}
	if !found {
		t.Errorf("ProvisionRules missing .config/opencode: %+v", rules)
	}
}

// TestOpencode2HostOnlyConfigFiles pins the config-file family member whose
// host copy stays on the host: the v1 config.json, which the unit no longer
// reads, so the seed's secret screen reads it beside the unit's files while no
// transfer copies, imports, or reports it.
func TestOpencode2HostOnlyConfigFiles(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	screened, ok := agent.AsHostOnlyConfigFilesProvider(a)
	if !ok {
		t.Fatal("opencode2 should implement HostOnlyConfigFilesProvider")
	}
	names := screened.HostOnlyConfigFiles()
	want := []string{"config.json"}
	if diff := cmp.Diff(want, names); diff != "" {
		t.Errorf("HostOnlyConfigFiles = %v, want %v (-want +got):\n%s", names, want, diff)
	}
}

// TestOpencode2ProvisionRuleKeepsConfigJSONOutOfTheVM pins the rule that keeps
// a host config.json out of the VM: opencode2 (v2.2.5-checked schema and the
// v2.6.6 behavior record in the config-transfer spec) does not read it, so it
// must never be selected, while the unit's files are.
func TestOpencode2ProvisionRuleKeepsConfigJSONOutOfTheVM(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	provisioner, ok := agent.AsProvisioner(a)
	if !ok {
		t.Fatal("opencode2 should implement Provisioner")
	}
	rule := provisioner.ProvisionRules()[0]
	for _, name := range []string{"opencode.json", "opencode.jsonc"} {
		if !agent.SelectProvisionRule(rule, name, false) {
			t.Errorf("config unit file %s is not provisioned by %+v", name, rule)
		}
	}
	for _, name := range []string{"config.json", "node_modules/dep.js"} {
		if agent.SelectProvisionRule(rule, name, false) {
			t.Errorf("%s must not be provisioned by %+v", name, rule)
		}
	}
}

func TestOpencode2EventStream(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	provider, ok := agent.AsEventStreamProvider(a)
	if !ok {
		t.Fatal("opencode2 should implement EventStreamProvider")
	}
	got := provider.EventStream()
	if got.Parse == nil {
		t.Fatal("EventStream().Parse is nil")
	}
	got.Parse = nil
	if got.SessionList == nil {
		t.Fatal("EventStream().SessionList is nil")
	}
	basicAuth := http.Header{
		"Authorization": {"Basic b3BlbmNvZGU6b3BlbmNvZGU="},
	}
	wantSessionList := guest.HTTPRequest{
		Method:       http.MethodGet,
		URL:          "http://127.0.0.1:4096/api/session",
		Header:       basicAuth,
		Timeout:      30 * time.Second,
		FailOnStatus: true,
	}
	if diff := cmp.Diff(wantSessionList, got.SessionList.Request()); diff != "" {
		t.Errorf(
			"SessionList.Request() = %+v, want %+v (-want +got):\n%s",
			got.SessionList.Request(),
			wantSessionList,
			diff,
		)
	}
	if children := got.SessionList.Parse([]byte(
		`{"data":[{"id":"ses_child","parentID":"ses_top"}]}`,
	)); len(children) != 1 || children[0].ID != "ses_child" {
		t.Errorf("SessionList.Parse() = %v, want [ses_child]", children)
	}
	got.SessionList = nil
	want := agent.EventStreamSpec{
		StreamRequest: guest.HTTPRequest{
			Method:       http.MethodGet,
			URL:          "http://127.0.0.1:4096/api/event",
			Header:       basicAuth,
			Timeout:      0,
			FailOnStatus: false,
		},
		BusyEvents:         []string{"session.execution.started", "session.step.started"},
		AwaitingInput:      []string{"permission.asked", "form.created"},
		IdleEvents:         []string{"session.execution.succeeded"},
		ErrorEvents:        []string{"session.error", "session.execution.failed"},
		SessionEvents:      []string{"session.created", "session.renamed"},
		SubtreeDoneStates:  true,
		ShellStartedEvents: []string{"session.shell.started", "shell.created"},
		ShellEndedEvents:   []string{"session.shell.ended", "shell.exited"},
		InterruptedEvents:  []string{"session.execution.interrupted"},
		Name:               "opencode2",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("EventStream() = %+v, want %+v (-want +got):\n%s", got, want, diff)
	}
}

// TestOpencode2RequestBuildersHaveNoCurlOrJq guards the boundary between the
// agent profile and the guest: every request builder produces a typed
// guest.HTTPRequest executed by the bundled helper, never a curl command string
// or a jq dependency.
func TestOpencode2RequestBuildersHaveNoCurlOrJq(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	daemon := mustDaemon(t, a)
	loader, ok := agent.AsDirectoryLoader(a)
	if !ok {
		t.Fatal("opencode2 should implement DirectoryLoader")
	}
	worktree := mustWorktree(t, a)
	provider, ok := agent.AsEventStreamProvider(a)
	if !ok {
		t.Fatal("opencode2 should implement EventStreamProvider")
	}
	eventStream := provider.EventStream()
	requests := map[string]guest.HTTPRequest{
		"health":        daemon.DaemonHealthRequest(),
		"directoryLoad": loader.DirectoryLoadRequest("/workspace/a b"),
		"resolve":       worktree.WorktreeResolveRequest("/workspace"),
		"list":          worktree.WorktreeListRequest(agent.WorktreeProject{ID: "abc"}),
		"create": worktree.WorktreeCreateRequest(
			agent.WorktreeSpec{Name: "feature-x"}, agent.WorktreeProject{ID: "abc"},
		),
		"stream":      eventStream.StreamRequest,
		"sessionList": eventStream.SessionList.Request(),
	}
	for name, req := range requests {
		fields := []string{req.Method, req.URL, string(req.Body)}
		for headerName, values := range req.Header {
			fields = append(fields, headerName)
			fields = append(fields, values...)
		}
		for _, field := range fields {
			if strings.Contains(field, "curl") || strings.Contains(field, "jq") {
				t.Errorf("%s request still contains curl or jq in %q", name, field)
			}
		}
	}
}

// TestOpencode2DirectoryLoadParse pins that only a non-empty plugin list reads
// as loaded.
func TestOpencode2DirectoryLoadParse(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	loader, ok := agent.AsDirectoryLoader(a)
	if !ok {
		t.Fatal("opencode2 should implement DirectoryLoader")
	}
	cases := []struct {
		name, stdout string
		wantLoaded   bool
		wantErr      bool
	}{
		{name: "loaded", stdout: `{"location":{},"data":[{"id":"a"}]}`, wantLoaded: true},
		{name: "loading", stdout: `{"location":{},"data":[]}`},
		{name: "error payload", stdout: `{"_tag":"UnauthorizedError"}`, wantErr: true},
		{name: "repeated data that is no list", stdout: `{"data":[{"id":"a"}],"data":"x"}`, wantErr: true},
		{name: "null data", stdout: `{"data":null}`, wantErr: true},
		{name: "empty body of an unknown route", stdout: "", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loaded, err := loader.DirectoryLoadParse(tc.stdout)
			if loaded != tc.wantLoaded || (err != nil) != tc.wantErr {
				t.Errorf("DirectoryLoadParse = %v, %v; want %v, error %v", loaded, err, tc.wantLoaded, tc.wantErr)
			}
		})
	}
}

func TestOpencode2ProvisionRulesCopySettingsButNotHostServiceState(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	provisioner, _ := agent.AsProvisioner(a)
	configRule := provisionRuleFor(t, provisioner.ProvisionRules(), ".config/opencode")

	for rel, wantSelected := range map[string]bool{
		"opencode.json":       true,
		"cli.json":            true,
		"service.json":        false,
		"plugin/service.json": true,
		"package.json":        false,
		"plugin/a.ts":         true,
		"node_modules/x":      false,
		"themes/dark.json":    true,
	} {
		if got := agent.SelectProvisionRule(configRule, rel, false); got != wantSelected {
			t.Errorf("SelectProvisionRule(%q) = %v, want %v", rel, got, wantSelected)
		}
	}
}

func TestOpencode2RetiresTheHostServiceStateItOnceCopied(t *testing.T) {
	a, _ := agent.Lookup("opencode2")
	retirer, ok := a.(agent.ProvisionRetirer)
	if !ok {
		t.Fatal("opencode2 should implement ProvisionRetirer")
	}
	want := []string{".config/opencode/service.json"}
	if got := retirer.RetiredProvisionPaths(); !slices.Equal(got, want) {
		t.Errorf("RetiredProvisionPaths = %v, want %v", got, want)
	}
}

func provisionRuleFor(t *testing.T, rules []agent.ProvisionRule, dir string) agent.ProvisionRule {
	t.Helper()
	for _, rule := range rules {
		if rule.Dir == dir {
			return rule
		}
	}
	t.Fatalf("no provision rule for %s: %+v", dir, rules)
	return agent.ProvisionRule{}
}

func mustDaemon(t *testing.T, a agent.Agent) agent.DaemonProvider {
	t.Helper()
	daemon, ok := agent.AsDaemonProvider(a)
	if !ok {
		t.Fatal("profile should implement DaemonProvider")
	}
	return daemon
}

func mustWorktree(t *testing.T, a agent.Agent) agent.WorktreeProvider {
	t.Helper()
	worktree, ok := agent.AsWorktreeProvider(a)
	if !ok {
		t.Fatal("profile should implement WorktreeProvider")
	}
	return worktree
}

func mustChecker(t *testing.T, a agent.Agent) agent.UpgradeChecker {
	t.Helper()
	checker, ok := agent.AsUpgradeChecker(a)
	if !ok {
		t.Fatal("profile should implement UpgradeChecker")
	}
	return checker
}

func TestAsHostOnlyConfigFilesProviderWithoutTheCapability(t *testing.T) {
	a, _ := agent.Lookup("codex")
	if _, ok := agent.AsHostOnlyConfigFilesProvider(a); ok {
		t.Fatal("codex has no host-only config file")
	}
}
