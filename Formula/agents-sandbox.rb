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
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.2/agents-sandbox-darwin-arm64"
      sha256 "30cde613d58c61fb1d806c507316179ae6a75f851ed1bc7558bc08c660aec793"
    end
  end

  on_linux do
    on_intel do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.2/agents-sandbox-linux-amd64"
      sha256 "1882f14b9090e87cca2679e08fd622cdc2248cee24bf4a856a4c1bf6371e1ff1"
    end

    on_arm do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.2/agents-sandbox-linux-arm64"
      sha256 "624e9c8d937fd3c27c0ccdfcdcc546034ec365b681927fd681a14038d5ccc129"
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
