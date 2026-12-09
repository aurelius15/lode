# Homebrew formula for lode (https://github.com/aurelius15/lode):
#
#   brew install aurelius15/tap/lode          # the release below, prebuilt
#   brew install --HEAD aurelius15/tap/lode   # main, built from source with Go
#
# Written by lode's release workflow (tools/brewformula, from the release's
# checksums.txt) after each stable release; edits here are overwritten.
class Lode < Formula
  desc "Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Kafka"
  homepage "https://github.com/aurelius15/lode"
  version "0.5.1"
  license "MIT"

  head do
    url "https://github.com/aurelius15/lode.git", branch: "main"
    depends_on "go" => :build
  end

  on_macos do
    on_arm do
      url "https://github.com/aurelius15/lode/releases/download/v0.5.1/lode_0.5.1_darwin_arm64.tar.gz"
      sha256 "10e1ccb3c66036d35f066675222062898992cf69a3ad98f55007ad1ef243d608"
    end
    on_intel do
      url "https://github.com/aurelius15/lode/releases/download/v0.5.1/lode_0.5.1_darwin_amd64.tar.gz"
      sha256 "12c5d7fff6daa51fd4f0c672ea01e77cecae734e3b9fe1770eb040fb58d5a5ed"
    end
  end

  on_linux do
    on_arm do
      url "https://github.com/aurelius15/lode/releases/download/v0.5.1/lode_0.5.1_linux_arm64.tar.gz"
      sha256 "598250c039ca68a8ff6f80ca9fcea4ddd3bdcdf116b0fbfdceab2bcc6d410b6a"
    end
    on_intel do
      url "https://github.com/aurelius15/lode/releases/download/v0.5.1/lode_0.5.1_linux_amd64.tar.gz"
      sha256 "e5f832bf2756110e0aa02e70ff2c353283814b8ced7c6d8c1c3b682d098cde78"
    end
  end

  def install
    if build.head?
      ENV["CGO_ENABLED"] = "0"
      commit = Utils.safe_popen_read("git", "rev-parse", "--short", "HEAD").chomp
      date = Utils.safe_popen_read("git", "show", "-s", "--format=%cs", "HEAD").chomp
      ldflags = "-s -w -X main.version=#{version} -X main.commit=#{commit} -X main.date=#{date}"
      system "go", "build", *std_go_args(ldflags: ldflags), "./cmd/lode"
      system "go", "run", "./tools/genman", "-o", "lode.1", "-version", version.to_s, "-date", date
      man1.install "lode.1"
    else
      bin.install "lode"
      man1.install "manpages/lode.1.gz"
    end
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/lode --version")
  end
end
