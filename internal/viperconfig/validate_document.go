package viperconfig

import (
	"fmt"

	"github.com/spf13/viper"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/homeconfig"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
)

// ValidateConfigDocument parses one YAML launcher-config fragment and runs the
// same validation and decode path a config file layer reaches, without reading
// config files, environment variables, flags, or defaults.
func ValidateConfigDocument(data []byte) error {
	values, err := configdecode.Decode(configdecode.FormatYAML, data)
	if err != nil {
		return fmt.Errorf("launcher config: %w", err)
	}
	v := viper.New()
	// MergeConfigMap never fails; merging normalizes the keys as a layer would.
	_ = v.MergeConfigMap(values)
	if err := validate(v); err != nil {
		return err
	}
	if _, err := decodeConfig(v); err != nil {
		return err
	}
	if _, err := mounts.DecodeMounts(v.Get("mounts")); err != nil {
		return fmt.Errorf("decode launcher config: %w", err)
	}
	if _, err := resolveAgentNetworks([]map[string]any{layerSnapshot(values)}); err != nil {
		return err
	}
	if _, _, err := homeconfig.ParseHomeConfig("config.yaml", data); err != nil {
		return fmt.Errorf("decode launcher config: %w", err)
	}
	return nil
}
