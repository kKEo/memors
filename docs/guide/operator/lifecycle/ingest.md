# Ingest and revisions

## The write path

![Normalise and hash; if the hash and version match the current revision, nothing is written. Otherwise one SQLite transaction writes the new revision, the chunks, both FTS5 indexes and entity mentions, and the audit row. After the commit the passages are embedded in batches of 16, or queued as a job when no model is available.](../images/write-path.svg)

1. **Normalise** line endings and whitespace, and hash the content (SHA-256).
2. **Deduplicate.** If the source's current revision has the same hash, nothing happens and the
   result says `dedup: true`. If the content differs, a new revision is created. The previous
   revision is marked superseded and stays readable with `as_of`.
3. **Chunk.** The text is split by headings, then paragraphs, then sentences, then a hard
   split. The target is about 200 estimated tokens and the cap 400, clamped to the model's
   limit, with about 40 tokens of overlap. Fenced code blocks are never split. Each passage gets
   a context header `title > section path` that the keyword index also sees.
4. **Index.** Both FTS5 indexes are filled by triggers inside the transaction. Entity mentions
   are extracted and linked.
5. **Audit**: one row per write, in the same transaction.
6. **Embed** outside the transaction, in batches of 16. If no model is available, the
   passages are queued as a job, and `backfill` or the next server start embeds them. A write
   never reports success it did not get.

A **source** is identified by its URI. A file ingested from the CLI gets the URI
`file://<absolute path>`, unless `--uri` or the front matter of an export names another.
Re-ingesting the same URI with changed content, or with a new `version`, creates a new revision
of that source; with the same content, nothing is written. So a folder can be ingested again
and again, and only the files that changed are stored.

A revision keeps the trust of its source. A tool call can therefore revise only `agent`
sources: an `ingest` that would revise a `user` or `curated` source is refused and says it
needs a human, as `forget` does. The same content is still answered with `dedup: true`.

## From the CLI

```bash
memors-mcp ingest ./docs --ns handbook --kind doc
memors-mcp ingest page.md --uri https://pkg.go.dev/google.golang.org/grpc \
  --library grpc/grpc-go --version v1.64.0 --context "gRPC-Go API docs for deadlines"
cat notes.md | memors-mcp ingest - --kind note --title "Standup 2026-10-03"
memors-mcp ingest ./big-folder --embed=false && memors-mcp backfill   # fast load, embed later
```

A directory ingest takes every `.md` file (every file with `--kind code`) and skips `_index.md`,
dot-files, folders whose name starts with a dot (`.git`, `.obsidian`), and the `README.md` and
`SUMMARY.md` of an export folder (recognised by the `book.toml` beside them), so re-ingesting an
export never turns its table of contents into documents.

| Flag | What it does |
|---|---|
| `--ext md,markdown,txt` | The file extensions a directory gives. Default `md`. |
| `--tags a,b` | Tags for the sources this run creates. |
| `--keep-going` | Skip empty files, and report a file that fails and carry on. Without it the first failure ends the run. The command still exits 1 when a file failed. |
| `--max-bytes <n>` | Skip files larger than `n` bytes. |
| `--json` | One JSON object per file (`path`, `uri`, `source_uri`, `status`, `revision`, `chunks`, `reason`, `error`), then a summary object. `status` is `new`, `revised`, `unchanged`, `skipped` or `error`. |

> **Note.** Before file paths were kept, a file ingested from the CLI had no URI, and ingesting
> it again stored it a second time. The first ingest of a file whose content is unchanged gives
> its path to the oldest such copy instead of adding another. A file that changed in the
> meantime is stored once more, as a new source. Earlier duplicates stay; `compact` lists them.

CLI writes are trust `user`, or `curated` with `--trust curated`. Origin defaults to `web`
when `--uri` is set, and to `user-said` otherwise.

## Kinds

| Kind | Ages under recency? | Typical content |
|---|---|---|
| `doc` | No | Documentation, specs, handbooks; usually versioned |
| `code` | No | Code explanations and snippets |
| `note` | Yes | Short notes, decisions, observations |
| `conversation` | Yes | Conversation summaries |

## Costs

| Step | Cost |
|---|---|
| Parse, chunk, index | About 60 documents per second without embedding |
| Embedding with `granite-small-r2` | About 0.6 s per passage on the pure-Go backend |
| Embedding with `potion` | Near instant |
| Disk | About 4.4 KB per passage before vectors, plus about 1.5 KB per passage per 384-dimension model |

For bulk loads, ingest with `--embed=false`, then run `memors-mcp backfill`, or let the server
embed in the background. See [Capacity and performance](../operations/capacity.md).

## Observing it

`memors_store_ingests_total{outcome=new|revision|dedup|error}`,
`memors_store_ingest_duration_seconds`, `memors_store_chunks_written_total`,
`memors_store_embed_batches_total{outcome}`, and `memors_kb_pending_embeddings{model}` for the
backlog.
