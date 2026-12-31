package viperconfig

import (
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

// TestLearnModeEnabled pins the experimental gate accessor: a nil or zero
// config is off, and a set key is on.
func TestLearnModeEnabled(t *testing.T) {
	var nilCfg *Config
	if nilCfg.LearnModeEnabled() {
		t.Error("nil config should be gated off")
	}
	if (&Config{}).LearnModeEnabled() {
		t.Error("unset learn-mode should be gated off")
	}
	on := &Config{Experimental: ExperimentalConfig{LearnMode: true}}
	if !on.LearnModeEnabled() {
		t.Error("experimental.learn-mode: true should be gated on")
	}
}

// TestMemoryAutogrowFromFile pins that the nested memory-autogrow block reaches
// Config from a config file.
func TestMemoryAutogrowFromFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "")
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"memory-autogrow": map[string]any{
			"enabled": true,
			"max":     "6G",
		},
	})

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.cfg.MemoryAutogrow.Enabled {
		t.Error("MemoryAutogrow.Enabled = false, want true from the config file")
	}
	if got := r.cfg.MemoryAutogrow.Max; got != "6G" {
		t.Errorf("MemoryAutogrow.Max = %q, want 6G", got)
	}
}

// TestMemoryAutogrowFromEnv pins that the derived env vars reach the same block
// and win over an unset config file.
func TestMemoryAutogrowFromEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED", "true")
	t.Setenv("AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", "6G")

	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if !r.cfg.MemoryAutogrow.Enabled {
		t.Error("MemoryAutogrow.Enabled = false, want true from AGENTS_SANDBOX_MEMORY_AUTOGROW_ENABLED")
	}
	if got := r.cfg.MemoryAutogrow.Max; got != "6G" {
		t.Errorf("MemoryAutogrow.Max = %q, want 6G from AGENTS_SANDBOX_MEMORY_AUTOGROW_MAX", got)
	}
}

// TestConfigWorkspaceOnSensitiveBindFromEnvAndFile pins the workspace schema
// and env precedence for the sensitive-bind policy key.
func TestConfigWorkspaceOnSensitiveBindFromEnvAndFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND", "")
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{
		"workspace": map[string]any{"on-sensitive-bind": "allow"},
	})
	r, err := NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver: %v", err)
	}
	if got := r.Config().Workspace.OnSensitiveBind; got != "allow" {
		t.Errorf("Workspace.OnSensitiveBind = %q, want allow from file", got)
	}
	t.Setenv("AGENTS_SANDBOX_WORKSPACE_ON_SENSITIVE_BIND", "deny")
	r, err = NewResolver(nil, configpaths.Get(), "")
	if err != nil {
		t.Fatalf("NewResolver with env: %v", err)
	}
	if got := r.Config().Workspace.OnSensitiveBind; got != "deny" {
		t.Errorf("Workspace.OnSensitiveBind = %q, want deny from env", got)
	}
	if got := r.WorkspaceOnSensitiveBind(); got != "deny" {
		t.Errorf("WorkspaceOnSensitiveBind() = %q, want deny from env", got)
	}
}

func TestResolverWorkspaceOnSensitiveBindDefaultsToAsk(t *testing.T) {
	var nilResolver *Resolver
	if got := nilResolver.WorkspaceOnSensitiveBind(); got != "ask" {
		t.Errorf("nil resolver WorkspaceOnSensitiveBind() = %q, want ask", got)
	}
	var empty Resolver
	if got := empty.WorkspaceOnSensitiveBind(); got != "ask" {
		t.Errorf("empty resolver WorkspaceOnSensitiveBind() = %q, want ask", got)
	}
}
