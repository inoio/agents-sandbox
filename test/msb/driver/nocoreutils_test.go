package driver

import (
	"strings"
	"testing"
)

func TestNoCoreutilsProjectDockerfileRemovesTheFourCommands(t *testing.T) {
	dockerfile := string(NoCoreutilsProjectDockerfile)
	if !strings.HasPrefix(dockerfile, "FROM debian:trixie-slim\n") {
		t.Errorf("no-coreutils fixture base =\n%s\nwant debian:trixie-slim", dockerfile)
	}
	for _, need := range []string{
		"git",
		"iptables",
		"procps",
		"xz-utils",
		"uidmap",
		"slirp4netns",
		"iproute2",
		"tar",
		"mkdir -p /opt/agents-sandbox/libexec && chmod 0777 /opt/agents-sandbox /opt/agents-sandbox/libexec",
		"rm -f /usr/bin/chmod /usr/bin/chown /usr/bin/mkdir /usr/bin/ln",
		"hash -r",
		`for tool in chmod chown mkdir ln; do if command -v "$tool"`,
		"# agents-sandbox:docker",
		"LABEL " + TestImageLabelKey + "=" + TestImageLabelValue,
	} {
		if !strings.Contains(dockerfile, need) {
			t.Errorf("no-coreutils fixture lacks %q:\n%s", need, dockerfile)
		}
	}
	if strings.Contains(dockerfile, "curl") {
		t.Errorf("no-coreutils fixture must not mention curl:\n%s", dockerfile)
	}
}
