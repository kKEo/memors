# Source in, source out

Everything goes in with its source, is kept in one file, and comes back with its address, how far it is trusted and why it ranked.

<!-- svggod idea
version: 1
diagram: flow
title: In, kept, out
description: Documents go in through the ingest tool and facts through the remember tool, each with its source. They are kept in one SQLite file. The search and read tools return results that carry an address, a trust level and the reason for their rank.
direction: right
nodes:
  - { id: docs, label: Documents, kind: document }
  - { id: facts, label: Facts, kind: box }
  - { id: file, label: One SQLite file, kind: datastore, emphasis: true }
  - { id: results, label: Results, kind: box }
edges:
  - "docs -> file: ingest"
  - "facts -> file: remember"
  - "file -> results: search, read"
notes:
  - { attach: results, text: "Each carries address, trust, why", side: bottom }
groups:
  - { id: in, label: In, members: [docs, facts] }
  - { id: kept, label: Kept, members: [file] }
  - { id: out, label: Out, members: [results] }
-->

![In, kept, out. Documents go in through the ingest tool and facts through the remember tool, each with its source. They are kept in one SQLite file. The search and read tools return results that carry an address, a trust level and the reason for their rank.](diagrams/03-idea-idea.svg)

- In: `ingest` stores a document, `remember` records one fact.
- Out: `search` finds passages, `read` opens an address.
- Ask `search` for `explain` to see the reason.
