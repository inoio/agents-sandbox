package journeys

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// The stand-in answers for the provider's name, through the proxy, whatever
// address was asked for; the runtime's roots are the stub's CA alone, and the VM
// is given nothing of it.
func TestProviderStandInAnswersForTheProviderThroughTheProxy(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Agent: claudeCodeAgentName, Harness: claudeCodeHarness, Home: t.TempDir()}
	if err := StepSeedProviderStandIn().Run(c); err != nil {
		t.Fatal(err)
	}
	roots, err := os.ReadFile(c.HostEnv[upstreamCAEnv])
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(roots) || string(roots) != string(c.Stub.CAPEM()) {
		t.Fatal("the runtime does not trust exactly the stub's CA")
	}
	if entries, err := os.ReadDir(c.HostEnv[upstreamCADirEnv]); err != nil || len(entries) != 0 {
		t.Fatalf("the certificate directory is not empty: %v, %v", entries, err)
	}
	if c.HostEnv[upstreamProxyProtocolEnv] != "http-connect" {
		t.Fatalf("proxy protocol = %q", c.HostEnv[upstreamProxyProtocolEnv])
	}
	proxy := &url.URL{Scheme: "http", Host: c.HostEnv[upstreamProxyAddressEnv]}
	client := &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxy),
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}}
	defer client.CloseIdleConnections()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		"https://"+claudeSeedKeyHost+"/v1/messages", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	requests := c.Stub.Requests()
	if len(requests) != 1 || requests[0].Host != claudeSeedKeyHost || requests[0].ServerName != claudeSeedKeyHost {
		t.Fatalf("requests = %+v, want one for %s", requests, claudeSeedKeyHost)
	}
	assertOnlyTheTrustFileHoldsTheCA(t, c.Home, c.HostEnv[upstreamCAEnv], c.Stub.CAPEM())
	resolved := askDNS(t, c.HostEnv[upstreamDNSServersEnv], claudeSeedKeyHost+".", dnsmessage.TypeA)
	if len(resolved.Answers) != 1 {
		t.Errorf("the journey's resolver answers %+v for %s, want its address", resolved, claudeSeedKeyHost)
	}
}

