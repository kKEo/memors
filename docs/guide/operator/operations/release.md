# Release engineering

For maintainers and for operators who build their own releases.

## Pipelines

| Workflow | Trigger | Does |
|---|---|---|
| `ci.yml` | Push, pull request | gofmt, `go vet`, tests under the race detector (these include the retrieval eval gate and the `tools/list` golden), a pure-Go build and smoke run on Linux and macOS (Windows is currently disabled in the test matrix), golangci-lint, a GoReleaser snapshot that must produce five archives, and on macOS the MemoRS Tray module: vet, race tests, an end-to-end run against a real memors-mcp, and the app bundle |
| `nightly.yml` | Daily at 03:17 UTC | The eval with the hash embedder and `granite-small-r2`; uploads the report as an artifact |
| `release.yml` | Tag `v*` | Tests (without the race detector; the merge commit already passed it), then GoReleaser (five archives, `checksums.txt`), then publishes `server.json` to the MCP registry with GitHub OIDC (no stored secret). A second job on macOS then builds `MemoRS Tray.app` and attaches its zip and `.sha256` to the release; a failure there does not affect the server release. A third job publishes to Homebrew (see below) |
| `docs.yml` | Push to `master` touching `docs/guide/**`, pull requests (build only), manual | Builds the three guides with mdBook, runs `scripts/docs-check.sh`, deploys to GitHub Pages |

## Gates a change must pass

- **Eval gate**: no single query may drop a rank band, and no category mean may fall by more
  than 0.02 against `internal/eval/testdata/baseline.json`.
- **Tool-surface golden**: `internal/server/testdata/tools.golden.json` must match. Tool names,
  parameters and descriptions are the 1.x contract.
- **Docs check**: every `MEMORS_*` variable, command and metric in the code must appear in this
  guide.
- **Living-system scenarios**: every `ci`-tier file in `internal/eval/testdata/scenarios/` must
  pass, with its invariants, and the tester guide's generated scenario pages must be current.

The [tester guide](../../tester/) explains each gate, how to reproduce a failure locally, and
how to change a contract or a baseline on purpose.

## Cutting a release

```bash
make check                       # lint + race tests
make eval                        # retrieval against the baseline
make snapshot                    # local GoReleaser dry run into dist/
# write docs/eval/vX.Y.Z.md and the CHANGELOG entry
git tag -a vX.Y.Z -m "vX.Y.Z" && git push origin vX.Y.Z
```

The release notes footer points at `docs/eval/vX.Y.Z.md`. Every tag should have one.

## Homebrew

The `homebrew` job of `release.yml` publishes every release (not pre-releases) to
[kKEo/homebrew-tap](https://github.com/kKEo/homebrew-tap), after the release and tray jobs:

- `packaging/memors-mcp.rb` is the formula's source. `scripts/homebrew.sh` fills in the
  `darwin_arm64` archive's url and sha256 (from `checksums.txt`), builds a bottle labelled
  `arm64_sonoma`, installs from it, attaches it to the release, and adds the bottle block.
- `packaging/memors-tray.rb` is the cask's source. `scripts/homebrew-cask.sh` fills in the
  version and the zip's sha256 and runs `brew style` and `brew audit --cask`.
- The bottle is uploaded first. Both files are then pushed to the tap in one commit,
  `memors-mcp X.Y.Z`.

The tap's copies are **overwritten at every release**: change the files in `packaging/`, never in
the tap. The job needs the secret `HOMEBREW_TAP_TOKEN`, a fine-grained token restricted to
`kKEo/homebrew-tap` with *Contents: read and write*. Without it the job is skipped with a warning
and the run stays green. To repair a release, re-run only this job. Re-run it also after
re-uploading any release asset, or the sha256 in the tap stops matching.

`.release.toml` tells release-kit's `release-verify` what a complete release is, the tap included.

Before changing the formula, test it locally. This uninstalls any Homebrew copy of memors-mcp:

```bash
brew tap-new memorstest/tap --no-git
V=1.7.0; base=https://github.com/kKEo/memors/releases/download/v$V
gh release download v$V -p checksums.txt -D /tmp/mt
sha=$(awk -v f=memors-mcp_${V}_darwin_arm64.tar.gz '$2 == f {print $1}' /tmp/mt/checksums.txt)
BOTTLE_TAG=arm64_sonoma scripts/homebrew.sh packaging/memors-mcp.rb $V "$sha" memorstest/tap \
    "$base" /tmp/mt/bottles "$base/memors-mcp_${V}_darwin_arm64.tar.gz"
brew uninstall memors-mcp && brew untap memorstest/tap
```

It passes when it ends by printing the bottle block. The cask script takes the tray zip's
`.sha256` the same way.

## Versioning

Semantic versioning over the 1.x contract: tool names and parameters, `memo://` addresses,
explain field names and the export front matter. Schema migrations are additive and are
listed in [Upgrading and migrations](../install/upgrading.md).
