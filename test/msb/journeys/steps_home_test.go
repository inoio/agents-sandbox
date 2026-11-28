package journeys

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStepSeedHomeManifestWritesFilesAndMarksTheHook(t *testing.T) {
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
	err := StepSeedHomeManifest(
		map[string]string{".journeys/plain.txt": "x"},
		".journeys/absent.sh",
	).Run(&Context{TB: t, Home: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "no target") {
		t.Fatalf("error = %v, want the missing hooked target named", err)
	}
}

func TestMarkHomeManifestHooksReportsAMissingLauncherConfig(t *testing.T) {
	if err := markHomeManifestHooks(t.TempDir(), []string{".journeys/hook.sh"}); err == nil {
		t.Fatal("a home with no launcher config: got nil error")
	}
	if err := markHomeManifestHooks(t.TempDir(), nil); err != nil {
		t.Fatalf("no hooks: %v, want a no-op", err)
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
