# Assistants forget, and notes cannot vouch for themselves

Every new conversation starts from nothing. A plain pile of notes helps, but it cannot say where a claim came from or whether it is still true.

<!-- svggod problem
version: 1
diagram: compare
title: Without and with memors-mcp
description: Without memors-mcp a new conversation starts blank, the assistant leans on a pile of notes, and its claims have no known source. With memors-mcp the assistant searches a knowledge base first, and every claim comes back with its source and date.
nodes:
  - { id: w-start, label: New conversation, kind: client, match: start }
  - { id: w-store, label: Pile of notes, kind: document, match: store }
  - { id: w-claim, label: "Claim, source unknown", match: claim }
  - { id: a-start, label: New conversation, kind: client, match: start }
  - { id: a-store, label: Knowledge base, kind: datastore, match: store, emphasis: true }
  - { id: a-claim, label: Claim with source and date, match: claim }
groups:
  - { id: without, label: Without memors-mcp, members: [w-start, w-store, w-claim] }
  - { id: with, label: With memors-mcp, members: [a-start, a-store, a-claim] }
edges:
  - "w-start -> w-store: rereads"
  - "w-store -> w-claim"
  - "a-start -> a-store: searches"
  - "a-store -> a-claim"
-->

![Without and with memors-mcp. Without memors-mcp a new conversation starts blank, the assistant leans on a pile of notes, and its claims have no known source. With memors-mcp the assistant searches a knowledge base first, and every claim comes back with its source and date.](diagrams/02-problem-problem.svg)

- Old and new notes look the same, so stale claims survive.
- A knowledge base keeps each item's source, date and history.
