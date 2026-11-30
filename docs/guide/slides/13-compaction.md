# The assistant keeps it tidy; the server never writes

`compact` proposes tidying work, the assistant writes and decides, and `submit` hands it back. The server never calls a language model.

<!-- svggod tidy
version: 1
diagram: sequence
title: Compaction between the assistant and memors-mcp
description: The assistant calls compact and memors-mcp returns work items with the material for each. The assistant writes a page or makes a decision, submits it as a dry run and gets back a diff and checks. It then submits for real, and memors-mcp stores the page as derived together with the passages it cites.
nodes:
  - { id: assistant, label: Assistant, kind: client, emphasis: true }
  - { id: memors, label: memors-mcp, kind: service }
  - { id: kb, label: Knowledge base, kind: datastore }
edges:
  - { id: propose, from: assistant, to: memors, label: compact }
  - { id: items, from: memors, to: assistant, label: work items, style: async }
  - { id: write, from: assistant, to: assistant, label: write or decide }
  - { id: dry, from: assistant, to: memors, label: "submit, dry_run" }
  - { id: diff, from: memors, to: assistant, label: diff and checks, style: async }
  - { id: hand, from: assistant, to: memors, label: submit }
  - { id: store, from: memors, to: kb, label: derived page }
-->

![Compaction between the assistant and memors-mcp. The assistant calls compact and memors-mcp returns work items with the material for each. The assistant writes a page or makes a decision, submits it as a dry run and gets back a diff and checks. It then submits for real, and memors-mcp stores the page as derived together with the passages it cites.](diagrams/13-compaction-tidy.svg)

- Work items: entity pages, stale pages, conflicting facts, near-duplicates, and the book's outline, chapters and overview.
- A page is stored as derived and cites its passages.
- It goes stale when a cited document is revised or forgotten.
