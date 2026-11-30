# It runs on your computer

An assistant starts its own `memors-mcp serve`, or several share one `memors-mcp serve --http`. Each knowledge base is one SQLite file under `~/.memors-mcp/kb/`.

<!-- svggod runs
version: 1
diagram: flow
title: Where memors-mcp runs
description: One assistant starts its own memors-mcp serve process over stdio, and two other assistants share one memors-mcp serve --http process. Each process opens a knowledge base, which is one SQLite file in the kb folder. The embedding model is cached on the same computer after a one-time download.
direction: right
nodes:
  - { id: a1, label: Assistant, kind: client }
  - { id: a2, label: Assistant, kind: client }
  - { id: a3, label: Assistant, kind: client }
  - { id: stdio, label: memors-mcp serve, kind: service, emphasis: true }
  - { id: http, label: memors-mcp serve --http, kind: service, emphasis: true }
  - { id: kb1, label: notes.db, kind: datastore }
  - { id: kb2, label: team.db, kind: datastore }
groups:
  - { id: procs, label: memors-mcp on your computer, members: [stdio, http] }
  - { id: kbs, label: "~/.memors-mcp/kb/", members: [kb1, kb2] }
edges:
  - "a1 -> stdio: starts, stdio"
  - "a2 -> http: HTTP"
  - "a3 -> http"
  - "procs -> kbs: opens"
notes:
  - { attach: procs, text: Embedding model cached locally, side: bottom }
-->

![Where memors-mcp runs. One assistant starts its own memors-mcp serve process over stdio, and two other assistants share one memors-mcp serve --http process. Each process opens a knowledge base, which is one SQLite file in the kb folder. The embedding model is cached on the same computer after a one-time download.](diagrams/04-where-it-runs-runs.svg)

- Set `MEMORS_HOME` to move the folder; the files then live in `$MEMORS_HOME/kb/`.
- The embedding model, about 195 MB, is downloaded once; nothing else leaves your computer.
