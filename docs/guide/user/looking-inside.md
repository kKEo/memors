# Looking inside

memors-mcp includes a **browser view** of your memory. It shows everything Claude can see, in
the same order Claude would see it. It is read-only: nothing on it can change your memory, so
it is safe to explore.

## Opening it

In a terminal, using the same memory name as in your Claude setup:

```bash
MEMORS_KB=my-project memors-mcp ui
```

It prints an address such as `http://127.0.0.1:54750`. Open it in your browser. The page is
only reachable from your own computer. Press `Ctrl-C` in the terminal to stop it.

If you run memors-mcp as one shared server (`memors-mcp serve --http 127.0.0.1:8765`, see the
operator guide), the same view is already at `http://127.0.0.1:8765/`, with an extra **Live**
page. On a Mac, [the menu-bar app](menu-bar.md) shows who is connected at a glance and opens
the Live page in a window.

## What you can do there

| Page | What it shows |
|---|---|
| **Home** | What the memory holds: counts of documents, facts and summary pages, each shelf, and the most recent documents |
| **Search** | The same search Claude uses, with the "why did this rank here" table for every result |
| **Documents and passages** | The full text, where it came from, who saved it, and every earlier version |
| **Facts** | Every fact with its timeline: when it became true, when it was replaced, and by what |
| **Book** | The memory as a book, once it has an [outline](keeping-tidy.md#the-book): the overview, the chapters and the pages under each, in reading order. Open a page to read it with the contents beside it and links to the previous and next page. Chapters that are not written yet, and pages that are stale, are marked |
| **Pages** | Summary pages Claude has written, with the passages each one is based on |
| **Names** (follow a link from a page) | One person, system or term the memory mentions, with the passages about it and related names |
| **Lint** | Loose ends: contradicting facts, out-of-date summaries, expired facts, and holes in the book (a chapter with no page, a page in no chapter) |
| **Live** (only with `memors-mcp serve --http`) | What the running server is doing right now, in plain words: a one-sentence summary, how many agents are connected and what is in progress, each agent (name, version, *connected* or *left*, its calls and when it was last active), what the knowledge base holds, and what agents did since the server started, with how often and how long it usually takes. Anything that needs attention (a failed import, failed requests, no embedding model) is called out under the summary. **Show technical details** adds the tables for troubleshooting: session handles, the server's version and file, calls in flight, per-tool errors and response times (p50, p95) and ingest throughput. Reloads itself every 5 seconds; **Pause updates** stops that |
| **Ingest** | Every time something was added, from `memors-mcp ingest` or from Claude: whether it is still running, how far it got, and how it went (documents written, unchanged or failed, passages, vectors still pending, size, time, documents per second). Click a run for one row per document. While a run is in progress the page reloads itself every 2 seconds; add `?refresh=off` to stop that |
| **Status** | Size, settings, background work in progress and the last few ingests |
| **Log** | Recent questions and tool use, if you turned the log on |

## When it helps

- **Before you rely on an answer**, open its source and read it in context.
- **When results seem off**, run the same search here and look at the "why" table.
- **To show someone else** what the team's memory knows, without giving them Claude.
- **To check what Claude saved** during a long session.
