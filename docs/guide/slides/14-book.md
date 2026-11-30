# A knowledge base you can read as a book

The pages the assistant wrote read from the top down: overview, chapters, detail. The book is put together on every read, never stored as a copy.

<!-- svggod book
version: 1
diagram: layers
title: How the pages become a book
description: Entity pages are written from passages, chapter pages from entity pages, and the overview from the chapters. The outline says which pages belong to which chapter and in what order. The book is a view over these stored pieces, built each time for the export folder and the web UI.
direction: down
nodes:
  - { id: passages, label: Passages, kind: datastore }
  - { id: pages, label: Entity pages, kind: document }
  - { id: chapters, label: Chapter pages, kind: document }
  - { id: overview, label: Overview, kind: document }
  - { id: outline, label: Outline, kind: document }
  - { id: book, label: The book, emphasis: true }
  - { id: export, label: Export folder }
  - { id: ui, label: Web UI }
groups:
  - { id: sources, label: What was saved, members: [passages] }
  - { id: stored, label: What the assistant wrote, members: [pages, chapters, overview, outline] }
  - { id: view, label: "Built on every read, never stored", members: [book] }
  - { id: readers, label: Where you read it, members: [export, ui] }
edges:
  - "passages -> pages"
  - "pages -> chapters"
  - "chapters -> overview"
  - "outline ..> pages: groups"
  - "stored -> book"
  - "book -> export"
  - "book -> ui"
-->

![How the pages become a book. Entity pages are written from passages, chapter pages from entity pages, and the overview from the chapters. The outline says which pages belong to which chapter and in what order. The book is a view over these stored pieces, built each time for the export folder and the web UI.](diagrams/14-book-book.svg)

- `memors-mcp outline show` prints the outline; `outline apply` replaces it.
- `memors-mcp export --md` writes a folder mdBook or GitBook can publish.
- Export and web UI show the same order.
