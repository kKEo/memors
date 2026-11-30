# You can read all of it

The knowledge base is not a black box. You open the same data the assistant uses, and see the same numbers.

<!-- svggod ways
version: 1
diagram: flow
title: The human side of the knowledge base
description: You reach the knowledge base in four ways - a read-only web page, search in the terminal, exported markdown files, and on macOS the optional menu-bar app MemoRS Tray. All of them show the same knowledge base the AI assistant uses.
direction: down
nodes:
  - { id: you, label: You, kind: actor }
  - { id: ui, label: Web page, kind: client }
  - { id: term, label: Terminal, kind: client }
  - { id: export, label: Markdown export, kind: document }
  - { id: tray, label: MemoRS Tray, kind: client }
  - { id: kb, label: Knowledge base, kind: datastore, emphasis: true }
  - { id: assistant, label: AI assistant, kind: client }
groups:
  - { id: views, label: Ways in, members: [ui, term, export, tray] }
edges:
  - "you -> ui"
  - "you -> term"
  - "you -> export"
  - "you -> tray"
  - "ui -> kb"
  - "term -> kb"
  - "export -> kb"
  - "tray -> kb"
  - "kb <-> assistant: saves, asks"
notes:
  - { attach: kb, text: The same data the assistant uses, side: left }
-->

![The human side of the knowledge base. You reach the knowledge base in four ways - a read-only web page, search in the terminal, exported markdown files, and on macOS the optional menu-bar app MemoRS Tray. All of them show the same knowledge base the AI assistant uses.](diagrams/15-human-side-ways.svg)

- `memors-mcp ui` serves the web page on your computer only.
- `memors-mcp search "<q>" --explain` shows why each result ranked.
- `memors-mcp export` writes markdown files.
