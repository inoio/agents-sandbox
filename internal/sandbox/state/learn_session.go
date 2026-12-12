package state

import "time"

// LearnSession records what the after-run needs to analyse a session later, when
// the owning process is gone. It holds paths, a timestamp, and a manifest —
// never a value.
type LearnSession struct {
	StartedAt    time.Time            `yaml:"started_at"`
	HomeVolume   string               `yaml:"home_volume"`
	ArtefactPath string               `yaml:"artefact_path,omitempty"`
	Baseline     []LearnManifestEntry `yaml:"baseline,omitempty"`
	// AgentConfigPath is the owner-only file holding the sanitized snapshot of
	// the launcher content provisioned as the agent's main config before attach.
	// It is non-empty only with AgentConfigState LearnBaselinePresent, and it is
	// deleted with the record.
	AgentConfigPath string `yaml:"agent_config_path,omitempty"`
	// AgentConfigState records how the run-start managed config was captured.
	AgentConfigState LearnBaselineState `yaml:"agent_config_state,omitempty"`
}

// LearnManifestEntry mirrors readback.ManifestEntry in the state package, which
// cannot import readback (readback imports state).
type LearnManifestEntry struct {
	Key     string    `yaml:"key"`
	Size    int64     `yaml:"size,omitempty"`
	ModTime time.Time `yaml:"mod_time,omitempty"`
	Hash    string    `yaml:"hash,omitempty"`
}
