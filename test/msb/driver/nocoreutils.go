package driver

// NoCoreutilsProjectDockerfile is the runner Dockerfile for the custom-base
// acceptance fixture that lacks curl and the four coreutils the launcher used
// to invoke at runtime: chmod, chown, mkdir, and ln. It installs git from
// trixie-backports (for relative worktrees) and the rootless Docker
// prerequisites, enables Docker with the marker, and removes the four commands
// after package installation so the runner image must prepare the VM through
// the bundled guest helper. The test label keeps image residue identifiable.
var NoCoreutilsProjectDockerfile = []byte(
	"FROM debian:trixie-slim\n" +
		"RUN printf '%s\\n' 'Types: deb' 'URIs: http://deb.debian.org/debian' 'Suites: trixie-backports' " +
		"'Components: main' 'Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg' " +
		"> /etc/apt/sources.list.d/trixie-backports.sources && \\\n" +
		"    apt-get update && apt-get install -y --no-install-recommends " +
		"-t trixie-backports git && \\\n" +
		"    apt-get install -y --no-install-recommends " +
		"iptables procps xz-utils uidmap slirp4netns iproute2 tar && \\\n" +
		"    rm -rf /var/lib/apt/lists/* && \\\n" +
		"    mkdir -p /opt/agents-sandbox/libexec && " +
		"chmod 0777 /opt/agents-sandbox /opt/agents-sandbox/libexec && \\\n" +
		"    rm -f /usr/bin/chmod /usr/bin/chown /usr/bin/mkdir /usr/bin/ln " +
		"/bin/chmod /bin/chown /bin/mkdir /bin/ln && \\\n" +
		"    hash -r && \\\n" +
		"    for tool in chmod chown mkdir ln; do " +
		"if command -v \"$tool\" >/dev/null 2>&1; then " +
		"echo \"error: fixture still has $tool\" >&2; exit 1; fi; done && true\n" +
		"LABEL " + TestImageLabelKey + "=" + TestImageLabelValue + "\n" +
		"# agents-sandbox:docker\n",
)
