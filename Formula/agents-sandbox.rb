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
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.1/agents-sandbox-darwin-arm64"
      sha256 "e9647100abe1720c486dcaff867b663b66ce73029e19a149921029e181c96394"
    end
  end

  on_linux do
    on_intel do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.1/agents-sandbox-linux-amd64"
      sha256 "6f1ed05bdfda8b5154b88d681e9d3ae0238c00366b58ad078365689932a90379"
    end

    on_arm do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.1/agents-sandbox-linux-arm64"
      sha256 "a1172945ac5f155148eee77552a4ecfd9233e65ba84e900aee9abc6d6dcc5efd"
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
