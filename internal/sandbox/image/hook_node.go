package image

// NodeBlock is what adds node to a project Dockerfile for hooks that need it. It
// installs the same Node release as the managed node stage, and does nothing
// where node, npm and npx are there already.
const NodeBlock = "# node for imported hooks and commands (added by agents-sandbox)\n" +
	"RUN command -v node >/dev/null && command -v npm >/dev/null && command -v npx >/dev/null || { \\\n" +
	"    NODE_VERSION=" + nodeVersion + "; \\\n" +
	`    case "$(uname -m)" in \
      x86_64) NODE_ARCH=x64 ;; \
      aarch64) NODE_ARCH=arm64 ;; \
      *) echo "error: unsupported architecture: $(uname -m)" >&2; exit 1 ;; \
    esac; \
    apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && \
    rm -rf /var/lib/apt/lists/* && \
    curl -fsSL "https://nodejs.org/dist/${NODE_VERSION}/node-${NODE_VERSION}-linux-${NODE_ARCH}.tar.gz" \
      | tar -xz -C /usr/local --strip-components=1; }
`

// DebianNodeBlock is NodeBlock with Debian's older node, for a build behind a
// configured build CA: apt downloads over plain HTTP, while the project body
// does not trust that CA.
const DebianNodeBlock = "# node for imported hooks and commands (added by agents-sandbox)\n" +
	"RUN command -v node >/dev/null && command -v npm >/dev/null && command -v npx >/dev/null || " +
	"{ apt-get update && " +
	"apt-get install -y --no-install-recommends nodejs npm && rm -rf /var/lib/apt/lists/*; }\n"

// The project Dockerfiles that add node to the managed base.
const (
	NodeDockerfile       = managedFrom + NodeBlock
	DebianNodeDockerfile = managedFrom + DebianNodeBlock

	managedFrom = "FROM " + managedBaseRef + ":latest\n"
)