// assertOnlyTheTrustFileHoldsTheCA fails for any other file under home that
// holds the CA or names its file: the VM's home is provisioned from there.
func assertOnlyTheTrustFileHoldsTheCA(t *testing.T, home, trustFile string, caPEM []byte) {
	t.Helper()
	err := filepath.WalkDir(home, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path == trustFile {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, caPEM) || bytes.Contains(data, []byte(trustFile)) {
			t.Errorf("%s gives the stub's CA to the VM home", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestImportedKeyProblem(t *testing.T) {
	t.Parallel()
	facts := upstreamAuths[codexAgentName]
	turn := func(change func(*StubRequest)) StubRequest {
		request := StubRequest{
			Method: http.MethodPost, Path: "/v1/responses", TLS: true, Host: facts.host, ServerName: facts.host,
			authorization: sha256.Sum256([]byte("Bearer " + facts.value)),
		}
		if change != nil {
			change(&request)
		}
		return request
	}
	credential := func(value string) func(*StubRequest) {
		return func(r *StubRequest) { r.authorization = sha256.Sum256([]byte(value)) }
	}
	tests := []struct {
		name     string
		requests []StubRequest
		want     string
	}{
		{"the key arrives", []StubRequest{turn(nil)}, ""},
		{"no turn", []StubRequest{turn(func(r *StubRequest) { r.Side = true })}, "no model turn"},
		{"plain HTTP", []StubRequest{turn(func(r *StubRequest) { r.TLS = false })}, "over TLS"},
		{"another host", []StubRequest{turn(func(r *StubRequest) { r.Host = "elsewhere.invalid" })}, "over TLS"},
		{"another server name", []StubRequest{turn(func(r *StubRequest) { r.ServerName = "" })}, "over TLS"},
		{
			"the launcher's placeholder",
			[]StubRequest{turn(credential("Bearer " + envsecret.PlaceholderFor(facts.envVar)))},
			"not substituted",
		},
		{
			"the runtime's placeholder",
			[]StubRequest{turn(credential("Bearer $MSB_" + facts.envVar))},
			"not substituted",
		},
		{
			"a side request before the turn",
			[]StubRequest{turn(func(r *StubRequest) { r.Side = true }), turn(nil)},
			"",
		},
		{"one bad turn", []StubRequest{turn(nil), turn(credential("Bearer other"))}, "no authorization header"},
	}
	for _, test := range tests {
		err := importedKeyProblem(test.requests, facts)
		switch {
		case test.want == "" && err != nil:
			t.Errorf("%s: %v", test.name, err)
		case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
			t.Errorf("%s: error %v, want %q", test.name, err, test.want)
		}
	}
}

// The VM check passes only for a managed config that names the key by
// reference, with the key nowhere in the home.
func TestVMConfigHoldsNoImportedKey(t *testing.T) {
	t.Parallel()
	facts := upstreamAuths[claudeCodeAgentName]
	const managed = ".claude/settings.json"
	tests := []struct {
		name  string
		files map[string]string
		fails bool
	}{
		{"the reference", map[string]string{managed: facts.vmConfigReference}, false},
		{
			"the key in the shell history",
			map[string]string{managed: facts.vmConfigReference, ".bash_history": facts.value},
			true,
		},
		{"no managed config", nil, true},
		{"no reference", map[string]string{managed: "{}"}, true},
		{"the key beside the reference", map[string]string{managed: facts.vmConfigReference + facts.value}, true},
		{
			"the key elsewhere in the home",
			map[string]string{managed: facts.vmConfigReference, ".claude.json": facts.value},
			true,
		},
	}
	for _, test := range tests {
		home := t.TempDir()
		for name, content := range test.files {
			path := filepath.Join(home, name)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		step := stepAssertVMConfigHoldsNoImportedKeyWithRunner(
			func(_ *Context, command string) (int, *driver.Session, error) {
				//testenv:allow runs the check's shell line against a temporary HOME
				shell := exec.CommandContext(t.Context(), "sh", "-c", command)
				shell.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
				err := shell.Run()
				if exit, ok := errors.AsType[*exec.ExitError](err); ok {
					return exit.ExitCode(), &driver.Session{}, nil
				}
				return 0, &driver.Session{}, err
			})
		if err := step.Run(&Context{Agent: claudeCodeAgentName}); (err != nil) != test.fails {
			t.Errorf("%s: error %v", test.name, err)
		}
	}
}

func TestVMConfigCheckFailsWhenCredentialScanCannotRun(t *testing.T) {
	// Not parallel: the shell execs the shim written just before it, and a
	// concurrent fork could hold the shim's write descriptor and hit ETXTBSY.
	facts := upstreamAuths[claudeCodeAgentName]
	home := t.TempDir()
	managedPath := filepath.Join(home, filepath.FromSlash(facts.vmConfigPath))
	if err := os.MkdirAll(filepath.Dir(managedPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(managedPath, []byte(facts.vmConfigReference), 0o600); err != nil {
		t.Fatal(err)
	}

	grepPath, err := exec.LookPath("grep")
	if err != nil {
		t.Fatal(err)
	}
	binDirectory := t.TempDir()
	grepShim := `#!/bin/sh
if [ "$1" = "-rqF" ]; then
  exit 42
fi
exec "$REAL_GREP" "$@"
`
	if err := os.WriteFile(filepath.Join(binDirectory, "grep"), []byte(grepShim), 0o700); err != nil {
		t.Fatal(err)
	}
	var shellOutput []byte
	step := stepAssertVMConfigHoldsNoImportedKeyWithRunner(
		func(_ *Context, command string) (int, *driver.Session, error) {
			shell := exec.CommandContext(t.Context(), "sh", "-c", command)
			shell.Env = []string{"HOME=" + home, "PATH=" + binDirectory, "REAL_GREP=" + grepPath}
			output, err := shell.CombinedOutput()
			shellOutput = output
			var exitError *exec.ExitError
			if err != nil && errors.As(err, &exitError) {
				return exitError.ExitCode(), &driver.Session{}, nil
			}
			return 0, &driver.Session{}, err
		},
	)
	if err := step.Run(&Context{Agent: claudeCodeAgentName}); err == nil ||
		!strings.Contains(err.Error(), "exit 2") ||
		!strings.Contains(string(shellOutput), "could not scan VM home") {
		t.Errorf("VM config check error = %v, want a failed credential scan", err)
	}
}

func TestImportedKeyJourneyEndsWithNoHostCredentialCheck(t *testing.T) {
	t.Parallel()
	steps := importedKeyUpstreamJourney.Steps
	if len(steps) == 0 {
		t.Fatal("the imported-key journey has no steps")
	}
	const want = "the VM home and environment hold no copy of the imported host credential"
	if got := steps[len(steps)-1].Name; got != want {
		t.Errorf("last step = %q, want %q", got, want)
	}
}

func TestHostCredentialAbsenceCommandChecksTheHomeAndEnvironment(t *testing.T) {
	t.Parallel()
	const (
		hostKey    = "host-key-value"
		loginValue = "host-login-value"
	)
	command, err := hostCredentialAbsenceCommand([]string{hostKey, loginValue})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name        string
		homeFile    string
		homeContent string
		environment string
		path        string
		wantFailure bool
	}{
		{name: "neither value is present"},
		{name: "host key in config", homeFile: ".config/agent.json", homeContent: hostKey, wantFailure: true},
		{name: "login value in shell history", homeFile: ".bash_history", homeContent: loginValue, wantFailure: true},
		{name: "host key in environment", environment: hostKey, wantFailure: true},
		{name: "login value in environment", environment: loginValue, wantFailure: true},
		{name: "home scan fails closed", path: "/nonexistent", wantFailure: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			if test.homeFile != "" {
				path := filepath.Join(home, test.homeFile)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(test.homeContent), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			shell := exec.CommandContext(t.Context(), "sh", "-c", command)
			path := test.path
			if path == "" {
				path = "/usr/bin:/bin"
			}
			shell.Env = []string{"HOME=" + home, "PATH=" + path, "JOURNEYS_TEST_CREDENTIAL=" + test.environment}
			err := shell.Run()
			var exitError *exec.ExitError
			if err != nil && !errors.As(err, &exitError) {
				t.Fatalf("credential scan: %v", err)
			}
			failed := exitError != nil && exitError.ExitCode() != 0
			if failed != test.wantFailure {
				t.Errorf("credential scan failed = %v, want %v (exit %v)", failed, test.wantFailure, exitError)
			}
		})
	}
}

func TestImportedCredentialAbsenceCheckDoesNotWriteCredentialToShellHistory(t *testing.T) {
	t.Parallel()
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skipf("bash is not installed: %v", err)
	}

	root := t.TempDir()
	homeBase := t.TempDir()
	vmHome := driver.HomeDir(homeBase)
	if err := os.MkdirAll(vmHome, 0o700); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(root, "launcher")
	launcherScript := "#!/bin/sh\n" +
		"export PS1='dev@journey$ '\n" +
		"export HISTFILE=\"$HOME/.bash_history\"\n" +
		"exec " + shellQuote(bashPath) + " --noprofile --norc -i\n"
	if err := os.WriteFile(launcher, []byte(launcherScript), 0o700); err != nil {
		t.Fatal(err)
	}

	context := &Context{
		TB: t, Root: root, Binary: launcher, Agent: claudeCodeAgentName,
		Spec: driver.Specs[claudeCodeAgentName], Home: homeBase, Project: root,
	}
	if err := StepAssertImportedCredentialAbsentFromVM().Run(context); err != nil {
		t.Fatalf("credential absence check: %v", err)
	}

	history, err := os.ReadFile(filepath.Join(vmHome, ".bash_history"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read shell history: %v", err)
	}
	credential := upstreamAuths[claudeCodeAgentName].value
	if strings.Contains(string(history), credential) {
		t.Errorf("the credential absence command was written to .bash_history")
	}
}

func TestHostCredentialAbsenceCommandFailsWhenEnvFails(t *testing.T) {
	command, err := hostCredentialAbsenceCommand([]string{"host-key-value"})
	if err != nil {
		t.Fatal(err)
	}

	binDirectory := t.TempDir()
	grepPath, err := exec.LookPath("grep")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(grepPath, filepath.Join(binDirectory, "grep")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binDirectory, "env"), []byte("#!/bin/sh\nexit 42\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	shell := exec.CommandContext(t.Context(), "sh", "-c", command)
	shell.Env = []string{"HOME=" + t.TempDir(), "PATH=" + binDirectory}
	output, err := shell.CombinedOutput()
	var exitError *exec.ExitError
	if err == nil || !errors.As(err, &exitError) {
		t.Fatalf("credential scan error = %v, want a failed environment scan (output %q)", err, output)
	}
	if exitError.ExitCode() != 2 || !strings.Contains(string(output), "could not scan VM environment") {
		t.Errorf("credential scan = exit %d, output %q; want environment scan failure", exitError.ExitCode(), output)
	}
}

func TestHostCredentialAbsenceCommandRefusesMissingValues(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		values []string
	}{
		{name: "no values"},
		{name: "an empty value", values: []string{""}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			command, err := hostCredentialAbsenceCommand(test.values)
			if command != "" || err == nil {
				t.Errorf("hostCredentialAbsenceCommand = %q, %v; want an error and no command", command, err)
			}
		})
	}
}

func TestImportedCredentialAbsenceStepChecksEveryHarness(t *testing.T) {
	t.Parallel()
	for agentName, facts := range upstreamAuths {
		t.Run(agentName, func(t *testing.T) {
			t.Parallel()
			var command string
			step := stepAssertImportedCredentialAbsentFromVMWithRunner(
				func(_ *Context, typed string) (int, *driver.Session, error) {
					command = typed
					return 0, &driver.Session{}, nil
				},
			)
			if err := step.Run(&Context{Agent: agentName}); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(command, shellQuote(facts.value)) ||
				!strings.Contains(command, `"$HOME"`) || !strings.Contains(command, "environment=$(env)") {
				t.Errorf("credential scan command does not check the home, environment and %s", agentName)
			}
		})
	}
}

func TestImportedCredentialAbsenceStepReportsShellErrorsAndFindings(t *testing.T) {
	t.Parallel()
	cause := errors.New("shell command failed")
	for _, test := range []struct {
		name       string
		code       int
		shellError error
	}{
		{name: "shell launch failed", shellError: cause},
		{name: "credential found", code: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			step := stepAssertImportedCredentialAbsentFromVMWithRunner(
				func(_ *Context, _ string) (int, *driver.Session, error) {
					return test.code, &driver.Session{}, test.shellError
				},
			)
			err := step.Run(&Context{Agent: codexAgentName})
			if err == nil || test.shellError != nil && !errors.Is(err, test.shellError) {
				t.Fatalf("credential absence step error = %v, want failure", err)
			}
			if test.shellError == nil && !strings.Contains(err.Error(), "exit 1") {
				t.Errorf("credential finding error = %v, want exit status", err)
			}
			if strings.Contains(err.Error(), upstreamAuths[codexAgentName].value) {
				t.Errorf("credential absence error exposed the host key: %v", err)
			}
		})
	}
}

func TestImportedCredentialAbsenceStepReportsInvalidCredentialFacts(t *testing.T) {
	// Not parallel: writes to the shared upstreamAuths map.
	const agentName = "test-empty-imported-credential"
	upstreamAuths[agentName] = upstreamAuth{}
	t.Cleanup(func() { delete(upstreamAuths, agentName) })

	runnerCalls := 0
	step := stepAssertImportedCredentialAbsentFromVMWithRunner(
		func(_ *Context, _ string) (int, *driver.Session, error) {
			runnerCalls++
			return 0, &driver.Session{}, nil
		},
	)
	err := step.Run(&Context{Agent: agentName})
	if err == nil || err.Error() != "a host credential value is empty" {
		t.Errorf("credential absence step error = %v, want the invalid credential error", err)
	}
	if runnerCalls != 0 {
		t.Errorf("shell runner calls = %d, want none for invalid credential facts", runnerCalls)
	}
}

// Every harness the journey lists has a setup, and another one is refused.
func TestImportedKeyJourneyHasASetupPerHarness(t *testing.T) {
	t.Parallel()
	for _, name := range importedKeyUpstreamJourney.Harnesses {
		facts, err := upstreamAuthFor(&Context{Agent: name, Harness: Harnesses[name]})
		if err != nil {
			t.Fatal(err)
		}
		files, err := facts.hostConfig(&Context{Harness: Harnesses[name]})
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: host config %v, %v", name, files, err)
		}
	}
	for _, step := range []Step{
		StepSeedProviderStandIn(), StepSeedUpstreamHostSetup(), StepAnswerUpstreamImport(),
		StepAssertImportedSecretScope(), StepAssertVMHoldsOnlyTheImportedPlaceholder(),
		StepAssertImportedKeyReachedProvider(), StepAssertVMConfigHoldsNoImportedKey(),
		StepAssertImportedCredentialAbsentFromVM(),
	} {
		if err := step.Run(
			&Context{Agent: "goose"},
		); err == nil ||
			!strings.Contains(err.Error(), "no setup for goose") {
			t.Errorf("%s: error %v for a harness without a setup", step.Name, err)
		}
	}
}

func TestHostSetupSetsTheVariablesItRefersTo(t *testing.T) {
	t.Parallel()
	c := &Context{Agent: codexAgentName, Harness: codexHarness, Home: t.TempDir()}
	if err := StepSeedUpstreamHostSetup().Run(c); err != nil {
		t.Fatal(err)
	}
	if c.HostEnv[upstreamCodexEnvVar] != upstreamCodexKey {
		t.Errorf("host env = %v", c.HostEnv)
	}
}

func TestRunStepsStopsAtTheFailingStep(t *testing.T) {
	t.Parallel()
	failure := errors.New("boom")
	ran := 0
	dialog := func() []Step {
		step := func(err error) Step {
			return Step{Name: "a step", Run: func(*Context) error { ran++; return err }}
		}
		return []Step{step(nil), step(failure), step(nil)}
	}
	if err := runSteps(&Context{}, dialog); !errors.Is(err, failure) || ran != 2 {
		t.Errorf("error %v after %d steps", err, ran)
	}
}

func TestLaterRunsReachPublicHosts(t *testing.T) {
	t.Parallel()
	c := &Context{Spec: driver.Spec{Network: hostNetwork}}
	if err := StepLetTheSandboxReachPublicHosts().Run(c); err != nil {
		t.Fatal(err)
	}
	if c.Spec.Network != driver.PublicNetwork {
		t.Errorf("network = %q", c.Spec.Network)
	}
}

// A stand-in is reached through the proxy, so a submit shows at it although the
// network does not admit the host.
func TestAStandInIsReachable(t *testing.T) {
	t.Parallel()
	c := &Context{Stub: startTestStub(t), Spec: driver.Spec{Network: driver.PublicNetwork}}
	if stubReachable(c) {
		t.Error("a host-side stub is reachable without the host profile")
	}
	c.HostEnv = map[string]string{upstreamProxyAddressEnv: "127.0.0.1:1"}
	if !stubReachable(c) {
		t.Error("a stand-in behind the proxy is not reachable")
	}
}

// Each thing the stand-in cannot write stops the step with its cause.
func TestProviderStandInReportsWhatItCannotWrite(t *testing.T) {
	t.Parallel()
	blockedBy := func(directory bool, name string) string {
		home := t.TempDir()
		path := filepath.Join(home, name)
		var err error
		if directory {
			err = os.Mkdir(path, 0o700)
		} else {
			err = os.WriteFile(path, nil, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		return home
	}
	for _, test := range []struct{ home, want string }{
		{filepath.Join(blockedBy(false, "file"), "file"), "seed the home"},
		{blockedBy(true, "stand-in-ca.pem"), "write the stand-in CA"},
		{blockedBy(false, "stand-in-certs"), "create the empty certificate directory"},
	} {
		err := StepSeedProviderStandIn().Run(&Context{TB: t, Agent: claudeCodeAgentName, Home: test.home})
		_, isPathError := errors.AsType[*fs.PathError](err)
		if !isPathError || !strings.Contains(err.Error(), test.want) {
			t.Errorf("error %v, want %q with its cause", err, test.want)
		}
	}
}

func TestStandInTrustIsTheOwnersAlone(t *testing.T) {
	t.Parallel()
	trust, err := writeStandInTrust(t.TempDir(), []byte("a CA"))
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]fs.FileMode{trust.file: 0o600, trust.directory: 0o700} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s: mode %v, want %v", path, info.Mode().Perm(), want)
		}
	}
}

type unreadableAddressStub struct{ StubProvider }

func (unreadableAddressStub) Addr() string { return "://" }

func TestStandInProxyRefusesAnUnreadableStubAddress(t *testing.T) {
	t.Parallel()
	_, err := startStandInProxy(t, unreadableAddressStub{})
	_, isURLError := errors.AsType[*url.Error](err)
	if !isURLError || !strings.Contains(err.Error(), "read the stub's address") {
		t.Errorf("error = %v", err)
	}
}

func TestHostSetupReportsAHomeItCannotWrite(t *testing.T) {
	t.Parallel()
	home := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(home, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := StepSeedUpstreamHostSetup().Run(&Context{Agent: codexAgentName, Harness: codexHarness, Home: home})
	if err == nil {
		t.Error("no error for an unwritable home")
	}
}

func TestImportedSecretScopeRefusesAScopeWithoutTheSecret(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, claudeCodeAgentName), 0o750); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Root: root, Agent: claudeCodeAgentName, Harness: claudeCodeHarness, Home: t.TempDir()}
	if err := StepAssertImportedSecretScope().Run(c); err == nil {
		t.Error("no error for a scope that declares no secret")
	}
}

