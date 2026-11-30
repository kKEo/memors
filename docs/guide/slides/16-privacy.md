# What leaves your computer

The server makes one outbound call: a one-time download of the embedding model, about 195 MB. It never fetches URLs and never calls an LLM.

<!-- svggod outbound
version: 1
diagram: flow
title: What leaves your computer
description: On your computer, memors-mcp keeps the knowledge base in owner-only files and downloads its embedding model from Hugging Face once. The optional MemoRS Tray app checks GitHub for updates daily and its Ask feature sends the question and retrieved passages to the model provider. The assistant app also sends what it reads to its model provider.
direction: right
effort: high
nodes:
  - { id: app, label: Assistant app, kind: client }
  - { id: memors, label: memors-mcp, kind: service, emphasis: true }
  - { id: file, label: Owner-only files, kind: datastore }
  - { id: tray, label: MemoRS Tray (optional), kind: client }
  - { id: hf, label: Hugging Face, kind: external }
  - { id: provider, label: Model provider, kind: external }
  - { id: github, label: GitHub, kind: external }
groups:
  - { id: local, label: Your computer, members: [app, memors, file, tray] }
edges:
  - "app <-> memors"
  - "memors -> file"
  - { from: memors, to: hf, label: "model, once", style: async }
  - { from: app, to: provider, label: "what it reads", style: async }
  - { from: tray, to: provider, label: "Ask", style: async }
  - { from: tray, to: github, label: "daily update check", style: async }
-->

![What leaves your computer. On your computer, memors-mcp keeps the knowledge base in owner-only files and downloads its embedding model from Hugging Face once. The optional MemoRS Tray app checks GitHub for updates daily and its Ask feature sends the question and retrieved passages to the model provider. The assistant app also sends what it reads to its model provider.](diagrams/16-privacy-outbound.svg)

- Files are owner-only: folders `0700`, files `0600`.
- The assistant is a cloud model: it sees what it reads.
- MemoRS Tray checks GitHub daily (can be turned off); its Ask runs Claude.
