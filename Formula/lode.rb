# Homebrew formula for lode. The repository is its own tap; the formula
# fetches the tagged source and builds it with Go:
#
#   brew tap aurelius15/lode https://github.com/aurelius15/lode
#   brew install aurelius15/lode/lode          # the release below
#   brew install --HEAD aurelius15/lode/lode   # main
#
# Merging a PR that bumps the tag below releases it: CI on main tags the
# merge commit and publishes the release (docs/releasing.md). It names
# stable releases only, never below the latest; CI checks both.
class Lode < Formula
  desc "Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Kafka"
  homepage "https://github.com/aurelius15/lode"
  url "https://github.com/aurelius15/lode.git", tag: "v0.5.0"
  license "MIT"
  head "https://github.com/aurelius15/lode.git", branch: "main"

  depends_on "go" => :build

  def install
    ENV["CGO_ENABLED"] = "0"
    commit = Utils.safe_popen_read("git", "rev-parse", "--short", "HEAD").chomp
    date = Utils.safe_popen_read("git", "show", "-s", "--format=%cs", "HEAD").chomp
    ldflags = "-s -w -X main.version=#{version} -X main.commit=#{commit} -X main.date=#{date}"
    system "go", "build", *std_go_args(ldflags: ldflags), "./cmd/lode"
    system "go", "run", "./tools/genman", "-o", "lode.1", "-version", version.to_s, "-date", date
    man1.install "lode.1"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/lode --version")
  end
end
