package viperconfig

import (
	"slices"
	"strings"
	"testing"
)

func TestRemovedEnvVarErrorWithoutOffenders(t *testing.T) {
	if err := removedEnvVarError(); err != nil {
		t.Fatalf("removedEnvVarError() = %v, want nil when no removed variable is set", err)
	}
}

func TestRemovedEnvVarErrorReportsOneOffender(t *testing.T) {
	t.Setenv("OPENCODE_SANDBOX_CPUS", "4")

	err := removedEnvVarError()
	if err == nil || !strings.Contains(err.Error(), "OPENCODE_SANDBOX_CPUS") {
		t.Fatalf("removedEnvVarError() = %v, want the one removed variable named", err)
	}
}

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

func TestRemovedEnvVariables(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		want    []removedEnvVariable
	}{
		{
			name:    "empty value is still present",
			environ: []string{"OPENCODE_SANDBOX_CPUS="},
			want: []removedEnvVariable{
				{name: "OPENCODE_SANDBOX_CPUS", replacement: "AGENTS_SANDBOX_CPUS"},
			},
		},
		{
			name:    "value containing equals is preserved as presence",
			environ: []string{"OPENCODE_SANDBOX_NETWORK_PROFILE=none=strict"},
			want: []removedEnvVariable{
				{name: "OPENCODE_SANDBOX_NETWORK_PROFILE", replacement: "AGENTS_SANDBOX_NETWORK_PROFILE"},
			},
		},
		{
			name:    "non-matching names are not reported",
			environ: []string{"AGENTS_SANDBOX_DINDX=true", "AGENTS_SANDBOX_NETWORK_PROFILE=none"},
			want:    nil,
		},
		{
			name:    "removed dind env var uses the docker replacement",
			environ: []string{"AGENTS_SANDBOX_DIND=true"},
			want: []removedEnvVariable{
				{name: "AGENTS_SANDBOX_DIND", replacement: "AGENTS_SANDBOX_DOCKER"},
			},
		},
		{
			name:    "removed opencode dind uses the docker replacement",
			environ: []string{"OPENCODE_SANDBOX_DIND=true"},
			want: []removedEnvVariable{
				{name: "OPENCODE_SANDBOX_DIND", replacement: "AGENTS_SANDBOX_DOCKER"},
			},
		},
		{
			name: "output is sorted by name",
			environ: []string{
				"OPENCODE_SANDBOX_MEMORY=8G",
				"AGENTS_SANDBOX_DIND=true",
				"OPENCODE_SANDBOX_CPUS=4",
			},
			want: []removedEnvVariable{
				{name: "AGENTS_SANDBOX_DIND", replacement: "AGENTS_SANDBOX_DOCKER"},
				{name: "OPENCODE_SANDBOX_CPUS", replacement: "AGENTS_SANDBOX_CPUS"},
				{name: "OPENCODE_SANDBOX_MEMORY", replacement: "AGENTS_SANDBOX_MEMORY"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := removedEnvVariables(tt.environ); !slices.Equal(got, tt.want) {
				t.Errorf("removedEnvVariables(%v) = %v, want %v", tt.environ, got, tt.want)
			}
		})
	}
}
