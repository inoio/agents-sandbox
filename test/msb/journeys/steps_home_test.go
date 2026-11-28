package journeys

import (
	"encoding/json"
	"errors"
	"io/fs"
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

func TestMarkHomeManifestHooksReportsAMissingMalformedOrUnusableConfig(t *testing.T) {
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
