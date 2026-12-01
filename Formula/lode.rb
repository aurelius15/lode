# Homebrew formula for lode. The repository is private, so it is its own
# tap and the source is fetched over SSH with your own GitHub access:
#
#   brew tap aurelius15/lode git@github.com:aurelius15/lode.git
#   brew install aurelius15/lode/lode          # the release below
#   brew install --HEAD aurelius15/lode/lode   # main
#
# A release bumps the tag below in the PR that is then tagged
# (docs/releasing.md); the release workflow refuses a tag that does not
# match it.
class Lode < Formula
  desc "Terminal UI for MySQL, MariaDB, PostgreSQL, Redis/Valkey and Kafka"
  homepage "https://github.com/aurelius15/lode"
  url "ssh://git@github.com/aurelius15/lode.git", tag: "v0.2.0", using: :git
  head "ssh://git@github.com/aurelius15/lode.git", branch: "main", using: :git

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
