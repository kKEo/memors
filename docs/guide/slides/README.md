# A memory your AI assistant can show its work from

memors-mcp is a knowledge base that lives on your computer. Your assistant fills it and searches it; every answer comes back with its source and the reason it ranked.

<!-- svggod idea
version: 1
diagram: flow
title: The idea of memors-mcp
description: An AI assistant saves documents and facts to memors-mcp and searches it. memors-mcp keeps everything in one file on your computer and returns answers with their source and a reason. You read the same knowledge base yourself.
direction: right
nodes:
  - { id: assistant, label: AI assistant, kind: client }
  - { id: memors, label: memors-mcp, kind: service, emphasis: true }
  - { id: file, label: One file on your computer, kind: datastore }
  - { id: you, label: You, kind: actor }
edges:
  - "assistant <-> memors: saves, asks"
  - "memors -> file: keeps"
  - "you <-> memors: reads, corrects"
notes:
  - { attach: memors, text: Every answer carries its source and a reason, side: top }
-->

![The idea of memors-mcp. An AI assistant saves documents and facts to memors-mcp and searches it. memors-mcp keeps everything in one file on your computer and returns answers with their source and a reason. You read the same knowledge base yourself.](diagrams/readme-idea.svg)

- Runs locally: one program, one file, no cloud.
- Works with any MCP client, such as Claude Code or Claude Desktop.
- Use the arrows at the sides of the page, or the left and right keys, to move between slides.