func TestImportedKeyCheckNeedsAStub(t *testing.T) {
	t.Parallel()
	err := StepAssertImportedKeyReachedProvider().Run(&Context{Agent: codexAgentName})
	if err == nil || !strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("error = %v", err)
	}
}

func TestVMConfigCheckReportsAShellThatDoesNotRun(t *testing.T) {
	t.Parallel()
	failure := errors.New("no shell")
	step := stepAssertVMConfigHoldsNoImportedKeyWithRunner(
		func(*Context, string) (int, *driver.Session, error) { return 0, nil, failure },
	)
	if err := step.Run(&Context{Agent: codexAgentName}); !errors.Is(err, failure) {
		t.Errorf("error = %v", err)
	}
}

func TestAStubIsReachableOnlyWhenSeededAndRouted(t *testing.T) {
	t.Parallel()
	stub := startTestStub(t)
	for _, test := range []struct {
		name string
		c    *Context
		want bool
	}{
		{"the host network", &Context{Stub: stub, Spec: driver.Spec{Network: hostNetwork}}, true},
		{"no stub", &Context{Spec: driver.Spec{Network: hostNetwork}}, false},
	} {
		if got := stubReachable(test.c); got != test.want {
			t.Errorf("%s: reachable = %v", test.name, got)
		}
	}
}

