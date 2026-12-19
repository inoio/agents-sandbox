package driver

// CurlLessProjectDockerfile is the runner Dockerfile for the curl-less custom
// base acceptance fixture. debian:trixie-slim supplies shadow-utils, a POSIX
// shell, and tar but no curl; git from trixie-backports is the only addition the
// worktree flow needs, and no package installs curl. The test label keeps image
// residue identifiable like the managed-base fixture.
var CurlLessProjectDockerfile = []byte(
	"FROM debian:trixie-slim\n" +
		"RUN printf '%s\\n' 'Types: deb' 'URIs: http://deb.debian.org/debian' 'Suites: trixie-backports' " +
		"'Components: main' 'Signed-By: /usr/share/keyrings/debian-archive-keyring.gpg' " +
		"> /etc/apt/sources.list.d/trixie-backports.sources && \\\n" +
		"    apt-get update && apt-get install -y --no-install-recommends -t trixie-backports git && \\\n" +
		"    rm -rf /var/lib/apt/lists/*\n" +
		"LABEL " + TestImageLabelKey + "=" + TestImageLabelValue + "\n",
)

// BuildProjectImageWithDockerfile builds agentName's runner image for projectDir
// like BuildProjectImage, using projectDockerfile as the project Dockerfile
// fixture instead of the suite's managed-base marker fixture.
func BuildProjectImageWithDockerfile(
	root, binary, projectDir, agentName string,
	docker bool,
	projectDockerfile []byte,
) (string, error) {
	return buildProjectImage(root, binary, projectDir, agentName, docker, projectDockerfile)
}
