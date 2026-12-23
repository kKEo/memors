# Commands and flags

Running `memors-mcp` with no arguments is the same as `memors-mcp serve`. `memors-mcp --help` prints
the summary. Flags may come before or after positional arguments.

**Opens** shows how each command opens the knowledge base:

- **rw**: creates and migrates the file.
- **rw, no create**: migrates, but refuses a missing file.
- **ro**: never writes, and refuses a missing or out-of-date file.

## Server and UI

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp serve` | rw | MCP server on stdio. `--metrics-addr 127.0.0.1:PORT` exposes `/metrics` on loopback (default `$MEMORS_METRICS_ADDR`, off when empty). Starts a background backfill and reindex for the current model. Refuses to start when a `serve --http` process already serves the same knowledge-base file (see `MEMORS_SERVE_SHARED`). `--http 127.0.0.1:PORT` (default `$MEMORS_HTTP_ADDR`) serves MCP over HTTP at `/mcp` instead of stdio, with the web UI and its live pages at `/` and metrics at `/metrics`, all on one port. `--allow-remote` permits a non-loopback `--http` address; it then also needs TLS (`--tls-cert`/`--tls-key`, or `--behind-proxy`), `--public-url`, and authentication. `--auth token\|none` (default `token` when remote or behind a proxy), `--token-file`, `--tls-client-ca` for mTLS. See [Connecting MCP clients](../install/clients.md#one-shared-server-over-http) |
| `memors-mcp http-token` | rw | Prints the bearer token for `serve --http`, creating `<MEMORS_HOME>/http-token` (0600) when missing. `--rotate` replaces it; restart the server afterwards. `--file` picks another path |
| `memors-mcp ui` | ro | Read-only web UI. `--addr` (default `127.0.0.1:0`, a random port; the URL is printed), `--allow-remote` permits a non-loopback address, `--no-model` gives keyword-only search |

## Writing

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp ingest <file\|dir\|->` | rw | Add markdown documents. `--ns` (default `default`), `--kind doc\|note\|code\|conversation`, `--uri`, `--title`, `--library`, `--version`, `--trust user\|curated` (default `user`), `--origin web\|user-said\|agent-derived`, `--context "<sentence>"`, `--embed=false` queues vectors instead of embedding now, `--tags a,b`, `--ext md,txt` (which files a directory gives), `--keep-going`, `--max-bytes <n>`, `--json` (a line per file). A file is known by its `file://` path, so ingesting it again revises it |
| `memors-mcp remember "<fact>"` | rw | Record a fact. `--ns`, `--about a,b`, `--valid-from`, `--valid-to` (YYYY-MM-DD), `--supersedes memo://fact/..`, `--evidence memo://chunk/n`, `--trust user\|curated`, `--origin`, `--no-model` |
| `memors-mcp forget <memo://doc/..\|memo://fact/..>` | rw | Retire a record. `--reason "<why>"` (required), `--redact` also erases the text |
| `memors-mcp trust ls` | ro | List records above `agent` trust |
| `memors-mcp trust promote <uri>... --to user\|curated` | rw | Raise trust (human channel; audited). Several addresses; `--if-trust agent` leaves records at another trust alone; `--json` |
| `memors-mcp trust demote <uri>... --to agent\|user` | rw | Lower trust (audited). Same flags |

