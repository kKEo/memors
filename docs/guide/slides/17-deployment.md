# One knowledge base, one engine

Each assistant session can start its own copy of memors-mcp, or all sessions can share one long-running server.

<!-- svggod shapes
version: 1
diagram: compare
title: Two ways to run memors-mcp
description: Left, a copy per session, two assistant sessions each start their own memors-mcp serve, and both copies open the same knowledge base. Right, one shared server, the two sessions connect to a single long-running memors-mcp serve --http, which alone opens the knowledge base.
nodes:
  - { id: p-s, label: Two sessions, kind: client, match: sessions }
  - { id: p-e, label: Two copies of serve, kind: service, match: engine }
  - { id: p-kb, label: Knowledge base, kind: datastore, match: kb }
  - { id: s-s, label: Two sessions, kind: client, match: sessions }
  - { id: s-srv, label: One serve --http, kind: service, emphasis: true, match: engine }
  - { id: s-kb, label: Knowledge base, kind: datastore, match: kb }
groups:
  - { id: per, label: A copy per session, members: [p-s, p-e, p-kb] }
  - { id: shared, label: One shared server, members: [s-s, s-srv, s-kb] }
edges:
  - "p-s -> p-e: each starts"
  - "p-e -> p-kb"
  - "s-s -> s-srv: connect"
  - "s-srv -> s-kb"
-->

![Two ways to run memors-mcp. Left, a copy per session, two assistant sessions each start their own memors-mcp serve, and both copies open the same knowledge base. Right, one shared server, the two sessions connect to a single long-running memors-mcp serve --http, which alone opens the knowledge base.](diagrams/17-deployment-shapes.svg)

- Per session: the client starts `memors-mcp serve` itself.
- Shared: you start `memors-mcp serve --http` once; on macOS the optional MemoRS Tray can start and stop it.
- A plain `serve` refuses to start while a shared server owns the same knowledge base.
