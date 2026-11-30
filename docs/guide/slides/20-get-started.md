# Start in ten minutes

Install one program, tell your assistant where it is, and the knowledge base is ready: save something, then ask about it.

<!-- svggod start
version: 1
diagram: flow
title: Four steps to a first answer
description: Four steps in a row. Install memors-mcp, connect a client such as Claude Code to it, save something into the knowledge base, then ask about it and get an answer with its source.
direction: right
nodes:
  - { id: install, label: Install }
  - { id: connect, label: Connect a client }
  - { id: save, label: Save something }
  - { id: ask, label: Ask about it, emphasis: true }
edges:
  - "install -> connect"
  - "connect -> save"
  - "save -> ask"
steps:
  - { text: "Install with Homebrew on a Mac with Apple silicon, or unpack a release archive.", show: [install] }
  - { text: Register memors-mcp in Claude Code or Claude Desktop and name the knowledge base., show: [connect] }
  - { text: Ask the assistant to remember a note or a document., show: [save] }
  - { text: Ask a question; the answer comes back with its source., show: [ask] }
-->

![Four steps to a first answer. Four steps in a row. Install memors-mcp, connect a client such as Claude Code to it, save something into the knowledge base, then ask about it and get an answer with its source.](diagrams/20-get-started-start.svg)

```bash
brew install kkeo/tap/memors-mcp
claude mcp add memors --env MEMORS_KB=my-project -- memors-mcp
```

[User guide](../user/) · [Operator guide](../operator/) · [Tester guide](../tester/)
