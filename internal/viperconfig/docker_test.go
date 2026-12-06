package viperconfig

import (
	"testing"
)

// The docker precedence rule, realized once over the source enum: flag outranks
// env outranks config. A present source wins even when its value is false.
func TestEffectiveDockerSourcePrecedence(t *testing.T) {
	tests := []struct {
		name    string
		sources []DockerSourceValue
		want    DockerSourceValue
	}{
		{
			name: "no source",
			want: DockerSourceValue{},
		},
		{
			name:    "a none source contributes nothing",
			sources: []DockerSourceValue{{Source: DockerSourceNone, Value: true}},
			want:    DockerSourceValue{},
		},
		{
			name: "a none source does not shadow a real one",
			sources: []DockerSourceValue{
				{Source: DockerSourceNone, Value: true},
				{Source: DockerSourceDockerConfig, Value: true},
			},
			want: DockerSourceValue{Source: DockerSourceDockerConfig, Value: true},
		},
		{
			name: "config loses to the env",
			sources: []DockerSourceValue{
				{Source: DockerSourceDockerConfig, Value: true},
				{Source: DockerSourceDockerEnv, Value: false},
			},
			want: DockerSourceValue{Source: DockerSourceDockerEnv, Value: false},
		},
		{
			name: "the docker flag beats the env",
			sources: []DockerSourceValue{
				{Source: DockerSourceDockerEnv, Value: true},
				{Source: DockerSourceDockerFlag, Value: false},
			},
			want: DockerSourceValue{Source: DockerSourceDockerFlag, Value: false},
		},
		{
			name: "precedence does not depend on the argument order",
			sources: []DockerSourceValue{
				{Source: DockerSourceDockerFlag, Value: false},
				{Source: DockerSourceDockerConfig, Value: true},
				{Source: DockerSourceDockerEnv, Value: true},
			},
			want: DockerSourceValue{Source: DockerSourceDockerFlag, Value: false},
		},
		{
			name: "the first of two equal-precedence sources wins",
			sources: []DockerSourceValue{
				{Source: DockerSourceDockerEnv, Value: true},
				{Source: DockerSourceDockerEnv, Value: false},
			},
			want: DockerSourceValue{Source: DockerSourceDockerEnv, Value: true},
		},
		{
			name: "a later equal-precedence source does not displace an earlier one",
			sources: []DockerSourceValue{
				{Source: DockerSourceDockerConfig, Value: false},
				{Source: DockerSourceDockerConfig, Value: true},
			},
			want: DockerSourceValue{Source: DockerSourceDockerConfig, Value: false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EffectiveDockerSource(tt.sources...); got != tt.want {
				t.Errorf("EffectiveDockerSource(%v) = %+v, want %+v", tt.sources, got, tt.want)
			}
		})
	}
}
