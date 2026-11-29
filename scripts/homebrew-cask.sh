#!/bin/bash
# Write the Homebrew cask for a release into a tap and check it.
#
#   homebrew-cask.sh <cask-source> <version> <zip-sha256> <tap>
#
#   cask-source  the cask kept in the project, e.g. packaging/memors-tray.rb; its file name is the cask's token
#   version      e.g. 1.6.15 (no leading v)
#   zip-sha256   SHA-256 of the release's app zip
#   tap          tap to write into, e.g. kkeo/tap; it must already be tapped
#
# Leaves <tap>/Casks/<token>.rb with version and sha256 filled in, uncommitted. Used by the Release workflow.
set -euo pipefail

[ $# -ge 4 ] || { sed -n '2,10p' "$0"; exit 2; }
SOURCE="$1" VERSION="$2" SHA="$3" TAP="$4"
[ -f "$SOURCE" ] || { echo "no cask source $SOURCE"; exit 1; }
TOKEN="$(basename "$SOURCE" .rb)"
[[ "$SHA" =~ ^[0-9a-f]{64}$ ]] || { echo "not a SHA-256: $SHA"; exit 1; }
[[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "not a release version: $VERSION"; exit 1; }

export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_ANALYTICS=1 HOMEBREW_NO_INSTALL_CLEANUP=1
TAP_DIR="$(brew --repository "$TAP")"
[ -d "$TAP_DIR" ] || { echo "tap $TAP is not tapped ($TAP_DIR)"; exit 1; }
CASK="$TAP_DIR/Casks/$TOKEN.rb"
mkdir -p "$TAP_DIR/Casks"

sed -e "s/__VERSION__/$VERSION/" -e "s/__SHA256__/$SHA/" "$SOURCE" > "$CASK"
! grep -q '__[A-Z0-9]*__' "$CASK" || { echo "placeholders left in $CASK"; exit 1; }

echo "== check the cask $TAP/$TOKEN $VERSION"
brew style "$CASK"
# Homebrew loads casks from a third-party tap only once they are trusted.
brew trust --cask "$TAP/$TOKEN"
brew audit --cask --online "$TAP/$TOKEN"
grep -E '^  (version|sha256) ' "$CASK"
