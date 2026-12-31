package journeys

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

const (
	noCoreutilsJourneyName        = "no-coreutils-custom-base"
	noCoreutilsProvisionedPath    = ".journeys/no-coreutils-provisioned.txt"
	noCoreutilsProvisionedText    = "provisioned-without-coreutils"
	noCoreutilsMigratedPath       = "no-coreutils-migrated.txt"
	noCoreutilsMigratedText       = "migrated-without-coreutils"
	noCoreutilsMigrateBindTimeout = 5 * time.Minute
)

// noCoreutilsJourney runs on a custom base that lacks chmod, chown, mkdir, and
// ln. It proves the helper prepares a Docker-enabled VM, provisions a home file
// with its mode and ownership, and that a home-volume migrate still copies the
// file onto the replacement volume through the helper.
var noCoreutilsJourney = Journey{
	Name:              noCoreutilsJourneyName,
	Harnesses:         []string{opencode2AgentName},
	ProjectDockerfile: driver.NoCoreutilsProjectDockerfile,
	Steps: []Step{
		Given(StepOwnDockerProject("no-coreutils")),
		And(StepFreshHome()),
		And(StepSeedHomeManifest(map[string]string{
			noCoreutilsProvisionedPath: noCoreutilsProvisionedText,
		})),
		And(StepConfigureLauncher()),
		When(StepLaunch("shell", "--docker")),
		Then(StepAssertNoCoreutilsBase()),
		When(StepStopVM()),
		And(StepInstallNoCoreutilsProjectDockerfile()),
		When(StepMigrateHomeVolume()),
		Then(StepAssertNoCoreutilsVolumeMigrated()),
	},
}

// StepAssertNoCoreutilsBase waits for the shell in the no-coreutils VM and
// asserts the helper prepared the Docker runtime directories and link, the
// provisioned home file's mode and owner, and wrote a marker into the home.
func StepAssertNoCoreutilsBase() Step {
	return Step{Name: "the no-coreutils base has helper-prepared home and Docker state", Run: func(c *Context) error {
		if err := waitForShellPrompt(c.Session); err != nil {
			return err
		}
		provisioned := `"$HOME/` + noCoreutilsProvisionedPath + `"`
		command := strings.Join([]string{
			`fail() { echo "no-coreutils check failed: $1" >&2; exit 1; }`,
			`for tool in chmod chown mkdir ln; do ` +
				`if command -v "$tool" >/dev/null 2>&1; then fail "unexpected $tool"; fi; done`,
			`test -f ` + provisioned + ` || fail "provisioned file missing"`,
			`value="$(cat ` + provisioned + `)"; test "$value" = ` +
				shellQuote(noCoreutilsProvisionedText) + ` || fail "provisioned content: $value"`,
			`value="$(stat -c %a ` + provisioned + `)"; test "$value" = 600 || fail "provisioned mode: $value"`,
			`value="$(stat -c %U:%G ` + provisioned + `)"; test "$value" = dev:dev || fail "provisioned owner: $value"`,
			`value="$(stat -c %a /opt/agents-sandbox)"; test "$value" = 755 || fail "helper tool root mode: $value"`,
			`value="$(stat -c %U:%G /opt/agents-sandbox)"; test "$value" = root:root || fail "helper tool root owner: $value"`,
			`value="$(stat -c %a /opt/agents-sandbox/libexec)"; test "$value" = 755 || fail "helper ancestor mode: $value"`,
			`value="$(stat -c %U:%G /opt/agents-sandbox/libexec)"; test "$value" = root:root || fail "helper ancestor owner: $value"`,
			`value="$(stat -c %a /opt/agents-sandbox/libexec/agents-sandbox-guest)"; test "$value" = 755 || fail "helper mode: $value"`,
			`value="$(stat -c %U:%G /opt/agents-sandbox/libexec/agents-sandbox-guest)"; test "$value" = root:root || fail "helper owner: $value"`,
			`test -d /run/agents-sandbox/docker || fail "runtime directory missing"`,
			`value="$(stat -c %a /run/agents-sandbox/docker)"; test "$value" = 700 || fail "runtime mode: $value"`,
			`value="$(stat -c %U:%G /run/agents-sandbox/docker)"; test "$value" = dev:dev || fail "runtime owner: $value"`,
			`test -d /var/lib/agents-sandbox/docker || fail "data root missing"`,
			`value="$(stat -c %U:%G /var/lib/agents-sandbox/docker)"; test "$value" = dev:dev || fail "data root owner: $value"`,
			`test -L /var/run/docker.sock || fail "default socket link missing"`,
			`value="$(readlink /var/run/docker.sock)"; test "$value" = /run/agents-sandbox/docker/docker.sock || fail "socket link: $value"`,
			`printf '%s\n' ` + shellQuote(noCoreutilsMigratedText) + ` > "$HOME/` + noCoreutilsMigratedPath + `"`,
		}, "; ")
		code, err := runShellCommand(c.Session, command)
		if err != nil {
			return err
		}
		if code != 0 {
			return fmt.Errorf("the no-coreutils shell check exited %d; output:\n%s", code, c.Session.OutputTail())
		}
		return nil
	}}
}

