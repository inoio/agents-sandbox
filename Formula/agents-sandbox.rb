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
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.0/agents-sandbox-darwin-arm64"
      sha256 "e245f368a00185b735144cd1ab9ef76a0b537c817e76d561a169b4635b3e4070"
    end
  end

  on_linux do
    on_intel do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.0/agents-sandbox-linux-amd64"
      sha256 "403cb64a7a35bfdfc4e835be9c64150a1cacba07a8855655ec80a6ad19425bd1"
    end

    on_arm do
      url "https://github.com/inoio/agents-sandbox/releases/download/v0.8.0/agents-sandbox-linux-arm64"
      sha256 "c01819e186ff2ffe2dc29883bd357b756ab991fff58f2c3c3aefa51bbb1cb4db"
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
