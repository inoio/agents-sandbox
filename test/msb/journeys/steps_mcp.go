package journeys

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// StepStartStubOAuthServer starts the stub authorization server with its MCP
// server and declares that server the harness's way (the adapter's MCP
// facts). For a harness that needs TLS it must run before StepSeedStub and
// StepConfigureLauncherEnv, which provision the stub's test CA and point the
// harness at it; it refuses to run after them.
func StepStartStubOAuthServer() Step {
	return Step{
		Name:         "an MCP server behind an OAuth authorization server is declared for the harness",
		hostCallback: true,
		Run: func(c *Context) error {
			mcp, err := mcpFacts(c)
			if err != nil {
				return err
			}
			if mcp.TLS && c.Stub != nil {
				return errors.New("start the stub OAuth server before seeding the home and the launcher env, " +
					"so they provision its test CA")
			}
			if mcp.PinsCallbackPort {
				port, portErr := freeLoopbackCallbackPort()
				if portErr != nil {
					// gomutants:disable-next-line BRANCH_IF reason="freeLoopbackCallbackPort fails only when every host loopback probe fails"
					return portErr
				}
				c.OAuthCallbackPort = port
			}
			stub, err := StartStubOAuthServer(c.TB, mcp.TLS)
			if err != nil {
				return err
			}
			c.OAuth = stub
			return declareMCPServer(c, mcp, stub.MCPURL())
		},
	}
}

// freeLoopbackCallbackPort returns a non-privileged port free on the host's
// IPv4 loopback and, where the host has one, its IPv6 loopback, so the
// launcher's callback forwarder can bind both after the harness starts its
// listener inside the VM.
var (
	probeFreeLoopbackCallbackPort = probeHostLoopbackCallbackPort
	listenLoopback                = func(address string) (net.Listener, error) {
		//testenv:allow the probe binds a real host loopback listener to find a free port
		return new(net.ListenConfig).Listen(context.Background(), "tcp", address)
	}
)

func freeLoopbackCallbackPort() (int, error) {
	var lastErr error
	for range 8 {
		port, err := probeFreeLoopbackCallbackPort()
		if err == nil {
			return port, nil
		}
		lastErr = err
	}
	return 0, fmt.Errorf("find a free host loopback callback port: %w", lastErr)
}

func probeHostLoopbackCallbackPort() (int, error) {
	ipv4, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("listen on the host's IPv4 loopback: %w", err)
	}
	defer ipv4.Close()
	_, portText, err := net.SplitHostPort(ipv4.Addr().String())
	if err != nil {
		return 0, fmt.Errorf("resolve the probed callback port: %w", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return 0, fmt.Errorf("resolve the probed callback port: %w", err)
	}
	ipv6, err := listenLoopback(net.JoinHostPort("::1", portText))
	switch {
	case err == nil:
		_ = ipv6.Close()
	case errors.Is(err, syscall.EADDRINUSE):
		return 0, fmt.Errorf("port %d is not free on the host's IPv6 loopback: %w", port, err)
	default:
		// No IPv6 loopback on this host: the host forwarder then binds IPv4 only.
	}
	return port, nil
}

// seedAgentConfigFiles writes launcher agent-config-dir files into the
// journey's agent config dir, the same way declareMCPServer and
// StepConfigureLauncherEnv seed them.
func seedAgentConfigFiles(c *Context, files map[string]string) error {
	if len(files) == 0 {
		return nil
	}
	profile, ok := agent.Lookup(c.Agent)
	if !ok {
		return fmt.Errorf("unknown agent %q", c.Agent)
	}
	return driver.SeedAgentSnippets(c.Home, profile.ConfigDirName(), files)
}

// declareMCPServer declares the stub MCP server at url the harness's way: its
// launcher snippets, launcher files, and project files (the adapter's MCP
// facts).
func declareMCPServer(c *Context, mcp MCPFacts, url string) error {
	if mcp.Snippets != nil {
		if err := seedAgentConfigFiles(c, mcp.Snippets(stubMCPServerName, url)); err != nil {
			return err
		}
	}
	if mcp.LauncherFiles != nil {
		if err := seedAgentConfigFiles(c, mcp.LauncherFiles(stubMCPServerName, url)); err != nil {
			return err
		}
	}
	if mcp.ProjectFiles == nil {
		return nil
	}
	for rel, content := range mcp.ProjectFiles(stubMCPServerName, url) {
		if err := writeProjectFile(c.ProjectDir(), rel, content); err != nil {
			return err
		}
	}
	return nil
}

// writeProjectFile writes content to rel under the project dir.
func writeProjectFile(project, rel, content string) error {
	path := filepath.Join(project, rel)
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the mode of a test project's file is no contract; the harness only reads it"
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create the dir for %s: %w", path, err)
	}
	// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT reason="the mode of a test project's file is no contract; the harness only reads it"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

// mcpFacts returns the harness's MCP facts, or an error naming a harness the
// MCP sign-in journey cannot cover yet.
func mcpFacts(c *Context) (MCPFacts, error) {
	if c.Harness.MCP == nil {
		return MCPFacts{}, fmt.Errorf("the %s adapter declares no MCP facts", c.Agent)
	}
	return *c.Harness.MCP, nil
}

