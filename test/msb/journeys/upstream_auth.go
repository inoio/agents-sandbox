package journeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/inoio/agents-sandbox/internal/firstrun"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// upstreamAuth is one harness's host setup whose key the strict import turns
// into a secret, and what the provider must then receive.
type upstreamAuth struct {
	// host is the provider the key is imported for, which the stub stands in for.
	host string
	// header carries the key, behind prefix.
	header, prefix string
	// headerFields are the headers the imported secret is limited to.
	headerFields []string
	// envVar names the imported secret and value is the synthetic key.
	envVar, value string
	// vmConfigPath is the config the launcher manages in the VM's home, and
	// vmConfigReference what it names the key by.
	vmConfigPath, vmConfigReference string
	// hostConfig is the host setup the import reads.
	hostConfig func(*Context) (map[string]string, error)
	// hostEnv are the host variables that setup refers to.
	hostEnv map[string]string
	// dialog answers the import's questions, up to the running harness.
	dialog func() []Step
}

// The synthetic keys and hosts of the imported-key journey.
const (
	upstreamOpenCodeKey  = "sk-ant-journeysUpstreamOpenCodeNeverReal0123"
	upstreamCodexEnvVar  = "JOURNEYS_OPENAI_KEY"
	upstreamCodexKey     = "sk-journeysUpstreamCodexNeverReal0123"
	upstreamCodexHost    = "api.openai.com"
	upstreamCodexID      = "journeys-openai"
	upstreamAnthropicVar = "ANTHROPIC_API_KEY"
)

// upstreamAuths are the harnesses the imported-key journey drives.
var upstreamAuths = map[string]upstreamAuth{
	opencode2AgentName: {
		host:              claudeSeedKeyHost,
		header:            "x-api-key",
		headerFields:      []string{"api-key", "authorization", "x-api-key", "x-goog-api-key"},
		envVar:            upstreamAnthropicVar,
		value:             upstreamOpenCodeKey,
		vmConfigPath:      opencodeHostConfigRelPath,
		vmConfigReference: envsecret.PlaceholderFor(upstreamAnthropicVar),
		hostConfig: func(*Context) (map[string]string, error) {
			return map[string]string{opencodeHostConfigRelPath: `{
  "provider": {"anthropic": {"options": {"apiKey": "` + upstreamOpenCodeKey + `"}}},
  "model": "anthropic/claude-sonnet-4-5"
}
`}, nil
		},
		dialog: func() []Step {
			return []Step{
				StepAcceptImportSummary("model", "stored as a secret for "+claudeSeedKeyHost),
				StepExitHarnessSetup(),
			}
		},
	},
	claudeCodeAgentName: {
		host:              claudeSeedKeyHost,
		header:            "x-api-key",
		headerFields:      []string{"x-api-key"},
		envVar:            claudeSeedKeyEnvVar,
		value:             claudeSeedKeyValue,
		vmConfigPath:      claudeSeedSettingsRelPath,
		vmConfigReference: envsecret.PlaceholderFor(claudeSeedKeyEnvVar),
		hostConfig: func(c *Context) (map[string]string, error) {
			return c.Harness.Learn.HostConfig(""), nil
		},
		dialog: func() []Step {
			return []Step{
				StepAcceptImportSummary("model", "stored as a secret for "+claudeSeedKeyHost),
				StepExitHarnessSetup(),
				StepAssertEnvKeyTakenWithoutAsking(),
			}
		},
	},
	codexAgentName: {
		host:         upstreamCodexHost,
		header:       "authorization",
		prefix:       "Bearer ",
		headerFields: []string{"authorization"},
		envVar:       upstreamCodexEnvVar,
		value:        upstreamCodexKey,
		vmConfigPath: codexSeedConfigRelPath,
		// codex's config names the variable that holds the placeholder.
		vmConfigReference: upstreamCodexEnvVar,
		hostConfig: func(*Context) (map[string]string, error) {
			return map[string]string{codexSeedConfigRelPath: `model = "` + stubProviderModel + `"
model_provider = "` + upstreamCodexID + `"

[model_providers.` + upstreamCodexID + `]
name = "OpenAI through a key variable"
base_url = "https://` + upstreamCodexHost + `/v1"
wire_api = "responses"
env_key = "` + upstreamCodexEnvVar + `"
`}, nil
		},
		hostEnv: map[string]string{upstreamCodexEnvVar: upstreamCodexKey},
		dialog: func() []Step {
			return []Step{
				stepAssertSecretOffer(
					upstreamCodexEnvVar+" -> "+upstreamCodexHost+" (authorization header only)", upstreamCodexKey),
				StepAcceptSecretOffer(),
				StepAcceptImportSummary("model_provider"),
				// The provider's id is the user's own, so its host is not reviewed
				// for it.
				StepTakeOverEndpoint(func(*Context) (string, error) { return upstreamCodexHost, nil }),
			}
		},
	},
}

