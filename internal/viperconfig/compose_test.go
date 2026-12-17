package viperconfig

import (
	"testing"
)

// The docker-compose precedence rule mirrors docker: flag outranks env outranks
// config, and a present source wins even when its value is false.
func TestEffectiveComposeSourcePrecedence(t *testing.T) {
	tests := []struct {
		name    string
		sources []ComposeSourceValue
		want    ComposeSourceValue
	}{
		{
			name: "no source",
			want: ComposeSourceValue{},
		},
		{
			name:    "a none source contributes nothing",
			sources: []ComposeSourceValue{{Source: ComposeSourceNone, Value: true}},
			want:    ComposeSourceValue{},
		},
		{
			name: "a none source does not shadow a real one",
			sources: []ComposeSourceValue{
				{Source: ComposeSourceNone, Value: true},
				{Source: ComposeSourceConfig, Value: true},
			},
			want: ComposeSourceValue{Source: ComposeSourceConfig, Value: true},
		},
		{
			name: "config loses to the env",
			sources: []ComposeSourceValue{
				{Source: ComposeSourceConfig, Value: true},
				{Source: ComposeSourceEnv, Value: false},
			},
			want: ComposeSourceValue{Source: ComposeSourceEnv, Value: false},
		},
		{
			name: "the compose flag beats the env",
			sources: []ComposeSourceValue{
				{Source: ComposeSourceEnv, Value: true},
				{Source: ComposeSourceFlag, Value: false},
			},
			want: ComposeSourceValue{Source: ComposeSourceFlag, Value: false},
		},
		{
			name: "precedence does not depend on the argument order",
			sources: []ComposeSourceValue{
				{Source: ComposeSourceFlag, Value: false},
				{Source: ComposeSourceConfig, Value: true},
				{Source: ComposeSourceEnv, Value: true},
			},
			want: ComposeSourceValue{Source: ComposeSourceFlag, Value: false},
		},
		{
			name: "the first of two equal-precedence sources wins",
			sources: []ComposeSourceValue{
				{Source: ComposeSourceEnv, Value: true},
				{Source: ComposeSourceEnv, Value: false},
			},
			want: ComposeSourceValue{Source: ComposeSourceEnv, Value: true},
		},
		{
			name: "a later equal-precedence source does not displace an earlier one",
			sources: []ComposeSourceValue{
				{Source: ComposeSourceConfig, Value: false},
				{Source: ComposeSourceConfig, Value: true},
			},
			want: ComposeSourceValue{Source: ComposeSourceConfig, Value: false},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := EffectiveComposeSource(tt.sources...); got != tt.want {
				t.Errorf("EffectiveComposeSource(%v) = %+v, want %+v", tt.sources, got, tt.want)
			}
		})
	}
}
