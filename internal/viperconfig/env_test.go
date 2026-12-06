package viperconfig

import (
	"testing"
)

func TestEnvVarName(t *testing.T) {
	tests := []struct {
		prefix string
		key    string
		want   string
	}{
		{EnvPrefix, "cpus", "AGENTS_SANDBOX_CPUS"},
		{EnvPrefix, "auto-stop-timeout", "AGENTS_SANDBOX_AUTO_STOP_TIMEOUT"},
		{EnvPrefix, "network.profile", "AGENTS_SANDBOX_NETWORK_PROFILE"},
		{EnvPrefix, "network.dns-servers", "AGENTS_SANDBOX_NETWORK_DNS_SERVERS"},
	}
	for _, tt := range tests {
		if got := envVarName(tt.prefix, tt.key); got != tt.want {
			t.Errorf("envVarName(%q, %q) = %q; want %q", tt.prefix, tt.key, got, tt.want)
		}
	}
}