// importedKeyUpstreamJourney proves that the secret the strict import (#1227)
// creates authenticates at the provider (#1454): the harness, set up from the
// host's config, sends a turn to the provider's real host name, microsandbox
// terminates its TLS and substitutes the key, and a stub standing in for the
// provider receives the key in the provider's header. The VM holds only the
// placeholder.
//
// Nothing reaches the real provider. The session that follows the import runs
// under hostNetwork, which the provider's host is outside of. A later run's
// outbound proxy is the journey's own, which only ever connects to the stub, and
// the runtime trusts no root but the stub's test CA, so a connection that missed
// the proxy would fail its handshake before any request.
var importedKeyUpstreamJourney = Journey{
	Name:      "imported-key-upstream",
	Harnesses: []string{opencode2AgentName, claudeCodeAgentName, codexAgentName},
	Network:   hostNetwork,
	LearnMode: true,
	Steps: []Step{
		Given(StepOwnProject("upstreamauth")),
		And(StepFreshHome()),
		And(StepSeedProviderStandIn()),
		And(StepEnableLearnMode()),
		And(StepEnableStrictConfigTransfer()),
		And(StepSeedUpstreamHostSetup()),
		When(StepLaunch("run")),
		Then(StepAssertFirstRunOffered(firstrun.ChoiceLearnFromHost)),
		When(StepChooseFirstRun(firstrun.ChoiceLearnFromHost)),
		When(StepAcceptHostCopyGate()),
		And(StepAnswerUpstreamImport()),
		And(StepAnswerHomeVolumeOffer()),
		Then(StepWaitReady()),
		And(StepAssertImportedSecretScope()),
		When(StepQuit()),
		And(StepChooseExit(exitSaveAllKey)),
		And(StepStopVM()),
		// The session that follows the import is a learning session, whose
		// observation proxy takes the outbound proxy's place, so the turn is sent
		// by a later, ordinary run.
		And(StepLetTheSandboxReachPublicHosts()),
		And(StepKeepTheHarnessStateInTheVM()),
		And(StepLaunch("run")),
		Then(StepWaitReady()),
		And(StepAssertVMHoldsOnlyTheImportedPlaceholder()),
		And(StepAssertVMConfigHoldsNoImportedKey()),
		When(StepSendPrompt("journeys imported key turn")),
		Then(StepAssertReplyShown()),
		And(StepAssertImportedKeyReachedProvider()),
		And(StepAssertImportedCredentialAbsentFromVM()),
	},
}

// StepLetTheSandboxReachPublicHosts widens the network of the later runs to the
// public profile, which the provider's host is in. Until then it is out of the
// VM's reach.
func StepLetTheSandboxReachPublicHosts() Step {
	return Step{Name: "later runs may reach public hosts", Run: func(c *Context) error {
		c.Spec.Network = driver.PublicNetwork
		return nil
	}}
}

// StepKeepTheHarnessStateInTheVM ends the provisioning of the harness's startup
// seeds as `home:` files. The launcher writes those again for every client that
// attaches, over what the harness recorded there since. The env-key approval is
// not at stake in those seeds: the launcher pre-approves the placeholder within
// its own provisioning of claude-code's state file, and it never rewrites an
// answer claude-code stored there.
func StepKeepTheHarnessStateInTheVM() Step {
	return Step{Name: "the harness's state is no longer provisioned from the host", Run: func(c *Context) error {
		path := filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName, "config.json")
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read the launcher config: %w", err)
		}
		var config map[string]json.RawMessage
		if err = json.Unmarshal(data, &config); err != nil {
			return fmt.Errorf("decode the launcher config: %w", err)
		}
		delete(config, "home")
		data, err = json.Marshal(config)
		// gomutants:disable-next-line BRANCH_IF reason="marshalling a map[string]json.RawMessage cannot fail"
		if err != nil {
			return fmt.Errorf("encode the launcher config: %w", err)
		}
		// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the file exists, so the write keeps its mode"
		if err = os.WriteFile(path, data, 0o600); err != nil {
			return fmt.Errorf("write the launcher config: %w", err)
		}
		return nil
	}}
}

