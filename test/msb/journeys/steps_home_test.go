package journeys

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStepSeedHomeManifestWritesFilesAndMarksTheHook(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	const plain = ".journeys/plain.txt"
	const hook = ".journeys/hook.sh"
	err := StepSeedHomeManifest(map[string]string{
		plain: "plain-content",
		hook:  "#!/bin/sh\necho hi\n",
	}, hook).Run(&Context{TB: t, Home: home})
	if err != nil {
		t.Fatal(err)
	}

	for target, want := range map[string]string{plain: "plain-content", hook: "#!/bin/sh\necho hi\n"} {
		seed, err := os.ReadFile(filepath.Join(home, "seed", target))
		if err != nil || string(seed) != want {
			t.Errorf("seed %q = %q (%v), want %q", target, seed, err, want)
		}
	}

	config := launcherConfigManifest(t, home)
	if got, ok := config[plain].(string); !ok || !strings.Contains(got, plain) {
		t.Errorf("plain manifest entry = %#v, want a plain source path", config[plain])
	}
	entry, ok := config[hook].(map[string]any)
	if !ok {
		t.Fatalf("hook manifest entry = %#v, want the mapping form", config[hook])
	}
	if entry["hook"] != "startup" || entry["source"] == "" {
		t.Errorf("hook manifest entry = %#v, want hook=startup with a source", entry)
	}
}

func TestStepSeedHomeManifestRequiresTheHookedTargetToBeProvisioned(t *testing.T) {
	t.Parallel()
	err := StepSeedHomeManifest(
		map[string]string{".journeys/plain.txt": "x"},
		".journeys/absent.sh",
	).Run(&Context{TB: t, Home: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "no target") {
		t.Fatalf("error = %v, want the missing hooked target named", err)
	}
}

func TestMarkHomeManifestHooksReportsAMissingMalformedOrUnusableConfig(t *testing.T) {
	t.Parallel()
	const launcher = "config/agents-sandbox/config.json"
	cases := map[string]struct {
		config   string
		wantText string
		wantErr  error
	}{
		"no launcher config": {wantText: "read the launcher config", wantErr: fs.ErrNotExist},
		"malformed JSON":     {config: `{`, wantText: "decode the launcher config"},
		"a bad home value":   {config: `{"home":5}`, wantText: "home manifest"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			path := filepath.Join(home, launcher)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatal(err)
			}
			if tc.config != "" {
				if err := os.WriteFile(path, []byte(tc.config), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := markHomeManifestHooks(home, []string{".journeys/hook.sh"})
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("error = %v, want text %q", err, tc.wantText)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want the %v cause preserved", err, tc.wantErr)
			}
			if errors.Unwrap(err) == nil {
				t.Fatalf("error = %v, want its cause wrapped", err)
			}
		})
	}
	if err := markHomeManifestHooks(t.TempDir(), nil); err != nil {
		t.Fatalf("no hooks: %v, want a no-op", err)
	}
}

func TestStepSeedHomeManifestReportsAHomeItCannotSeed(t *testing.T) {
	t.Parallel()
	notADirectory := filepath.Join(t.TempDir(), "home")
	if err := os.WriteFile(notADirectory, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	err := StepSeedHomeManifest(map[string]string{".journeys/hook.sh": "#!/bin/sh\n"}).
		Run(&Context{TB: t, Home: notADirectory})
	if err == nil {
		t.Fatal("a home that is a file: got nil error")
	}
}

// launcherConfigManifest decodes the isolated launcher config's home manifest.
func launcherConfigManifest(t *testing.T, home string) map[string]any {
	t.Helper()
	path := filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Home map[string]any `json:"home"`
	}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	return config.Home
}

// The hook writes the harness's config into the VM home once: a config already
// there, from a host seed, stays.
func TestProviderHookWritesTheConfigOnlyWhenTheHomeHasNone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ existing, want string }{
		"no config":       {"", "seeded"},
		"a host's config": {"the user's", "the user's"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := t.TempDir()
			target := filepath.Join(home, codexConfigPath)
			writeTestFile(t, filepath.Join(home, providerStagingDir, codexConfigPath), "seeded")
			if tc.existing != "" {
				writeTestFile(t, target, tc.existing)
			}
			//testenv:allow running the startup hook the journey provisions
			script := providerHookScript([]string{codexConfigPath})
			if !strings.HasPrefix(script, "#!/bin/sh\nset -eu\n") {
				t.Fatalf("hook = %q, want a strict sh script", script)
			}
			command := exec.CommandContext(t.Context(), "sh", "-c", script)
			command.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
			if out, err := command.CombinedOutput(); err != nil {
				t.Fatalf("hook: %v\n%s", err, out)
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != tc.want {
				t.Errorf("config = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

// Only a harness whose config the home: key refuses needs the hook, and its
// stub seeds stay provisioned beside it.
func TestStepSeedProviderInVMProvisionsTheHookBesideTheStubSeeds(t *testing.T) {
	t.Parallel()
	for agentName, wantHook := range map[string]bool{codexAgentName: true, opencode2AgentName: false} {
		home := t.TempDir()
		c := &Context{TB: t, Agent: agentName, Home: home, Harness: Harnesses[agentName], Stub: fakeStubProvider{}}
		if err := StepSeedProviderInVM().Run(c); err != nil {
			t.Fatalf("%s: %v", agentName, err)
		}
		data, err := os.ReadFile(filepath.Join(home, isolatedConfigDir, launcherConfigDirName, "config.json"))
		if !wantHook {
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s: launcher config = %s, %v, want none", agentName, data, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		hook, err := os.ReadFile(filepath.Join(home, "seed", providerHookPath))
		if err != nil || !strings.Contains(string(hook), codexConfigPath) {
			t.Errorf("hook = %q, %v, want it to write %s", hook, err, codexConfigPath)
		}
		for _, want := range []string{providerHookPath, providerStagingDir + "/" + codexConfigPath, codexAuthPath, `"hook":"startup"`} {
			if !strings.Contains(string(data), want) {
				t.Errorf("launcher config = %s, want %s", data, want)
			}
		}
	}
}

// The step needs the harness's facts and the started stub.
func TestStepSeedProviderInVMFailsWithoutFactsOrStub(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		context *Context
		want    string
	}{
		"no learn facts": {&Context{TB: t, Agent: "goose", Stub: fakeStubProvider{}}, "no learn facts"},
		"no stub": {
			&Context{TB: t, Agent: codexAgentName, Harness: codexHarness},
			"StepSeedStub must run before",
		},
	} {
		err := StepSeedProviderInVM().Run(tc.context)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error = %v, want %q", name, err, tc.want)
		}
	}
}