func TestImportedSecretScopeReportsAProjectItCannotName(t *testing.T) {
	t.Parallel()
	c := &Context{TB: t, Root: filepath.Join(t.TempDir(), "absent"), Agent: claudeCodeAgentName, Home: t.TempDir()}
	_, cause := journeyScopeDir(c)
	if cause == nil {
		t.Fatal("the absent project has a scope dir")
	}
	if err := StepAssertImportedSecretScope().Run(c); err == nil || err.Error() != cause.Error() {
		t.Errorf("error %v, want %v", err, cause)
	}
}

func TestKeepingTheHarnessStateDropsOnlyTheHomeSeeds(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	seeds := driver.Seeds{HomeManifest: map[string]string{driver.ClaudeCodeConfigPath: driver.ClaudeCodeSmokeConfig}}
	if err := seeds.Apply(home, ""); err != nil {
		t.Fatal(err)
	}
	if err := StepKeepTheHarnessStateInTheVM().Run(&Context{Home: home}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]any
	if err = json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if _, provisioned := config["home"]; provisioned || config["provision-host-config"] != true {
		t.Errorf("config = %s", data)
	}
}

// A launcher config the step cannot read, decode or write stops it with its
// cause.
func TestKeepingTheHarnessStateReportsALauncherConfigItCannotEdit(t *testing.T) {
	t.Parallel()
	run := func(prepare func(path string)) error {
		home := t.TempDir()
		directory := filepath.Join(home, isolatedConfigDir, launcherConfigDirName)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		prepare(filepath.Join(directory, "config.json"))
		return StepKeepTheHarnessStateInTheVM().Run(&Context{Home: home})
	}
	write := func(content string, mode fs.FileMode) func(string) {
		return func(path string) {
			if err := os.WriteFile(path, []byte(content), mode); err != nil {
				t.Fatal(err)
			}
		}
	}
	err := run(func(string) {})
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "read the launcher config") {
		t.Errorf("absent config: %v", err)
	}
	err = run(write("not JSON", 0o600))
	_, isSyntaxError := errors.AsType[*json.SyntaxError](err)
	if !isSyntaxError || !strings.Contains(err.Error(), "decode the launcher config") {
		t.Errorf("malformed config: %v", err)
	}
	if os.Geteuid() == 0 {
		return // uid 0 writes a read-only file.
	}
	err = run(write("{}", 0o400))
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "write the launcher config") {
		t.Errorf("read-only config: %v", err)
	}
}
