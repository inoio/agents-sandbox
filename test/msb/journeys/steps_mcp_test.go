package journeys

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

func TestStepLaunchMCPLoginBypassesOpenCodeAttachCommands(t *testing.T) {
	t.Parallel()
	for name, command := range map[string]string{
		opencode2AgentName: opencode2OnLoadedServer("opencode2 mcp auth 'journeys'"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := shellLoginContext(t, name, command)
			if err := StepLaunchMCPLogin().Run(c); err != nil {
				t.Fatal(err)
			}
			assertShellLoginExited(t, c)
		})
	}
}

func TestHermesMCPLoginEnablesTheSandboxBrowserShim(t *testing.T) {
	t.Parallel()
	c := shellLoginContext(t, hermesAgentName, "DISPLAY=:journeys hermes mcp login 'journeys'")
	if err := StepLaunchMCPLogin().Run(c); err != nil {
		t.Fatal(err)
	}
	assertShellLoginExited(t, c)
}

// TestStepLaunchMCPLoginRequiresMCPFacts pins that the MCP login step refuses
// a harness that declares no MCP facts, naming the adapter, instead of
// reaching for its login args.
func TestStepLaunchMCPLoginRequiresMCPFacts(t *testing.T) {
	t.Parallel()
	err := StepLaunchMCPLogin().Run(&Context{TB: t, Agent: "no-mcp", Harness: Harness{}})
	if err == nil || !strings.Contains(err.Error(), "declares no MCP facts") {
		t.Errorf("err = %v, want the missing-facts refusal", err)
	}
}

// TestStepLaunchMCPLoginRunsTheAdaptersLoginArgs pins that a harness whose MCP
// facts declare LoginArgs and no shell LoginCommand signs in through
// `agents-sandbox run`, with the adapter's args after `--`.
func TestStepLaunchMCPLoginRunsTheAdaptersLoginArgs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = run ] || exit 91\n" +
		"case \" $* \" in\n" +
		"  *\" -- mcp login journeys \"*) exit 0 ;;\n" +
		"esac\n" +
		"exit 92\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: codexAgentName, Harness: Harnesses[codexAgentName],
	}
	if err := StepLaunchMCPLogin().Run(c); err != nil {
		t.Fatal(err)
	}
	assertShellLoginExited(t, c)
}

func TestMCPConnectionCheckDrivesTheLazyHarnessInTheActiveTUI(t *testing.T) {
	t.Parallel()
	script := "printf 'ready\\n'; IFS= read -r command; [ \"$command\" = '/mcp test journeys' ]"
	ses := driver.MustStartUnderPTY(t, t.TempDir(), []string{"PATH=/usr/bin:/bin"}, "/bin/sh", "-c", script)
	if err := ses.WaitForMarker("ready", time.Second); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Agent: ohMyPiAgentName, Harness: Harnesses[ohMyPiAgentName], Session: ses}
	if err := StepCallMCPServer().Run(c); err != nil {
		t.Fatal(err)
	}
	if code, err := ses.WaitExit(time.Second); err != nil || code != 0 {
		t.Fatalf("TUI command exited %d (%v); output: %s", code, err, ses.OutputTail())
	}
	if c.Session != ses || len(c.Clients) != 0 {
		t.Fatal("the connection check must use the active TUI without starting a shell client")
	}
}

func TestMCPPersistenceDiscardsCallsMadeBeforeTheVMStopped(t *testing.T) {
	t.Parallel()
	c := &Context{OAuth: &StubOAuthServer{authorized: []string{"before-stop"}}, SignInTokens: []string{"before-stop"}}
	if err := StepResetMCPCalls().Run(c); err != nil {
		t.Fatal(err)
	}
	if calls := c.OAuth.AuthorizedMCPCalls(); len(calls) != 0 {
		t.Fatalf("calls retained after stop: %v", calls)
	}
	if len(c.SignInTokens) != 1 || c.SignInTokens[0] != "before-stop" {
		t.Fatalf("reset lost the sign-in token identity: %v", c.SignInTokens)
	}
	if err := StepResetMCPCalls().Run(&Context{}); err == nil {
		t.Fatal("reset passed without a completed sign-in")
	}
}