// runSteps runs the steps of a harness's dialog.
func runSteps(c *Context, dialog func() []Step) error {
	for _, step := range dialog() {
		if err := step.Run(c); err != nil {
			return fmt.Errorf("%s: %w", step.Name, err)
		}
	}
	return nil
}

// upstreamAuthFor is the context's harness's setup.
func upstreamAuthFor(c *Context) (upstreamAuth, error) {
	facts, ok := upstreamAuths[c.Agent]
	if !ok {
		return upstreamAuth{}, fmt.Errorf("the imported-key journey has no setup for %s", c.Agent)
	}
	return facts, nil
}

// The host variables that confine the runtime: the roots it verifies upstream
// TLS against, its outbound proxy, and its resolver.
const (
	upstreamCAEnv            = "SSL_CERT_FILE"
	upstreamCADirEnv         = "SSL_CERT_DIR"
	upstreamProxyProtocolEnv = "AGENTS_SANDBOX_NETWORK_PROXY_PROTOCOL"
	upstreamProxyAddressEnv  = "AGENTS_SANDBOX_NETWORK_PROXY_ADDRESS"
	upstreamDNSServersEnv    = "AGENTS_SANDBOX_NETWORK_DNS_SERVERS"
)

// StepSeedProviderStandIn starts a TLS stub under the provider's host name, a
// proxy that leads there and a resolver that knows the name, and points the
// launcher's runtime at them. The VM gets neither the stub's CA nor its address:
// it dials the provider.
func StepSeedProviderStandIn() Step {
	return Step{
		Name: "a stub stands in for the provider, and the sandbox reaches nothing else",
		Run: func(c *Context) error {
			facts, err := upstreamAuthFor(c)
			if err != nil {
				return err
			}
			provider, err := startProviderStandIn(c.TB, facts.host)
			// gomutants:disable-next-line BRANCH_IF reason="fails only on a broken system random source or a refused loopback port, which a test cannot provoke"
			if err != nil {
				return err
			}
			c.Stub = provider
			proxy, err := startStandInProxy(c.TB, provider)
			// gomutants:disable-next-line BRANCH_IF reason="a started stub has a readable address, and a refused loopback port cannot be provoked"
			if err != nil {
				return err
			}
			resolver, err := startDNSStub(c.TB, facts.host)
			// gomutants:disable-next-line BRANCH_IF reason="a refused loopback port cannot be provoked"
			if err != nil {
				return err
			}
			if err = (driver.Seeds{HomeManifest: c.Spec.Seeds.HomeManifest}).Apply(c.Home, ""); err != nil {
				return fmt.Errorf("seed the home: %w", err)
			}
			trust, err := writeStandInTrust(c.Home, provider.CAPEM())
			if err != nil {
				return err
			}
			c.setHostEnv(upstreamCAEnv, trust.file)
			c.setHostEnv(upstreamCADirEnv, trust.directory)
			c.setHostEnv(upstreamProxyProtocolEnv, "http-connect")
			c.setHostEnv(upstreamProxyAddressEnv, proxy)
			c.setHostEnv(upstreamDNSServersEnv, resolver)
			return nil
		},
	}
}

// startProviderStandIn serves the stub over TLS with a certificate for host.
func startProviderStandIn(tb driver.TB, host string) (StubProvider, error) {
	certificates, err := newStubTLS(host)
	// gomutants:disable-next-line BRANCH_IF reason="newStubTLS fails only on a broken system random source, which a test cannot provoke"
	if err != nil {
		return nil, err
	}
	return startStubProvider(tb, stubLoopback, "https://"+host, certificates)
}

// startStandInProxy starts the proxy that leads to the stub's listener.
func startStandInProxy(tb driver.TB, provider StubProvider) (string, error) {
	address, err := url.Parse(provider.Addr())
	if err != nil {
		return "", fmt.Errorf("read the stub's address: %w", err)
	}
	return startConnectProxy(tb, net.JoinHostPort(stubLoopback, address.Port()))
}

type standInTrust struct{ file, directory string }

