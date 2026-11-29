#!/bin/bash
# Write the Homebrew formula for a release into a tap, build and test a bottle, and add the bottle block.
#
#   homebrew.sh <formula-source> <version> <archive-sha256> <tap> <bottle-root-url> <out-dir> <archive-url>
#
#   formula-source   the formula kept in the project, e.g. packaging/tool.rb; its file name is the formula's name
#   version          e.g. 0.2.3
#   archive-sha256   SHA-256 of the release archive the formula installs from
#   tap              tap to write into, e.g. owner/tap; it must already be tapped (a clone under brew --repository)
#   bottle-root-url  where the bottles will be downloaded from, e.g. the GitHub release's download URL
#   out-dir          the bottle files are left here under the names Homebrew downloads them by
#   archive-url      the archive's URL; a file:// URL for testing a local build
#
# BOTTLE_TAG=arm64_sonoma relabels the bottle for the oldest macOS it supports. Homebrew pours a bottle on its
# own macOS version and newer ones, so one bottle of prebuilt binaries then covers every user, whichever macOS
# the build machine has. Leave it unset for a formula that compiles: such a bottle fits its build system only.
#
# Leaves <tap>/Formula/<name>.rb with url, sha256 and bottle block filled in, uncommitted, and the formula
# installed from the bottle. Used by the Release workflow.
#
# For a formula that installs prebuilt binaries the bottle only repackages them. Its point is that installing
# a bottle, unlike a formula without one, does not need current Command Line Tools.
set -euo pipefail

[ $# -ge 7 ] || { sed -n '2,13p' "$0"; exit 2; }
SOURCE="$1" VERSION="$2" SHA="$3" TAP="$4" ROOT_URL="$5" OUT="$6" URL="$7"
[ -f "$SOURCE" ] || { echo "no formula source $SOURCE"; exit 1; }
NAME="$(basename "$SOURCE" .rb)"
[[ "$SHA" =~ ^[0-9a-f]{64}$ ]] || { echo "not a SHA-256: $SHA"; exit 1; }

export HOMEBREW_NO_AUTO_UPDATE=1 HOMEBREW_NO_ANALYTICS=1 HOMEBREW_NO_INSTALL_CLEANUP=1
TAP_DIR="$(brew --repository "$TAP")"
[ -d "$TAP_DIR" ] || { echo "tap $TAP is not tapped ($TAP_DIR)"; exit 1; }
FORMULA="$TAP_DIR/Formula/$NAME.rb"
mkdir -p "$TAP_DIR/Formula" "$OUT"
OUT="$(cd "$OUT" && pwd)"

echo "== formula $VERSION"
# The source formula with this release's url and sha256, without any bottle block of an earlier release.
ruby -e '
  src, url, sha = File.read(ARGV[0]), ARGV[1], ARGV[2]
  src = src.sub(/^  url ".*"$/) { %(  url "#{url}") }.sub(/^  sha256 ".*"$/) { %(  sha256 "#{sha}") }
  src = src.sub(/^  bottle do\n.*?^  end\n\n?/m, "")
  print src
' "$SOURCE" "$URL" "$SHA" > "$FORMULA"

echo "== build the bottle"
brew uninstall --force "$NAME" >/dev/null 2>&1 || true
brew install --build-bottle "$TAP/$NAME"
brew test "$TAP/$NAME"
WORK="$(mktemp -d)"
(cd "$WORK" && brew bottle --json --no-rebuild --root-url "$ROOT_URL" "$TAP/$NAME")

# brew bottle names the file <name>--<version>.<tag>.bottle.tar.gz; it is downloaded as the JSON's "filename".
for json in "$WORK"/*.bottle.json; do
    if [ -n "${BOTTLE_TAG:-}" ]; then
        ruby -rjson -e '
          path, tag = ARGV
          data = JSON.parse(File.read(path))
          data.each_value do |f|
            f["bottle"]["tags"] = f["bottle"]["tags"].to_h do |old, t|
              t["filename"] = t["filename"].sub(".#{old}.bottle.", ".#{tag}.bottle.")
              [tag, t]
            end
          end
          File.write(path, JSON.pretty_generate(data))
        ' "$json" "$BOTTLE_TAG"
    fi
    ruby -rjson -e '
      JSON.parse(File.read(ARGV[0])).each_value do |f|
        f["bottle"]["tags"].each_value { |t| puts "#{t["local_filename"]}\t#{t["filename"]}" }
      end
    ' "$json" | while IFS=$'\t' read -r local remote; do
        mv "$WORK/$local" "$OUT/$remote"
        echo "bottle: $OUT/$remote"
    done
done

echo "== add the bottle block"
brew bottle --merge --write --no-commit "$WORK"/*.bottle.json
rm -rf "$WORK"

echo "== install from the bottle"
# The formula downloads the bottle from <bottle-root-url>, which the Release workflow fills only after this
# script. Put the bottle in Homebrew's download cache under the name the formula expects, so the install
# below takes it from there, checks it against the formula's sha256 and pours it as a user's Mac would.
CACHE="$(brew --cache "$TAP/$NAME")"
case "$CACHE" in
    *.bottle.tar.gz) ;;
    *) echo "the formula has no bottle for this Mac (cache path: $CACHE)"; exit 1 ;;
esac
# The cache file ends in <version>.<tag>.bottle.tar.gz (the part before differs between Homebrew versions);
# the bottle in $OUT is <name>-<version>.<tag>.bottle.tar.gz.
TAG="${CACHE##*"$VERSION".}"
TAG="${TAG%.bottle.tar.gz}"
[[ "$TAG" =~ ^[a-z0-9_]+$ ]] || { echo "no bottle tag in the cache path $CACHE"; exit 1; }
BOTTLE="$OUT/$NAME-$VERSION.$TAG.bottle.tar.gz"
[ -f "$BOTTLE" ] || { echo "no bottle $BOTTLE for the cache path $CACHE"; exit 1; }
mkdir -p "$(dirname "$CACHE")"
cp "$BOTTLE" "$CACHE"
brew uninstall "$NAME"
LOG="$(mktemp)"
brew install "$TAP/$NAME" 2>&1 | tee "$LOG"
grep -q 'Pouring .*\.bottle\.tar\.gz' "$LOG" || { echo "$NAME was not installed from the bottle"; rm -f "$LOG"; exit 1; }
rm -f "$LOG"
brew test "$TAP/$NAME"
grep -A4 '^  bottle do' "$FORMULA"
