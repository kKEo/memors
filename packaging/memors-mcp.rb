# The Homebrew formula for memors-mcp. This copy is the source: the Release workflow (scripts/homebrew.sh)
# fills in the release's url and sha256, adds the bottle block and pushes the result to kKEo/homebrew-tap.
# Change the formula here, never in the tap: the next release overwrites the tap.
class MemorsMcp < Formula
  desc "Local MCP knowledge base server with semantic search for coding agents"
  homepage "https://github.com/kKEo/memors"
  # Placeholders: homebrew.sh replaces these two lines at every release.
  url "https://github.com/kKEo/memors/releases/download/v0.0.0/memors-mcp_0.0.0_darwin_arm64.tar.gz"
  sha256 "0000000000000000000000000000000000000000000000000000000000000000"
  license "MIT"

  livecheck do
    url :stable
    strategy :github_latest
  end

  # The formula installs the darwin_arm64 GoReleaser archive; the bottle is labelled arm64_sonoma.
  depends_on arch: :arm64
  depends_on macos: :sonoma

  def install
    bin.install "memors-mcp"
    doc.install "README.md", "SKILL.md"
  end

  test do
    # The version check is what catches a formula that points at the wrong archive.
    assert_match "memors-mcp #{version}", shell_output("#{bin}/memors-mcp version")
  end
end
