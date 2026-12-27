package image

// NodeBlock is what adds node to a project Dockerfile for hooks that need it. It
// does nothing where node, npm and npx are there already.
const NodeBlock = "# node for imported hooks and commands (added by agents-sandbox)\n" +
	"RUN command -v node >/dev/null && command -v npm >/dev/null && command -v npx >/dev/null || " +
	"{ apt-get update && " +
	"apt-get install -y --no-install-recommends nodejs npm && rm -rf /var/lib/apt/lists/*; }\n"

// NodeDockerfile is the project Dockerfile that adds node to the managed base.
const NodeDockerfile = "FROM " + managedBaseRef + ":latest\n" + NodeBlock