// reset needs both a stub server and a completed sign-in: a token list without
// a server, and a server without a sign-in, are both refused rather than
// sealing the reset on a nil server.
func TestStepResetMCPCallsRequiresAServerAndASignIn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]*Context{
		"no server":               {},
		"tokens but no server":    {SignInTokens: []string{"before-stop"}},
		"a server but no sign-in": {OAuth: &StubOAuthServer{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := StepResetMCPCalls().Run(c); err == nil {
				t.Fatal("reset passed without a completed sign-in")
			}
		})
	}
}

func TestStepCallMCPServerHandlesMissingFactsAndSessions(t *testing.T) {
	t.Parallel()
	if err := StepCallMCPServer().Run(&Context{TB: t, Agent: opencode2AgentName, Harness: Harness{}}); err == nil ||
		!strings.Contains(err.Error(), "declares no MCP facts") {
		t.Errorf("no facts: err = %v, want the missing-facts error", err)
	}
	noPrompt := Harness{MCP: &MCPFacts{}}
	if err := StepCallMCPServer().Run(&Context{TB: t, Agent: opencode2AgentName, Harness: noPrompt}); err != nil {
		t.Errorf("no call prompt: err = %v, want nil without a session", err)
	}
	withPrompt := Harness{MCP: &MCPFacts{CallPrompt: func(string) string { return "/mcp test" }}}
	if err := StepCallMCPServer().Run(&Context{TB: t, Agent: opencode2AgentName, Harness: withPrompt}); err == nil {
		t.Error("a call prompt without an active session: got nil error")
	}
}

func TestMCPConnectionCheckReportsACommandItCouldNotSend(t *testing.T) {
	t.Parallel()
	ses := driver.MustStartUnderPTY(t, t.TempDir(), []string{"PATH=/usr/bin:/bin"}, "/bin/sh", "-c", "exit 0")
	if code, err := ses.WaitExit(3 * time.Second); err != nil || code != 0 {
		t.Fatalf("setup session exited %d (%v)", code, err)
	}
	c := &Context{TB: t, Agent: ohMyPiAgentName, Harness: Harnesses[ohMyPiAgentName], Session: ses}
	err := StepCallMCPServer().Run(c)
	if err == nil || !strings.Contains(err.Error(), "type the MCP connection command") {
		t.Fatalf("error = %v, want the typed-command failure named", err)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("the failure does not preserve its cause: %v", err)
	}
}

func TestDeclareMCPServerWritesClaudeLauncherMCPFile(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Agent: claudeCodeAgentName, Home: t.TempDir(), Project: t.TempDir()}
	const url = "https://host.microsandbox.internal:1/mcp"
	if err := declareMCPServer(c, *claudeCodeHarness.MCP, url); err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(filepath.Join(c.Home, "config", "agents-sandbox", "claude", "mcp.json"))
	if err != nil || !strings.Contains(string(content), url) {
		t.Errorf("mcp.json = %q (%v), want the server's URL", content, err)
	}
	if _, err := os.Stat(filepath.Join(c.Project, ".mcp.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("project .mcp.json stat = %v, want no project declaration", err)
	}
}

func TestStubSeedsIncludesMCPHomeFilesOnlyForOAuthJourneys(t *testing.T) {
	t.Parallel()
	const (
		providerURL = "http://host.microsandbox.internal:4000"
		mcpURL      = "http://host.microsandbox.internal:4001/mcp"
	)
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: piAgentName, path: piMCPConfigPath},
		{name: ohMyPiAgentName, path: ohMyPiMCPConfigPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := &Context{
				Agent:   tc.name,
				Harness: Harnesses[tc.name],
				Stub:    &stubProvider{addr: providerURL},
				OAuth:   &StubOAuthServer{vmOrigin: "http://host.microsandbox.internal:4001"},
			}
			if content := stubSeeds(c).HomeManifest[tc.path]; !strings.Contains(content, mcpURL) {
				t.Errorf("home manifest %q = %q, want the MCP URL %q", tc.path, content, mcpURL)
			}

			c.OAuth = nil
			if _, included := stubSeeds(c).HomeManifest[tc.path]; included {
				t.Errorf("home manifest includes %q without an OAuth journey", tc.path)
			}

			// An OAuth journey on a harness that declares no MCP home files
			// must skip them rather than dereference the missing facts.
			c.OAuth = &StubOAuthServer{vmOrigin: "http://host.microsandbox.internal:4001"}
			c.Harness = Harness{}
			if len(stubSeeds(c).HomeManifest) != 0 {
				t.Errorf("home manifest for a harness without MCP facts: %v", stubSeeds(c).HomeManifest)
			}
		})
	}
}

