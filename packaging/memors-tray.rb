# The Homebrew cask for MemoRS Tray. This copy is the source: the Release workflow
# (scripts/homebrew-cask.sh) fills in the version and sha256 and pushes the result to
# kKEo/homebrew-tap as Casks/memors-tray.rb. Change the cask here, never in the tap.
cask "memors-tray" do
  version "__VERSION__"
  sha256 "__SHA256__"

  url "https://github.com/kKEo/memors/releases/download/v#{version}/memors-tray_#{version}_darwin_universal.zip"
  name "MemoRS Tray"
  desc "Menu-bar app for the memors-mcp knowledge base server"
  homepage "https://github.com/kKEo/memors"

  livecheck do
    url :url
    strategy :github_latest
  end

  # Universal build with MACOSX_DEPLOYMENT_TARGET=12.0 (tray/scripts/build-app.sh).
  depends_on macos: :monterey

  app "MemoRS Tray.app"

  uninstall launchctl: [
    "io.github.kkeo.memo-tray",
    "io.github.kkeo.memors-tray",
  ]

  # ~/.memors-mcp holds the knowledge base shared with memors-mcp, so it is not zapped.
  zap trash: [
    "~/Library/LaunchAgents/io.github.kkeo.memo-tray.plist",
    "~/Library/LaunchAgents/io.github.kkeo.memors-tray.plist",
  ]

  caveats <<~EOS
    MemoRS Tray is ad-hoc signed, not notarised. On first open, allow it under
    System Settings > Privacy & Security.
  EOS
end
