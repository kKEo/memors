# How it got here

It began as a small journal server and was rebuilt from scratch as a knowledge base in October 2026. Measurement came first; version 1.0 then fixed the contract.

<!-- svggod history
version: 1
diagram: timeline
title: The history of memors-mcp
description: Seven milestones in three phases. Journal, a Go journal server in May 2026 and the first benchmark baseline in version 0.3.0 in September. Rebuild, version 1.0.0 on 2 October fixes the contract and versions 1.1 to 1.4 on 3 October add the graph index, pages and a web view. Reach, version 1.5.0 on 8 October brings the shared HTTP server and the tray, 1.6.4 on 18 October the living-system scenarios, and 1.7.1 on 30 November the Homebrew install.
nodes:
  - { id: journal, label: Journal server in Go, when: May 2026 }
  - { id: baseline, label: First benchmark baseline, when: 4 Sep · 0.3.0 }
  - { id: contract, label: "Rebuilt, contract fixed", when: 2 Oct · 1.0.0, emphasis: true }
  - { id: layers, label: "Graph index, pages, web view", when: 3 Oct · 1.1–1.4 }
  - { id: http, label: Shared server and tray, when: 8 Oct · 1.5.0 }
  - { id: scenarios, label: Living-system scenarios, when: 18 Oct · 1.6.4 }
  - { id: brew, label: Homebrew install, when: 30 Nov · 1.7.1 }
groups:
  - { id: era1, label: Journal, members: [journal, baseline] }
  - { id: era2, label: Rebuild, members: [contract, layers] }
  - { id: era3, label: Reach, members: [http, scenarios, brew] }
-->

![The history of memors-mcp. Seven milestones in three phases. Journal, a Go journal server in May 2026 and the first benchmark baseline in version 0.3.0 in September. Rebuild, version 1.0.0 on 2 October fixes the contract and versions 1.1 to 1.4 on 3 October add the graph index, pages and a web view. Reach, version 1.5.0 on 8 October brings the shared HTTP server and the tray, 1.6.4 on 18 October the living-system scenarios, and 1.7.1 on 30 November the Homebrew install.](diagrams/19-history-history.svg)

- 1.0 fixes the contract: tool names and parameters, `memo://` addresses, the explain fields, the export format.
- Renamed from memo-mcp to memors-mcp on 10 October 2026 (v1.6.0).
