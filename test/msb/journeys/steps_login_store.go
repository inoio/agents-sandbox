package journeys

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const renewingLoginStore = `{"tokens":{"refresh_token":"journeys-renewing-login"}}`

const (
	oldHomeSentinelPath    = guestHome + "/.agents-sandbox-old-home-sentinel"
	oldHomeSentinelContent = "strict-save-restart-old-home"
)

// StepAssertRenewingLoginPreserved replaces the static store with a renewing
// login, then provisions again through a second shell client.
func StepAssertRenewingLoginPreserved() Step {
	return AsCheck(Step{Name: "a later renewing login survives provisioning", Run: func(c *Context) error {
		store := exposedLoginKeys[c.Agent]
		if !store.provisioned {
			return nil
		}
		command := "printf '%s\\n' '" + renewingLoginStore + "' > ~/" + store.path
		code, session, err := runInShell(c, command)
		if err != nil || code != 0 {
			return fmt.Errorf("seed the renewing login (exit %d): %w\n%s", code, err, session.OutputTail())
		}
		code, session, err = runInShell(c, "cat ~/"+store.path)
		if err != nil || code != 0 {
			return fmt.Errorf("read the renewing login (exit %d): %w", code, err)
		}
		if !strings.Contains(driver.StripANSI(session.Output()), renewingLoginStore) {
			return fmt.Errorf("provisioning replaced the renewing login:\n%s", session.OutputTail())
		}
		return nil
	}})
}

// StepResetProvisionedLoginHome resets the journey's isolated home volume so
// the next shell must recover its static login store from the host scope.
func StepResetProvisionedLoginHome() Step {
	return Step{Name: "the user resets the provisioned login's home volume", Run: func(c *Context) error {
		if !exposedLoginKeys[c.Agent].provisioned {
			return nil
		}
		if err := StepStopVM().Run(c); err != nil {
			return err
		}
		return StepResetHomeVolume().Run(c)
	}}
}

// StepResetHomeVolume runs volume reset for the stopped journey VM. Restart
// journeys verify the replacement home instead of trusting the command's exit.
func StepResetHomeVolume() Step {
	return Step{Name: "the user resets the home volume", Run: func(c *Context) error {
		ctx, cancel := context.WithTimeout(context.Background(), c.scaled(vmStopTimeout))
		defer cancel()
		output, err := driver.RunCombinedOutput(func() *exec.Cmd {
			command := exec.CommandContext(ctx, c.Binary, "volume", "reset", "--rm", "--agent", c.Agent)
			command.Dir = c.ProjectDir()
			//testenv:allow the journey launcher runs under the host environment it isolates from
			command.Env = resetCommandEnv(c, os.Environ())
			return command
		})
		if err != nil {
			return fmt.Errorf("reset the journey home: %w\n%s", err, output)
		}
		return nil
	}}
}

// StepPlantOldHomeSentinel writes and verifies a file in the current VM home,
// so the restart check can distinguish a replacement home from a reused one.
func StepPlantOldHomeSentinel() Step {
	return stepPlantOldHomeSentinelWithRunner(runInShellAside)
}

func stepPlantOldHomeSentinelWithRunner(runShell worktreeShellRunner) Step {
	return Step{Name: "the old home holds a reset sentinel", Run: func(c *Context) error {
		sentinelPath := shellQuote(oldHomeSentinelPath)
		sentinelContent := shellQuote(oldHomeSentinelContent)
		command := "printf '%s\\n' " + sentinelContent + " > " + sentinelPath +
			" && grep -qFx " + sentinelContent + " " + sentinelPath
		return requireShellSuccess(c, runShell, command, "planting and verifying the old-home sentinel")
	}}
}

// resetCommandEnv is the environment for the volume-reset launcher step: the
// isolated env plus the GitHub token, because volume reset seeds the new volume
// from a freshly resolved latest agent release (prepareVolumeOp), so an
// anonymous api.github.com request from a shared CI host fails 403 once the
// unauthenticated limit is exhausted. The token stays host-side — the launcher
// sends it only to api.github.com (driver.WithGitHubToken).
func resetCommandEnv(c *Context, inherited []string) []string {
	return driver.WithGitHubToken(driver.IsolatedEnv(c.Root, c.Home, inherited), inherited)
}
