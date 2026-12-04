package image

import "testing"

// TestBuilderFlags pins the BuildKit-compatible flag tokenizer.
func TestBuilderFlags(t *testing.T) {
	tests := []struct {
		rest string
		want []string
	}{
		{rest: "", want: nil},
		{rest: "/src /dst", want: nil},
		{rest: "--from=build /src", want: []string{"--from=build"}},
		{rest: "--chown=dev:dev --from=build /src", want: []string{"--chown=dev:dev", "--from=build"}},
		{rest: `--from="agents-sandbox-toolbase" /src`, want: []string{"--from=agents-sandbox-toolbase"}},
		{rest: `--from='agents-sandbox-toolbase' /src`, want: []string{"--from=agents-sandbox-toolbase"}},
		{rest: `--mount=type=bind,\"from=build\" /bin/true`, want: []string{`--mount=type=bind,"from=build"`}},
		{rest: `--from=a\ b /src`, want: []string{"--from=a b"}},
		{rest: `--from=a\b`, want: []string{"--from=ab"}},
		{rest: `--from="a b" /src`, want: []string{"--from=a b"}},
		{rest: `--from="a" --chown=x /src`, want: []string{"--from=a", "--chown=x"}},
		{rest: `--from="a\"b" /src`, want: []string{`--from=a"b`}},
		{rest: `--from="a\`, want: []string{`--from=a\`}},
		{rest: `--from="a\"`, want: []string{`--from=a"`}},
		{rest: "--from=a -- /src", want: []string{"--from=a"}},
		{rest: "--from=a\\", want: []string{"--from=a\\"}},
		{rest: "--from=\"a", want: []string{"--from=a"}},
		{rest: "--from=\"a\"\\ b", want: []string{"--from=a b"}},
	}
	for _, tt := range tests {
		got := builderFlags(tt.rest, '\\')
		if len(got) != len(tt.want) {
			t.Errorf("builderFlags(%q) = %q, want %q", tt.rest, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("builderFlags(%q)[%d] = %q, want %q", tt.rest, i, got[i], tt.want[i])
			}
		}
	}
}

// TestIsDockerfileSpace pins every whitespace byte the flag tokenizer splits on.
func TestIsDockerfileSpace(t *testing.T) {
	for _, ch := range []byte{' ', '\t', '\r', '\n', '\v', '\f'} {
		if !isDockerfileSpace(ch) {
			t.Errorf("isDockerfileSpace(%q) = false, want true", ch)
		}
	}
	for _, ch := range []byte{'a', '-', ',', '='} {
		if isDockerfileSpace(ch) {
			t.Errorf("isDockerfileSpace(%q) = true, want false", ch)
		}
	}
}

// TestMountFromValues pins the CSV decoding BuildKit applies to RUN --mount.
func TestMountFromValues(t *testing.T) {
	tests := []struct {
		mount string
		want  []string
	}{
		{mount: "type=bind,from=build", want: []string{"build"}},
		{mount: `type=bind,"from=build"`, want: []string{"build"}},
		{mount: "type=bind,FROM=build", want: []string{"build"}},
		{mount: "type=bind,from= build ", want: []string{"build"}},
		{mount: "type=bind", want: nil},
		{mount: "from", want: nil},
		{mount: "type=bind,from=", want: []string{""}},
		{mount: `type=bind,"from=build`, want: nil},
	}
	for _, tt := range tests {
		got := mountFromValues(tt.mount)
		if len(got) != len(tt.want) {
			t.Errorf("mountFromValues(%q) = %q, want %q", tt.mount, got, tt.want)
			continue
		}
		for i := range got {
			if got[i] != tt.want[i] {
				t.Errorf("mountFromValues(%q)[%d] = %q, want %q", tt.mount, i, got[i], tt.want[i])
			}
		}
	}
}

// TestLogicalInstructionText pins continuation joining, comment skipping, and
// heredoc exclusion.
func TestLogicalInstructionText(t *testing.T) {
	tests := []struct {
		name string
		src  string
		want string
	}{
		{name: "single line", src: "RUN a\nRUN b\n", want: "RUN a"},
		{name: "continuation", src: "COPY \\\n  --from=build /src /dst\n", want: "COPY   --from=build /src /dst"},
		{name: "comment in continuation", src: "RUN a \\\n# note\n  b\n", want: "RUN a   b"},
		{name: "heredoc body excluded", src: "RUN <<EOF\necho hi\nEOF\nRUN b\n", want: "RUN <<EOF"},
		{name: "trailing continuation", src: "RUN a \\", want: "RUN a "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines := dockerfileLines([]byte(tt.src))
			if got := logicalInstructionText(lines, 0, '\\'); got != tt.want {
				t.Errorf("logicalInstructionText = %q, want %q", got, tt.want)
			}
		})
	}
}