// StepInstallNoCoreutilsProjectDockerfile restores the journey's custom-base
// Dockerfile after the build helper removed its temporary copy, so the
// following volume command keeps the same custom base instead of reverting to
// the managed one.
func StepInstallNoCoreutilsProjectDockerfile() Step {
	return Step{
		Name: "the no-coreutils project Dockerfile is present for the volume command",
		Run: func(c *Context) error {
			return driver.InstallProjectDockerfile(
				c.Root,
				c.Home,
				c.ProjectDir(),
				driver.NoCoreutilsProjectDockerfile,
			)
		},
	}
}

// StepMigrateHomeVolume runs the launcher's volume migrate command against the
// journey's project, the way the login-home reset step runs volume reset.
func StepMigrateHomeVolume() Step {
	return Step{Name: "the user migrates the home volume", Run: func(c *Context) error {
		ctx, cancel := context.WithTimeout(context.Background(), c.scaled(noCoreutilsMigrateBindTimeout))
		defer cancel()
		command := exec.CommandContext(ctx, c.Binary, "volume", "migrate", "--rm", "--agent", c.Agent)
		command.Dir = c.ProjectDir()
		//testenv:allow the journey launcher runs under the host environment it isolates from
		command.Env = resetCommandEnv(c, os.Environ())
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("migrate the journey home: %w\n%s", err, output)
		}
		return nil
	}}
}

// StepAssertNoCoreutilsVolumeMigrated opens a shell in the replacement volume
// and asserts the migrated marker survived and the base still lacks the four
// commands.
func StepAssertNoCoreutilsVolumeMigrated() Step {
	return AsCheck(
		Step{Name: "the migrated home volume keeps the marker on the no-coreutils base", Run: func(c *Context) error {
			command := `for tool in chmod chown mkdir ln; do ` +
				`command -v "$tool" >/dev/null 2>&1 && exit 1; done; ` +
				`cat "$HOME/` + noCoreutilsMigratedPath + `"`
			code, ses, err := runInShellAside(c, command)
			if err != nil {
				return err
			}
			outputComplete := ses.DrainOutput(c.scaled(worktreeLineTimeout))
			if code != 0 {
				return fmt.Errorf("checking the migrated home exited %d; output: %s", code, ses.OutputTail())
			}
			if !outputComplete {
				return fmt.Errorf(
					"capturing the migrated home check output did not complete; output: %s",
					ses.OutputTail(),
				)
			}
			if !strings.Contains(driver.MarkerText(string(ses.Output())), noCoreutilsMigratedText) {
				return fmt.Errorf("the migrated home lost %q; output: %s", noCoreutilsMigratedText, ses.OutputTail())
			}
			return nil
		}},
	)
}
