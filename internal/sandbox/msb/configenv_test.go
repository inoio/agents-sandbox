package msb

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestParseConfigEnvDecodesSpecEnv(t *testing.T) {
	tests := []struct {
		name       string
		configJSON string
		want       map[string]string
		wantSyntax bool
	}{
		{
			name:       "no env key yields an empty non-nil map",
			configJSON: `{"spec":{"name":"vm"}}`,
			want:       map[string]string{},
		},
		{
			name: "two entries are decoded",
			configJSON: `{"spec":{"env":[
			  {"key":"A","value":"1"},
			  {"key":"B","value":"2"}
			]}}`,
			want: map[string]string{"A": "1", "B": "2"},
		},
		{
			name: "duplicate key keeps the last value",
			configJSON: `{"spec":{"env":[
			  {"key":"A","value":"first"},
			  {"key":"A","value":"last"}
			]}}`,
			want: map[string]string{"A": "last"},
		},
		{
			name:       "malformed JSON is an error",
			configJSON: "not json",
			wantSyntax: true,
		},
		{
			name:       "empty config is an error",
			configJSON: "",
			wantSyntax: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseConfigEnv(tt.configJSON)
			if tt.wantSyntax {
				if _, ok := errors.AsType[*json.SyntaxError](err); !ok {
					t.Errorf(
						"ParseConfigEnv(%q) error = %v, want it to wrap the JSON syntax error",
						tt.configJSON,
						err,
					)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseConfigEnv() error = %v", err)
			}
			if got == nil {
				t.Fatal("ParseConfigEnv() = nil, want a non-nil map")
			}
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("ParseConfigEnv() = %+v, want %+v (-want +got):\n%s", got, tt.want, diff)
			}
		})
	}
}