// writeStandInTrust writes the only root the runtime is to trust: the stub's CA
// as a file, beside an empty certificate directory.
func writeStandInTrust(home string, caPEM []byte) (standInTrust, error) {
	trust := standInTrust{
		file:      filepath.Join(home, "stand-in-ca.pem"),
		directory: filepath.Join(home, "stand-in-certs"),
	}
	if err := os.WriteFile(trust.file, caPEM, 0o600); err != nil {
		return standInTrust{}, fmt.Errorf("write the stand-in CA: %w", err)
	}
	if err := os.MkdirAll(trust.directory, 0o700); err != nil {
		return standInTrust{}, fmt.Errorf("create the empty certificate directory: %w", err)
	}
	return trust, nil
}

// StepSeedUpstreamHostSetup writes the harness's host config and sets the host
// variables it refers to.
func StepSeedUpstreamHostSetup() Step {
	return Step{Name: "the host holds a config with a provider key", Run: func(c *Context) error {
		facts, err := upstreamAuthFor(c)
		if err != nil {
			return err
		}
		for name, value := range facts.hostEnv {
			c.setHostEnv(name, value)
		}
		return StepSeedHostConfig(facts.hostConfig).Run(c)
	}}
}

// StepAnswerUpstreamImport answers the harness's import questions.
func StepAnswerUpstreamImport() Step {
	return Step{Name: "the user accepts what the import asks", Run: func(c *Context) error {
		facts, err := upstreamAuthFor(c)
		if err != nil {
			return err
		}
		return runSteps(c, facts.dialog)
	}}
}

// StepAssertImportedSecretScope asserts the import scoped the key to the
// provider's host and headers.
func StepAssertImportedSecretScope() Step {
	return AsCheck(
		Step{Name: "the imported secret is limited to the provider's host and headers", Run: func(c *Context) error {
			facts, err := upstreamAuthFor(c)
			if err != nil {
				return err
			}
			dir, err := journeyScopeDir(c)
			if err != nil {
				return err
			}
			return assertSecretScope(dir, scopeExpectation{
				envVar:       facts.envVar,
				value:        facts.value,
				hosts:        []string{facts.host},
				headerFields: facts.headerFields,
			})
		}},
	)
}

// StepAssertVMHoldsOnlyTheImportedPlaceholder asserts the VM's variable for the
// imported secret does not hold the key.
func StepAssertVMHoldsOnlyTheImportedPlaceholder() Step {
	return AsCheck(
		Step{Name: "the VM's variable for the secret holds a value other than the key", Run: func(c *Context) error {
			facts, err := upstreamAuthFor(c)
			if err != nil {
				return err
			}
			return StepAssertVMHoldsOnlyAPlaceholderFor(facts.envVar, facts.value).Run(c)
		}},
	)
}

// StepAssertVMConfigHoldsNoImportedKey asserts the config the harness reads in
// the VM names the key by reference, and neither the VM's home nor its system
// config holds the key itself. A config that kept the key would authenticate
// without any substitution.
func StepAssertVMConfigHoldsNoImportedKey() Step {
	return stepAssertVMConfigHoldsNoImportedKeyWithRunner(runInShellAsideWithoutHistory)
}

func stepAssertVMConfigHoldsNoImportedKeyWithRunner(runShell worktreeShellRunner) Step {
	return AsCheck(
		Step{
			Name: "the VM's config names the key by reference and nothing there holds it",
			Run: func(c *Context) error {
				facts, err := upstreamAuthFor(c)
				if err != nil {
					return err
				}
				managed := "~/" + facts.vmConfigPath
				var command strings.Builder
				fmt.Fprintf(&command, `test -f %s && grep -qF -e %s %s || exit 1
if grep -rqF -D skip -e %s "$HOME" 2>/dev/null; then
  printf '%%s\n' 'host credential found in VM home or system config' >&2
  exit 1
else
  scanStatus=$?
  if [ "$scanStatus" -ne 1 ]; then
    printf '%%s\n' 'could not scan VM home for host credentials' >&2
    exit 2
  fi
fi
for scanPath in /etc/claude-code /etc/codex; do
  if [ -d "$scanPath" ] || [ -f "$scanPath" ]; then
    if grep -rqF -D skip -e %s "$scanPath" 2>/dev/null; then
      printf '%%s\n' 'host credential found in VM home or system config' >&2
      exit 1
    else
      scanStatus=$?
      if [ "$scanStatus" -ne 1 ]; then
        printf '%%s\n' 'could not scan VM system config for host credentials' >&2
        exit 2
      fi
    fi
  fi
done
`, managed, shellQuote(facts.vmConfigReference), managed, shellQuote(facts.value), shellQuote(facts.value))
				commandText := command.String()
				code, ses, err := runShell(c, commandText)
				if err != nil {
					return err
				}
				if code != 0 {
					return fmt.Errorf("%s in the VM lacks %q, or the VM holds the key (exit %d): %s",
						managed, facts.vmConfigReference, code, ses.OutputTail())
				}
				return nil
			},
		},
	)
}

