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
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.3/agents-sandbox-darwin-arm64"
      sha256 "b69470cbd97f5bd5bf6afc6582e3828feff743dff4eef4878b15f79988945ce4"
    end
  end

  on_linux do
    on_intel do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.3/agents-sandbox-linux-amd64"
      sha256 "11875606d8d0d78ad012d0f8fbf817493d21af54918463a3701541cbbd887668"
    end

    on_arm do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.3/agents-sandbox-linux-arm64"
      sha256 "79922286120aed30f66cc4936f05a92b267a95956ce7dca8c8fe4ac7940adcaf"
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