// StepLaunchMCPLogin starts the harness's sign-in to the stub's MCP server:
// the adapter's MCP.LoginArgs under `agents-sandbox run`, or its
// MCP.LoginCommand typed into `agents-sandbox shell`.
func StepLaunchMCPLogin() Step {
	return Step{
		Name:         "the user signs the harness in to the MCP server",
		hostCallback: true,
		Run: func(c *Context) error {
			mcp, err := mcpFacts(c)
			if err != nil {
				return err
			}
			if mcp.LoginCommand == nil {
				launchClient(c, []string{runCommand}, mcp.LoginArgs(stubMCPServerName))
				return nil
			}
			return launchShellCommand(c, mcp.LoginCommand(stubMCPServerName))
		},
	}
}

// shellPromptTimeout bounds the wait for the shell prompt, which includes a
// boot of the stopped or new project VM.
// gomutants:disable-next-line INTEGER_INCREMENT,INTEGER_DECREMENT,ARITHMETIC_BASE reason="a ceiling on a VM boot, not a contract; no unit test can wait it out"
const shellPromptTimeout = 2 * time.Minute

// shellPromptMarker is part of the VM shell's prompt (dev@<vm>), which shows
// once the shell reads input.
const shellPromptMarker = "dev@"

// StepAssertClaudeMCPListShowsServer runs `claude mcp list` in the journey's
// VM and checks the launcher-configured server is listed.
func StepAssertClaudeMCPListShowsServer() Step {
	return AsCheck(Step{Name: "claude mcp list shows the launcher's MCP server", Run: func(c *Context) error {
		code, ses, outputComplete, err := runCleanupShell(c, "claude mcp list", runShellCommand)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("claude mcp list exited %d; output: %s", code, ses.OutputTail())
		}
		if !outputComplete {
			return fmt.Errorf("claude mcp list output did not finish draining; output: %s", ses.OutputTail())
		}
		output := driver.MarkerText(string(ses.Output()))
		if !strings.Contains(output, stubMCPServerName) {
			return fmt.Errorf("claude mcp list did not show %q; output: %s", stubMCPServerName, ses.OutputTail())
		}
		return nil
	}})
}

// StepAssertMCPLoginCompleted checks the MCP sign-in finished: the login
// command exited 0 and the stub's token endpoint issued a token, which it does
// only for a code whose PKCE verifier matches.
func StepAssertMCPLoginCompleted() Step {
	return Step{
		Name:         "the MCP sign-in completes with a token exchange in the VM",
		hostCallback: true,
		Run: func(c *Context) error {
			if c.OAuth == nil {
				return errors.New("no stub authorization server on the context")
			}
			ses, err := session(c)
			if err != nil {
				return err
			}
			code, err := ses.WaitExit(c.scaled(loginExitTimeout))
			if err != nil {
				return err
			}
			if code != 0 {
				return fmt.Errorf("the MCP sign-in exited %d; output: %s", code, ses.OutputTail())
			}
			if len(c.OAuth.Issued()) == 0 {
				return fmt.Errorf("the stub issued no token (requests: %+v)", c.OAuth.Requests())
			}
			// Keep the sign-in's token identities; the request history is reset
			// after the VM has stopped, before testing their persisted use.
			c.SignInTokens = c.OAuth.Issued()
			return nil
		},
	}
}

// StepResetMCPCalls runs after stopping the VM, so neither the login itself nor
// a daemon request before shutdown can satisfy the post-restart assertion.
func StepResetMCPCalls() Step {
	return Step{Name: "only MCP calls after the VM stop count as persistence evidence", Run: func(c *Context) error {
		if c.OAuth == nil || len(c.SignInTokens) == 0 {
			return errors.New("no completed MCP sign-in on the context")
		}
		c.OAuth.ResetAuthorizedMCPCalls()
		return nil
	}}
}

// mcpCallTimeout bounds how long the harness may take to call its MCP server
// after it started.
const mcpCallTimeout = 30 * time.Second

// StepCallMCPServer connects explicitly when a harness's cached catalogue makes
// its normal startup lazy. The next assertion still requires a real request
// authenticated with the sign-in's token after the VM stop.
func StepCallMCPServer() Step {
	return Step{Name: "the harness checks the MCP connection when startup is lazy", Run: func(c *Context) error {
		mcp, err := mcpFacts(c)
		if err != nil {
			return err
		}
		if mcp.CallPrompt == nil {
			return nil
		}
		ses, err := session(c)
		if err != nil {
			return err
		}
		if err = typeForSubmit(
			ses,
			mcp.CallPrompt(stubMCPServerName),
			promptTypeAttempts,
			c.scaled(promptEchoWait),
		); err != nil {
			return fmt.Errorf("type the MCP connection command: %w", err)
		}
		return ses.Write([]byte("\r"))
	}}
}

// StepAssertMCPCalledWithToken checks that, after the sign-in completed, the
// restarted harness called the stub's MCP server with a token the sign-in issued: the
// stored MCP login is in use, not a later login or refresh.
func StepAssertMCPCalledWithToken() Step {
	return AsCheck(Step{Name: "the harness calls the MCP server with the sign-in's token", Run: func(c *Context) error {
		if c.OAuth == nil || len(c.SignInTokens) == 0 {
			return errors.New("no completed MCP sign-in on the context")
		}
		return pollUntil(c.scaled(mcpCallTimeout), stubPollInterval, func() (bool, error) {
			return slices.ContainsFunc(c.OAuth.AuthorizedMCPCalls(), func(token string) bool {
				return slices.Contains(c.SignInTokens, token)
			}), nil
		}, func() error {
			return fmt.Errorf(
				"no MCP call carried the sign-in's token %v (calls with issued tokens: %v; requests: %+v)",
				c.SignInTokens,
				c.OAuth.AuthorizedMCPCalls(),
				c.OAuth.Requests(),
			)
		})
	}})
}
