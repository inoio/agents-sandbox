package reprovision

import (
	"cmp"
	"path/filepath"
	"testing"

	gocmp "github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestUnchangedHostConfig(t *testing.T) {
	tests := map[string]struct {
		agentName string
		hostFiles []string
		snippet   string
		provision bool
		// content of the host files, `{"a":1}` if empty
		content string
		want    []string
	}{
		"no launcher config": {
			agentName: "claude-code", hostFiles: []string{".claude/settings.json", ".claude/CLAUDE.md"},
			provision: true, want: []string{".claude/settings.json"},
		},
		"a launcher snippet supplies the file": {
			agentName: "claude-code", hostFiles: []string{".claude/settings.json"},
			snippet: "settings.json", provision: true,
		},
		"provisioning off": {agentName: "claude-code", hostFiles: []string{".claude/settings.json"}},
		"no host config":   {agentName: "claude-code", hostFiles: []string{".claude/CLAUDE.md"}, provision: true},
		"every file the agent reads": {
			agentName: "opencode2",
			hostFiles: []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"},
			provision: true,
			want:      []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"},
		},
		"a file beside the one a launcher snippet supplies": {
			agentName: "opencode2", hostFiles: []string{".config/opencode/opencode.json"},
			snippet: "opencode.jsonc", provision: true,
		},
		"a main config without keys": {
			agentName: "claude-code", hostFiles: []string{".claude/settings.json"}, content: "{}", provision: true,
		},
		"a main config of comments in braces": {
			agentName: "opencode2", hostFiles: []string{".config/opencode/opencode.jsonc"},
			content: "{ // nothing yet\n}", provision: true,
		},
		// It does not decode, so provisioning writes it as is.
		"a main config of bare comments": {
			agentName: "opencode2", hostFiles: []string{".config/opencode/opencode.jsonc"},
			content: "// nothing yet\n", provision: true,
			want: []string{".config/opencode/opencode.jsonc"},
		},
		"a file beside a main config without keys": {
			agentName: "opencode2",
			hostFiles: []string{".config/opencode/opencode.json", ".config/opencode/opencode.jsonc"},
			content:   "{}", provision: true,
			want: []string{".config/opencode/opencode.json"},
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			hostHome := t.TempDir()
			for _, file := range test.hostFiles {
				path := filepath.Join(hostHome, file)
				configpathstest.CreateDir(filepath.Dir(path))
				testutil.WritePath(t, path, cmp.Or(test.content, `{"a":1}`))
			}
			if test.snippet != "" {
				profile, _ := agent.Lookup(test.agentName)
				dir := filepath.Join(configpaths.Get().UserConfigDir(), profile.ConfigDirName())
				testutil.WriteFile(t, configpathstest.CreateDir(dir), test.snippet, `{"model":"x"}`)
			}

			got, err := UnchangedHostConfig(test.agentName, "", hostHome, test.provision)
			if err != nil {
				t.Fatalf("UnchangedHostConfig: %v", err)
			}

			var want []string
			for _, file := range test.want {
				want = append(want, filepath.Join(hostHome, file))
			}
			if diff := gocmp.Diff(want, got); diff != "" {
				t.Errorf("UnchangedHostConfig = %v, want %v (-want +got):\n%s", got, want, diff)
			}
		})
	}
}

func TestUnchangedHostConfigRefusesAnUnknownAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if _, err := UnchangedHostConfig("nope", "", t.TempDir(), true); err == nil {
		t.Error("UnchangedHostConfig = nil error for an unknown agent")
	}
}

func TestUnchangedHostConfigReportsAConfigItCannotLoad(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dir := configpathstest.CreateDir(configpaths.Get().UserConfigDir())
	testutil.WriteFile(t, dir, "config.yaml", "home:\n  .claude/settings.json:\n    source: config.yaml\n")

	if _, err := UnchangedHostConfig("claude-code", "", t.TempDir(), true); err == nil {
		t.Error("UnchangedHostConfig = nil error for a reserved home target")
	}
}
