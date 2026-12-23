package guesthelper

import (
	"bytes"
	"slices"
	"testing"
)

func TestSplitHeaderRejectsOversizedPrefixAtBoundary(t *testing.T) {
	prefix := append(bytes.Repeat([]byte("a"), curlMaxHeaderBytes+1), "\r\n\r"...)
	block, rest, found, tooLarge := splitHeader(prefix, []byte("\nbody"))
	if !tooLarge || found || block != nil || rest != nil {
		t.Fatalf(
			"splitHeader() = (%q, %q, found=%v, tooLarge=%v), want tooLarge rejection",
			block, rest, found, tooLarge,
		)
	}
}

func TestLegacyFSCommandMapsHelperArgs(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantCmd   string
		wantArgs  []string
		wantValid bool
	}{
		{
			name:      "chmod",
			args:      []string{"chmod", "0755", "/a"},
			wantCmd:   "chmod",
			wantArgs:  []string{"0755", "/a"},
			wantValid: true,
		},
		{
			name:      "chown",
			args:      []string{"chown", "dev:dev", "/a"},
			wantCmd:   "chown",
			wantArgs:  []string{"dev:dev", "/a"},
			wantValid: true,
		},
		{
			name:      "chown recursive",
			args:      []string{"chown", "--recursive", "dev:dev", "/a"},
			wantCmd:   "chown",
			wantArgs:  []string{"-R", "dev:dev", "/a"},
			wantValid: true,
		},
		{
			name:      "mkdir",
			args:      []string{"mkdir", "/a", "/b"},
			wantCmd:   "mkdir",
			wantArgs:  []string{"-p", "/a", "/b"},
			wantValid: true,
		},
		{
			name:      "ln",
			args:      []string{"ln", "/target", "/link"},
			wantCmd:   "ln",
			wantArgs:  []string{"-sfn", "/target", "/link"},
			wantValid: true,
		},
		{name: "no args", args: nil, wantValid: false},
		{name: "chmod without paths", args: []string{"chmod", "0755"}, wantValid: false},
		{name: "chown without paths", args: []string{"chown", "dev:dev"}, wantValid: false},
		{name: "mkdir without paths", args: []string{"mkdir"}, wantValid: false},
		{name: "ln wrong arity", args: []string{"ln", "/target"}, wantValid: false},
		{name: "unknown verb", args: []string{"disk"}, wantValid: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			command, args, valid := legacyFSCommand(tc.args)
			if valid != tc.wantValid || command != tc.wantCmd || !slices.Equal(args, tc.wantArgs) {
				t.Errorf(
					"legacyFSCommand(%v) = (%q, %v, %v), want (%q, %v, %v)",
					tc.args, command, args, valid, tc.wantCmd, tc.wantArgs, tc.wantValid,
				)
			}
		})
	}
}
