package journeys

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// StepSeedHomeManifest provisions files through the launcher's `home:` manifest
// and marks the named targets as startup hooks: each runs once when the VM
// boots, before the agent session. It writes the manifest with
// driver.SeedLauncherConfig, then rewrites each hooked target from the plain
// string form to the mapping form with `hook: startup`.
func StepSeedHomeManifest(files map[string]string, hooks ...string) Step {
	return Step{Name: "the launcher provisions home files and a startup hook", Run: func(c *Context) error {
		if err := driver.SeedLauncherConfig(c.Home, files); err != nil {
			// gomutants:disable-next-line BRANCH_IF reason="markHomeManifestHooks re-derives an error from the same unseedable home, so the step fails either way"
			return err
		}
		return markHomeManifestHooks(c.Home, hooks)
	}}
}

// The provider config StepSeedProviderInVM provisions: each file is staged
// below providerStagingDir and copied into place by the hook.
const (
	providerStagingDir = ".journeys/provider"
	providerHookPath   = ".journeys/provider-hook.sh"
)

// StepSeedProviderInVM puts the harness's provider config into the VM home, as
// a user who set it up inside the sandbox would have, for a harness whose config
// file the launcher's home: key refuses (LearnFacts.ProviderConfigInVM): a
// startup hook copies each HostConfig file there unless the home has one. It
// does nothing for other harnesses, whose stub seeds hold the provider. It must
// follow StepSeedStub.
func StepSeedProviderInVM() Step {
	return Step{Name: "the provider is configured inside the VM", Run: func(c *Context) error {
		learn, err := learnFacts(c)
		// gomutants:disable-next-line EXPRESSION_REMOVE reason="without facts learn is the zero value, which takes this branch and returns err either way"
		if err != nil || !learn.ProviderConfigInVM {
			return err
		}
		if c.Stub == nil {
			return errors.New("no stub provider: StepSeedStub must run before StepSeedProviderInVM")
		}
		staged := map[string]string{}
		var targets []string
		for target, content := range learn.HostConfig(c.Stub.Addr()) {
			staged[providerStagingDir+"/"+target] = content
			targets = append(targets, target)
		}
		staged[providerHookPath] = providerHookScript(targets)
		// The manifest is replaced as a whole, so the stub's seeds go in again.
		manifest := stubSeeds(c).Merge(driver.Seeds{HomeManifest: staged}).HomeManifest
		return StepSeedHomeManifest(manifest, providerHookPath).Run(c)
	}}
}

// providerHookScript copies each staged target into the home unless it exists.
func providerHookScript(targets []string) string {
	var script strings.Builder
	script.WriteString("#!/bin/sh\nset -eu\n")
	for _, target := range slices.Sorted(slices.Values(targets)) {
		destination := `"$HOME/"` + shellQuote(target)
		source := `"$HOME/"` + shellQuote(providerStagingDir+"/"+target)
		fmt.Fprintf(&script, "if [ ! -e %[1]s ]; then\n  mkdir -p \"$(dirname %[1]s)\"\n  cp %[2]s %[1]s\nfi\n",
			destination, source)
	}
	return script.String()
}

// markHomeManifestHooks rewrites each target in the isolated launcher config's
// `home:` manifest so it is provisioned and then run at VM startup. The target
// must already hold the plain string form SeedLauncherConfig wrote.
func markHomeManifestHooks(home string, hooks []string) error {
	if len(hooks) == 0 {
		return nil
	}
	path := filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the launcher config %s: %w", path, err)
	}
	var config map[string]json.RawMessage
	if err = json.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("decode the launcher config %s: %w", path, err)
	}
	var manifest map[string]any
	if err = json.Unmarshal(config["home"], &manifest); err != nil {
		return fmt.Errorf("decode the %s home manifest: %w", path, err)
	}
	for _, target := range hooks {
		source, ok := manifest[target]
		if !ok {
			return fmt.Errorf("the home manifest has no target %q to mark as a hook", target)
		}
		manifest[target] = map[string]any{"source": source, "hook": homeHookName}
	}
	// gomutants:disable-next-line BRANCH_IF reason="marshalling a map[string]any of strings cannot fail"
	if config["home"], err = json.Marshal(manifest); err != nil {
		return err
	}
	// gomutants:disable-next-line BRANCH_IF reason="marshalling a map[string]json.RawMessage cannot fail"
	if data, err = json.Marshal(config); err != nil {
		return err
	}
	// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="the mode of a seeded launcher config is not a contract; the launcher only reads it"
	return os.WriteFile(path, data, 0o600)
}

// homeHookName is the only hook value the launcher accepts.
const homeHookName = "startup"

// StepAssertHookOutput check the hook's own output reached the session, which
// the launcher streams as the hook runs. It is a text check, so it is a check
// rather than an action: the hook's real effect is asserted from the workspace.
func StepAssertHookOutput(marker string) Step {
	return AsCheck(Step{Name: "the launcher streams the startup hook's output", Run: func(c *Context) error {
		ses, err := session(c)
		if err != nil {
			return err
		}
		if !strings.Contains(driver.MarkerText(string(ses.Output())), driver.MarkerText(marker)) {
			return errors.New("the hook's output did not reach the session")
		}
		return nil
	}})
}