## Reading and search

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp search "<q>"` | rw, no create | Hybrid search. `--mode auto\|hybrid\|keyword\|exact\|semantic`, `--ns a,b`, `--library`, `--version`, `--kind a,b`, `--min-trust agent\|user\|curated`, `--limit` (10), `--granularity chunk\|document`, `--format table\|json\|md`, `--explain`, `--max-tokens` (8000), `--profile` (default `$MEMORS_PROFILE`), `--rerank` (default `$MEMORS_RERANK`), `--no-model` |
| `memors-mcp explain "<q>" [<memo://...>]` | rw, no create | `search --explain`; with an address, the full explanation for that one result. Same flags as `search` |
| `memors-mcp read <memo://...>` | ro | Print any record with its provenance. `--history` prints the revision or supersession chain |
| `memors-mcp ls` | ro | Live documents, newest first. `--ns`, `--kind`, `--since YYYY-MM-DD`, `--limit` (50), `--json` |
| `memors-mcp facts ls` | ro | Facts. `--ns`, `--trust agent\|user\|curated`, `--as-of YYYY-MM-DD`, `--history` includes replaced facts, `--limit` (100), `--offset`, `--evidence` (with `--json`: the passage each fact cites), `--json` |
| `memors-mcp explore <name>` | ro | Walk the graph from one entity. `--ns`, `--hops 1\|2`, `--as-of`, `--json` |
| `memors-mcp export --md <dir>` | ro | Markdown files with front matter, an `_index.md` per namespace, and `README.md`, `SUMMARY.md`, `book.toml`, `.gitbook.yaml` at the root (an mdBook/GitBook source). `--ns` |
| `memors-mcp export --bundle <file> --ns <name>` | ro | One namespace with nothing lost (history, facts, graph, outline, pages) as a gzip'd JSON Lines file, mode `0600`. See [Exporting](../operations/export.md#a-namespace-bundle) |
| `memors-mcp import <file>` | rw | Load a bundle written by `export --bundle`. Refuses a namespace that exists. `--as <name>`, `--merge`, `--keep-trust` (otherwise `curated` records are stored as `user`), `--embed=false` |
| `memors-mcp export --index` | ro | A compact index for `AGENTS.md` and `CLAUDE.md`. `--ns`, `--library name[@version]`, `--max-bytes` (8192) |

## Graph and compaction

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp graph merges` | ro | Merge-candidate review queue. `--state open\|merged\|rejected\|all` (default `open`) |
| `memors-mcp graph merge <id>` / `memors-mcp graph reject <id>` | rw | Decide a merge candidate |
| `memors-mcp graph rebuild` | rw | Re-extract entity mentions. `--ns` |
| `memors-mcp compact` | rw | Create or list work items. `--ns`, `--kinds page,stale,conflict,merge,duplicate,outline,topic,overview`, `--lint`, `--no-scan` (list what is open, change nothing), `--json`, `--evidence` (with `--json`: the passages behind conflict items), `--executor ollama\|openai\|claude\|claude-foundry` (writes page, chapter and overview items with a model: `openai` is any OpenAI-compatible server, `claude` the Claude API and `claude-foundry` Claude on Microsoft Foundry, both always remote; outline items are left to you or the agent), `--model <name>` (with an executor: the model to write with, in place of `MEMORS_OLLAMA_MODEL`, `MEMORS_OPENAI_MODEL` or `MEMORS_CLAUDE_MODEL`; the deployment name on `claude-foundry`), `--apply` (with an executor; dry run otherwise; goes on to the chapters and the overview that the written pages unlock), `--allow-remote` |
| `memors-mcp submit <item-id>` | rw | Complete a work item. Pages, chapters and the overview: `--content-file f.md\|-`, `--title`. Outlines: `--outline-file o.md` (the form `outline show` prints). Conflicts: `--keep memo://fact/..`. Merges: `--accept` or `--reject`. Questions: `--answer memo://..[,memo://..]`, the addresses that now hold the answer. Any item: `--skip`, `--reason`, `--dry-run`, `--json` |
| `memors-mcp inquire "<question>"` | rw | Record that something is missing from the knowledge base (see [Open questions and experts](../lifecycle/questions.md)). `--ns` (default `default`), `--context`, `--library`, `--version`, `--about a,b`, `--tried "q1,q2"`, `--reopen` |
| `memors-mcp questions` | ro | What was asked for and not found. `--ns`, `--state open\|done\|skipped\|all` (default `open`), `--for <client name>` (only questions that client is registered for), `--json` |
| `memors-mcp expert add` / `ls` / `remove` | rw | The clients that are told about open questions; routing, not a permission. `--ns`, `--actor <client name>`, `--library`, `--sources "<text>"`; `ls` takes `--ns` and `--json` |
| `memors-mcp lint` | ro | Contradictions, orphan entities, missing and stale pages, expired facts, and holes in the book: a chapter with no page or no members, a member that is gone, a page in no chapter. `--ns`, `--json` |
| `memors-mcp tidy` | ro | What is left to tidy per namespace: open work items by kind, lint findings by kind, facts by trust. `--ns`, `--json` |
| `memors-mcp pages ls` | ro | Curated pages. `--ns`, `--stale`, `--json` |
| `memors-mcp outline show` | ro | The book's outline as an editable file: chapters, the scope of each, its members, and what is in no chapter yet. `--ns` |
| `memors-mcp outline apply <file\|->` | rw | Replace the outline with an edited file and print what changed. `--ns` (default: the namespace named in the file), `--dry-run` |

## Maintenance

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp status` | ro | File, schema version, counts, model, jobs, namespaces |
| `memors-mcp migrate` | rw, no create | Bring the file to this binary's schema version |
| `memors-mcp verify` | rw, no create | Check documents without chunks, orphan vectors and facts, missing vectors for the current model, and FTS integrity. `--repair` queues missing vectors and rebuilds broken indexes |
| `memors-mcp backfill` | rw, no create | Embed passages whose vectors are pending |
| `memors-mcp reindex` | rw, no create | Embed every passage lacking a vector for a model. `--model <id>` (default `$MEMORS_MODEL`) |

## Observability

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp metrics` | ro | Snapshot from the file: gauges, plus per-tool and search statistics from the opt-in logs. `--json`, `--since` (24h) |
| `memors-mcp log tail` | rw, no create | Recent searches, then recent tool calls. `--n` (20) |
| `memors-mcp log calls` | rw, no create | Recent tool calls with latency and outcome. `--n` (50) |
| `memors-mcp log show <id>` | rw, no create | One logged search with its full trace |
| `memors-mcp log replay` | rw, no create | Logged searches as JSON lines, ready to label as eval queries. `--n` (200) |
| `memors-mcp log prune` | rw, no create | Keep at most 10,000 rows and 30 days in both logs |

## Models, profiles and evaluation

| Command | Opens | Purpose and flags |
|---|---|---|
| `memors-mcp model ls` | ro | Registry: id, dimension, licence, stored vectors, notes; marks the selected model |
| `memors-mcp model smoke <id>\|--all` | none | Prove a model loads under the pure-Go backend, and time it |
| `memors-mcp model pull <id>` | none | Download a model and check that it loads |
| `memors-mcp model use <id>` | rw, no create | Record the knowledge base's default model. Also set `MEMORS_MODEL` in the client config |
| `memors-mcp model redownload [<id>]` | none | Discard the cached copy and download again. **Without an id it re-downloads `minilm`**, so pass the id you use |
| `memors-mcp profiles show [<name>]` | none | Every ranking constant with its derivation |
| `memors-mcp eval` | temporary | Benchmark on built-in labelled corpora. `--models hash,minilm,…`, `--profiles default,…\|all`, `--corpus notes\|kb\|all`, `--format table\|md\|json`, `--explain-failures`, `--rerank`, `--agent-proxy` |
| `memors-mcp version` | none | Build version, MCP protocol version, Go version, model directory |

## Exit codes and output

- `0` on success. `1` on a runtime error, printed as `fatal: …` on stderr. `2` on a usage error.
- Results go to stdout, and diagnostics and logs to stderr. `--json` output is stable enough to
  script against.
- The legacy flags `--stats` and `--redownload-model` still work for one more release, with a
  deprecation warning.
