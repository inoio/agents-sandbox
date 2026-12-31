class AgentsSandbox < Formula
  desc "Run coding agents in disposable microsandbox VMs"
  homepage "https://inoio.github.io/agents-sandbox/"
  license "GPL-3.0-or-later"

  livecheck do
    url :stable
    strategy :github_latest
  end

  on_macos do
    on_arm do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.4/agents-sandbox-darwin-arm64"
      sha256 "0e27ed34f58fa83d4ea21723a1ea993b3c47049d5385ce4099ba7c08b0bbb191"
    end
  end

  on_linux do
    on_intel do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.4/agents-sandbox-linux-amd64"
      sha256 "60efec3b7fa7783df7d68877145ea8d592e6eaa2640a9d270df91333f20da21b"
    end

    on_arm do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.4/agents-sandbox-linux-arm64"
      sha256 "4a5c61564cd03be63c606ace721d1234119cf8dcc965b1ff4302a411fa46f3c4"
    end
  end

  def install
    binary = Pathname.glob("agents-sandbox-*").first
    chmod 0755, binary
    bin.install binary => "agents-sandbox"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/agents-sandbox version")
  end
end
