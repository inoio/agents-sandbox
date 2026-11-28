package viperconfig

import "testing"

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