// A TLS stub must start before the home is seeded, or its CA never reaches
// the VM; the step refuses the wrong order.
func TestStepStartStubOAuthServerRefusesToRunAfterSeeding(t *testing.T) {
	t.Parallel()
	// A temp home and project keep a mutant that skips the refusal from
	// writing its declaration into the package dir.
	c := &Context{
		TB: t, Agent: claudeCodeAgentName, Harness: claudeCodeHarness, Stub: &stubProvider{},
		Home: t.TempDir(), Project: t.TempDir(),
	}
	if err := StepStartStubOAuthServer().Run(c); err == nil || !strings.Contains(err.Error(), "before seeding") {
		t.Errorf("after seeding: err = %v, want the ordering refusal", err)
	}
}

// The ordering refusal applies only to a TLS stub after seeding: a TLS stub
// before seeding, and a plain stub after it, both start.
func TestStepStartStubOAuthServerRefusesOnlyALateTLSStub(t *testing.T) {
	t.Parallel()
	early := &Context{
		TB:      t,
		Agent:   claudeCodeAgentName,
		Harness: claudeCodeHarness,
		Home:    t.TempDir(),
		Project: t.TempDir(),
	}
	if err := StepStartStubOAuthServer().Run(early); err != nil || len(early.OAuth.CAPEM()) == 0 {
		t.Errorf("a TLS stub before seeding: err = %v, want an HTTPS stub", err)
	}
	homeFile := filepath.Join(t.TempDir(), "home")
	if err := os.WriteFile(homeFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	unwritable := &Context{TB: t, Agent: codexAgentName, Harness: codexHarness, Home: homeFile}
	if err := StepStartStubOAuthServer().Run(unwritable); err == nil {
		t.Error("a declaration that cannot be written: the step reported no error")
	}
	plain := &Context{TB: t, Agent: codexAgentName, Harness: codexHarness, Home: t.TempDir(), Stub: &stubProvider{}}
	if err := StepStartStubOAuthServer().Run(plain); err != nil || plain.OAuth.CAPEM() != nil {
		t.Errorf("a plain stub after seeding: err = %v, want a plain-HTTP stub", err)
	}
	if err := StepStartStubOAuthServer().Run(&Context{TB: t, Agent: "no-mcp", Harness: Harness{}}); err == nil ||
		!strings.Contains(err.Error(), "declares no MCP facts") {
		t.Errorf("a harness without MCP facts: err = %v, want the missing-facts error", err)
	}
}

func TestStepStartStubOAuthServerPinsOhMyPiToAFreeCallbackPort(t *testing.T) {
	// Not parallel: the test binds the probe-selected callback port to check it
	// is free, so another callback-port test could compete for it.
	c := &Context{
		TB:      t,
		Agent:   ohMyPiAgentName,
		Harness: Harnesses[ohMyPiAgentName],
		Stub:    &stubProvider{addr: "http://host.microsandbox.internal:4000"},
		Home:    t.TempDir(),
		Project: t.TempDir(),
	}
	if err := StepStartStubOAuthServer().Run(c); err != nil {
		t.Fatal(err)
	}
	if c.OAuthCallbackPort == 0 {
		t.Fatal("the OAuth server started without choosing a free callback port for oh-my-pi")
	}
	content, ok := stubSeeds(c).HomeManifest[ohMyPiMCPConfigPath]
	if !ok {
		t.Fatalf("stub seeds lack %s", ohMyPiMCPConfigPath)
	}
	var config struct {
		MCPServers map[string]struct {
			OAuth struct {
				CallbackPort int `json:"callbackPort"`
			} `json:"oauth"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatalf("seeded oh-my-pi MCP config is not JSON: %v\n%s", err, content)
	}
	if got := config.MCPServers[stubMCPServerName].OAuth.CallbackPort; got != c.OAuthCallbackPort {
		t.Errorf(
			"seeded oauth.callbackPort = %d, want the chosen free port %d",
			got,
			c.OAuthCallbackPort,
		)
	}
	//testenv:allow the test verifies the chosen callback port is free by binding the host loopback
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(c.OAuthCallbackPort)))
	if err != nil {
		t.Errorf("chosen callback port %d is not free on host loopback: %v", c.OAuthCallbackPort, err)
	} else {
		_ = listener.Close()
	}
}

func TestFreeLoopbackCallbackPortIsFreeOnHostLoopback(t *testing.T) {
	// Not parallel: the test binds the probe-selected port to check it is free,
	// so another callback-port test could compete for it.
	port, err := freeLoopbackCallbackPort()
	if err != nil {
		t.Fatal(err)
	}
	if port < 1024 {
		t.Errorf("callback port = %d, want a non-privileged port", port)
	}
	//testenv:allow the test verifies the returned callback port is free by binding the host loopback
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("chosen callback port %d is not free: %v", port, err)
	}
	_ = listener.Close()
}

// declareMCPServer reports where a declaration fails: an unknown agent for
// snippets, an unwritable home, an unwritable project.
func TestDeclareMCPServerReportsFailures(t *testing.T) {
	t.Parallel()
	const url = "https://host.microsandbox.internal:1/mcp"
	snippetsOnly := MCPFacts{Snippets: codexHarness.MCP.Snippets}
	if err := declareMCPServer(&Context{Agent: "no-such-agent", Home: t.TempDir()}, snippetsOnly, url); err == nil ||
		!strings.Contains(err.Error(), "unknown agent") {
		t.Errorf("an unknown agent: err = %v", err)
	}
	homeFile := filepath.Join(t.TempDir(), "home")
	if err := os.WriteFile(homeFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := declareMCPServer(&Context{Agent: codexAgentName, Home: homeFile}, snippetsOnly, url); err == nil {
		t.Error("a home that is a file: got no error")
	}
	launcherOnly := MCPFacts{LauncherFiles: claudeCodeHarness.MCP.LauncherFiles}
	if err := declareMCPServer(&Context{Agent: "no-such-agent", Home: t.TempDir()}, launcherOnly, url); err == nil ||
		!strings.Contains(err.Error(), "unknown agent") {
		t.Errorf("launcher files for an unknown agent: err = %v", err)
	}
	if err := declareMCPServer(&Context{Agent: codexAgentName, Home: homeFile}, launcherOnly, url); err == nil {
		t.Error("launcher files with a home that is a file: got no error")
	}
	if err := declareMCPServer(&Context{Agent: codexAgentName, Home: t.TempDir()}, snippetsOnly, url); err != nil {
		t.Errorf("snippets only, no project files: %v", err)
	}
	projectFile := filepath.Join(t.TempDir(), "project")
	if err := os.WriteFile(projectFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	projectOnly := MCPFacts{ProjectFiles: func(string, string) map[string]string {
		return map[string]string{".mcp.json": "{}"}
	}}
	if err := declareMCPServer(
		&Context{Agent: claudeCodeAgentName, Project: projectFile},
		projectOnly,
		url,
	); err == nil ||
		!strings.Contains(err.Error(), "create the dir") || !errors.As(err, new(*fs.PathError)) {
		t.Errorf("a project that is a file: err = %v, want the wrapped dir error", err)
	}
	project := t.TempDir()
	if err := os.Mkdir(filepath.Join(project, ".mcp.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := declareMCPServer(&Context{Agent: claudeCodeAgentName, Project: project}, projectOnly, url); err == nil ||
		!strings.Contains(err.Error(), "write ") || !errors.As(err, new(*fs.PathError)) {
		t.Errorf("a project file that is a dir: err = %v, want the wrapped write error", err)
	}
}

func TestStepAssertClaudeMCPListShowsServerChecksTheListing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		output, exit, wantErr string
	}{
		"lists the server":     {output: "journeys: https://stub/mcp (HTTP)", exit: "0"},
		"lists another":        {output: "other: https://stub/mcp (HTTP)", exit: "0", wantErr: "did not show"},
		"the listing fails":    {output: "journeys: https://stub/mcp (HTTP)", exit: "3", wantErr: "exited 3"},
		"the shell never came": {exit: "no-prompt", wantErr: "dev@"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			binary := filepath.Join(root, "launcher")
			script := "#!/bin/sh\n" +
				"[ \"$1\" = shell ] || exit 91\n" +
				"printf 'dev@journey $ '\n" +
				"IFS= read -r command\n" +
				"[ \"$command\" = " + shellQuote("claude mcp list; exit") + " ] || exit 92\n" +
				"printf '" + tc.output + "\\n'\n" +
				"exit " + tc.exit + "\n"
			if tc.exit == "no-prompt" {
				script = "#!/bin/sh\nexit 1\n"
			}
			if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			c := &Context{
				TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
				Agent: claudeCodeAgentName, Harness: claudeCodeHarness,
			}
			err := StepAssertClaudeMCPListShowsServer().Run(c)
			if tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
				t.Errorf("step error = %v, want one naming %q", err, tc.wantErr)
			}
			if tc.wantErr == "" && err != nil {
				t.Errorf("step error = %v, want nil", err)
			}
		})
	}
}

// TestStepAssertClaudeMCPListShowsServerRejectsIncompleteOutput pins that a
// listing whose pty capture did not finish draining is refused instead of
// judged on partial output.
func TestStepAssertClaudeMCPListShowsServerRejectsIncompleteOutput(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_MSB_TIMEOUT_FACTOR", "0.01")
	root := t.TempDir()
	binary := filepath.Join(root, "launcher")
	script := "#!/bin/sh\n" +
		"[ \"$1\" = shell ] || exit 91\n" +
		"printf 'dev@journey $ '\n" +
		"IFS= read -r command\n" +
		"printf 'journeys: https://stub/mcp (HTTP)\\n'\n" +
		"trap '' HUP\n" +
		"(sleep 1) &\n" +
		"exit 0\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c := &Context{
		TB: t, Root: root, Home: t.TempDir(), Project: root, Binary: binary,
		Agent: claudeCodeAgentName, Harness: claudeCodeHarness,
	}
	err := StepAssertClaudeMCPListShowsServer().Run(c)
	if err == nil || !strings.Contains(err.Error(), "draining") {
		t.Errorf("step error = %v, want the incomplete-output failure", err)
	}
}

type fakeLoopbackAddr string

func (a fakeLoopbackAddr) Network() string { return "tcp" }
func (a fakeLoopbackAddr) String() string  { return string(a) }

type fakeLoopbackListener struct {
	addr    net.Addr
	closed  bool
	closeFn func()
}

func (l *fakeLoopbackListener) Accept() (net.Conn, error) { return nil, errors.New("accept") }
func (l *fakeLoopbackListener) Close() error {
	l.closed = true
	if l.closeFn != nil {
		l.closeFn()
	}
	return nil
}
func (l *fakeLoopbackListener) Addr() net.Addr { return l.addr }

func TestFreeLoopbackCallbackPortRetriesEightTimes(t *testing.T) {
	// Not parallel: replaces the package-level probe.
	sentinel := errors.New("probe boom")
	calls := 0
	original := probeFreeLoopbackCallbackPort
	t.Cleanup(func() { probeFreeLoopbackCallbackPort = original })
	probeFreeLoopbackCallbackPort = func() (int, error) {
		calls++
		return 0, sentinel
	}
	port, err := freeLoopbackCallbackPort()
	if port != 0 || !errors.Is(err, sentinel) {
		t.Fatalf("freeLoopbackCallbackPort = (%d, %v), want (0, %v)", port, err, sentinel)
	}
	if calls != 8 {
		t.Errorf("probe calls = %d, want 8 attempts", calls)
	}
}

func TestFreeLoopbackCallbackPortReturnsTheFirstSuccess(t *testing.T) {
	// Not parallel: replaces the package-level probe.
	calls := 0
	original := probeFreeLoopbackCallbackPort
	t.Cleanup(func() { probeFreeLoopbackCallbackPort = original })
	probeFreeLoopbackCallbackPort = func() (int, error) {
		calls++
		if calls < 3 {
			return 0, errors.New("busy")
		}
		return 45123, nil
	}
	port, err := freeLoopbackCallbackPort()
	if err != nil || port != 45123 {
		t.Fatalf("freeLoopbackCallbackPort = (%d, %v), want (45123, nil)", port, err)
	}
	if calls != 3 {
		t.Errorf("probe calls = %d, want 3", calls)
	}
}

func TestProbeHostLoopbackCallbackPortErrorsAndIPv6Handling(t *testing.T) {
	original := listenLoopback
	t.Cleanup(func() { listenLoopback = original })

	t.Run("ipv4 listen error", func(t *testing.T) {
		sentinel := errors.New("listen boom")
		listenLoopback = func(string) (net.Listener, error) { return nil, sentinel }
		_, err := probeHostLoopbackCallbackPort()
		if !errors.Is(err, sentinel) || !strings.Contains(err.Error(), "IPv4 loopback") {
			t.Fatalf("probe error = %v, want the IPv4 listen error", err)
		}
	})

	t.Run("split host port error", func(t *testing.T) {
		listenLoopback = func(string) (net.Listener, error) {
			return &fakeLoopbackListener{addr: fakeLoopbackAddr("not-host-port")}, nil
		}
		_, err := probeHostLoopbackCallbackPort()
		if err == nil || !strings.Contains(err.Error(), "resolve the probed callback port") {
			t.Fatalf("probe error = %v, want the port resolution error", err)
		}
	})

	t.Run("atoi error", func(t *testing.T) {
		listenLoopback = func(string) (net.Listener, error) {
			return &fakeLoopbackListener{addr: fakeLoopbackAddr("127.0.0.1:not-a-port")}, nil
		}
		_, err := probeHostLoopbackCallbackPort()
		if err == nil || !strings.Contains(err.Error(), "resolve the probed callback port") {
			t.Fatalf("probe error = %v, want the port resolution error", err)
		}
	})

	t.Run("ipv6 address in use", func(t *testing.T) {
		calls := 0
		listenLoopback = func(address string) (net.Listener, error) {
			calls++
			if calls == 1 {
				return &fakeLoopbackListener{addr: fakeLoopbackAddr("127.0.0.1:45123")}, nil
			}
			if address != "[::1]:45123" {
				t.Errorf("IPv6 probe address = %q, want [::1]:45123", address)
			}
			return nil, syscall.EADDRINUSE
		}
		_, err := probeHostLoopbackCallbackPort()
		if !errors.Is(err, syscall.EADDRINUSE) ||
			!strings.Contains(err.Error(), "not free on the host's IPv6 loopback") {
			t.Fatalf("probe error = %v, want the IPv6 in-use error", err)
		}
	})

	t.Run("ipv6 success closes listener", func(t *testing.T) {
		ipv6 := &fakeLoopbackListener{addr: fakeLoopbackAddr("[::1]:45123")}
		calls := 0
		listenLoopback = func(address string) (net.Listener, error) {
			calls++
			if calls == 1 {
				return &fakeLoopbackListener{addr: fakeLoopbackAddr("127.0.0.1:45123")}, nil
			}
			return ipv6, nil
		}
		port, err := probeHostLoopbackCallbackPort()
		if err != nil || port != 45123 {
			t.Fatalf("probe = (%d, %v), want (45123, nil)", port, err)
		}
		if !ipv6.closed {
			t.Error("IPv6 probe listener was not closed after a successful check")
		}
	})

	t.Run("no ipv6 loopback keeps ipv4 port", func(t *testing.T) {
		other := errors.New("address family not supported")
		calls := 0
		listenLoopback = func(string) (net.Listener, error) {
			calls++
			if calls == 1 {
				return &fakeLoopbackListener{addr: fakeLoopbackAddr("127.0.0.1:45124")}, nil
			}
			return nil, other
		}
		port, err := probeHostLoopbackCallbackPort()
		if err != nil || port != 45124 {
			t.Fatalf("probe = (%d, %v), want (45124, nil) when IPv6 is unavailable", port, err)
		}
	})
}

func TestSeedAgentConfigFilesSkipsAnEmptyMap(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Agent: "nonexistent-agent", Home: t.TempDir()}
	if err := seedAgentConfigFiles(c, nil); err != nil {
		t.Fatalf("seedAgentConfigFiles(nil) = %v, want nil for an empty set", err)
	}
	if err := seedAgentConfigFiles(c, map[string]string{"config.yml": "x"}); err == nil ||
		!strings.Contains(err.Error(), "unknown agent") {
		t.Fatalf("seedAgentConfigFiles(nonempty) = %v, want unknown-agent error", err)
	}
}