// StepAssertImportedCredentialAbsentFromVM checks the VM home and environment
// after the authenticated turn for the value the strict import read from the
// host.
func StepAssertImportedCredentialAbsentFromVM() Step {
	return stepAssertImportedCredentialAbsentFromVMWithRunner(runInShellAsideWithoutHistory)
}

func stepAssertImportedCredentialAbsentFromVMWithRunner(runShell worktreeShellRunner) Step {
	return AsCheck(Step{
		Name: "the VM home and environment hold no copy of the imported host credential",
		Run: func(c *Context) error {
			facts, err := upstreamAuthFor(c)
			if err != nil {
				return err
			}
			command, err := hostCredentialAbsenceCommand([]string{facts.value})
			if err != nil {
				return err
			}
			code, session, err := runShell(c, command)
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf(
					"the VM home or environment holds the imported host credential, or could not be scanned (exit %d): %s",
					code,
					session.OutputTail(),
				)
			}
			return nil
		},
	})
}

func hostCredentialAbsenceCommand(values []string) (string, error) {
	if len(values) == 0 {
		return "", errors.New("no host credential values to scan")
	}
	var command strings.Builder
	for _, value := range values {
		if value == "" {
			return "", errors.New("a host credential value is empty")
		}
		quotedValue := shellQuote(value)
		fmt.Fprintf(&command, `if grep -rqF -D skip -e %s "$HOME" 2>/dev/null; then
  printf '%%s\n' 'host credential found in VM home' >&2
  exit 1
else
  scanStatus=$?
  if [ "$scanStatus" -ne 1 ]; then
    printf '%%s\n' 'could not scan VM home for host credentials' >&2
    exit 2
  fi
fi
environment=$(env)
scanStatus=$?
if [ "$scanStatus" -ne 0 ]; then
  printf '%%s\n' 'could not scan VM environment for host credentials' >&2
  exit 2
fi
case "$environment" in
  *%s*)
  printf '%%s\n' 'host credential found in VM environment' >&2
  exit 1
  ;;
esac
`, quotedValue, quotedValue)
	}
	return command.String(), nil
}

// StepAssertImportedKeyReachedProvider asserts every turn reached the
// provider's host authenticated with the key.
func StepAssertImportedKeyReachedProvider() Step {
	return AsCheck(
		Step{
			Name: "the provider's host receives the turn with the real key in its header",
			Run: func(c *Context) error {
				facts, err := upstreamAuthFor(c)
				if err != nil {
					return err
				}
				if c.Stub == nil {
					return errors.New("no stub provider on the context; seed it first")
				}
				return importedKeyProblem(c.Stub.Requests(), facts)
			},
		},
	)
}

// importedKeyProblem reports what the turns the stub received get wrong. Model
// probes and side requests are no evidence, and one bad turn fails them all.
func importedKeyProblem(requests []StubRequest, facts upstreamAuth) error {
	turned := false
	for _, request := range requests {
		if !isTurnRequest(request) {
			continue
		}
		turned = true
		switch {
		case !request.TLS || request.ServerName != facts.host || request.Host != facts.host:
			return fmt.Errorf("a turn did not arrive over TLS for %s (server name %q, host %q)",
				facts.host, request.ServerName, request.Host)
		case request.HasCredential(facts.header, facts.prefix+envsecret.PlaceholderFor(facts.envVar)),
			request.HasCredential(facts.header, facts.prefix+"$MSB_"+facts.envVar):
			return errors.New("the provider received the placeholder: the secret was not substituted")
		case !request.HasCredential(facts.header, facts.prefix+facts.value):
			return fmt.Errorf("a turn carried no %s header with the key (value withheld)", facts.header)
		}
	}
	if !turned {
		return errors.New("no model turn reached the provider stub")
	}
	return nil
}
