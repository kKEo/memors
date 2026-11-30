# Everything kept has an address

A source has documents, one per revision. Each document is split into passages, and a fact can point at the passage that backs it.

<!-- svggod model
version: 1
diagram: flow
title: What the knowledge base keeps
description: A source has document revisions, each document is split into passages, and a fact points at the passage that is its evidence. Each of the four has a memo address, such as memo://source/{id}, memo://doc/{id}, memo://chunk/{id} and memo://fact/{id}.
direction: right
nodes:
  - { id: source, label: Source, kind: external }
  - { id: doc, label: Document, kind: document }
  - { id: chunk, label: Passage, kind: box, emphasis: true }
  - { id: fact, label: Fact, kind: box }
edges:
  - "source -> doc: revisions"
  - "doc -> chunk: split into"
  - "chunk -> fact: evidence for"
notes:
  - { attach: source, text: "memo://source/{id}", side: bottom }
  - { attach: doc, text: "memo://doc/{id}", side: bottom }
  - { attach: chunk, text: "memo://chunk/{id}", side: bottom }
  - { attach: fact, text: "memo://fact/{id}", side: bottom }
-->

![What the knowledge base keeps. A source has document revisions, each document is split into passages, and a fact points at the passage that is its evidence. Each of the four has a memo address, such as memo://source/{id}, memo://doc/{id}, memo://chunk/{id} and memo://fact/{id}.](diagrams/06-what-goes-in-model.svg)

- A changed document becomes a new revision; the old one is kept as history.
- Search returns passages, and `read` opens any address.
