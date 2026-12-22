package msb

import (
	"encoding/json"
	"fmt"
)

// persistedConfigEnv mirrors the inspection envelope's `spec.env` array. The
// native inspection returns the persisted `SandboxSpec` under `spec`, whose
// env entries are key/value objects. See
// .operator-shared/specs/vm/live-mount-readback.md.
type persistedConfigEnv struct {
	Spec struct {
		Env []struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		} `json:"env"`
	} `json:"spec"`
}

// ParseConfigEnv decodes the environment variables a persisted sandbox config
// records, keyed by variable name. It is the launcher's source of truth for a
// live VM's persisted env, because Config() cannot supply it
// (specs/vm/live-mount-readback.md).
//
// A missing `spec.env` and an empty `spec.env` both yield the same empty map and
// no error, so the caller cannot distinguish them. Duplicate keys keep the last
// entry, matching the array order the runtime persists.
func ParseConfigEnv(configJSON string) (map[string]string, error) {
	var persisted persistedConfigEnv
	if err := json.Unmarshal([]byte(configJSON), &persisted); err != nil {
		return nil, fmt.Errorf("parsing persisted sandbox config: %w", err)
	}

	env := make(map[string]string, len(persisted.Spec.Env))
	for _, entry := range persisted.Spec.Env {
		env[entry.Key] = entry.Value
	}
	return env, nil
}
