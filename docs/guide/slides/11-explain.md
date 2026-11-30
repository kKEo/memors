# Every result says why

A result is never a bare snippet: it says where it came from and how well it matched. Ask for `explain` and it shows the numbers behind its rank.

<!-- svggod why
version: 1
diagram: sequence
title: A search that explains itself
description: The assistant sends a search with the explain format to memors-mcp. memors-mcp runs the retrieval arms and gets back each arm's ranking. It returns results that each carry an address, provenance, trust and a relevance band, plus per-arm ranks, the recency factor and a trace of the query. A question about nothing in the knowledge base returns zero results with a reason.
nodes:
  - { id: assistant, label: Assistant, kind: client }
  - { id: memors, label: memors-mcp, kind: service, emphasis: true }
  - { id: arms, label: Retrieval arms }
edges:
  - { id: ask, from: assistant, to: memors, label: search with explain }
  - { id: run, from: memors, to: arms, label: run }
  - { id: ranks, from: arms, to: memors, label: rank per arm, style: async }
  - { id: answer, from: memors, to: assistant, label: results with why, style: async }
  - { id: nothing, from: assistant, to: memors, label: unknown topic }
  - { id: empty, from: memors, to: assistant, label: "zero results, a reason", style: async }
notes:
  - { attach: answer, text: "Address, provenance, trust, relevance band, per-arm ranks, recency, trace", side: bottom }
-->

![A search that explains itself. The assistant sends a search with the explain format to memors-mcp. memors-mcp runs the retrieval arms and gets back each arm's ranking. It returns results that each carry an address, provenance, trust and a relevance band, plus per-arm ranks, the recency factor and a trace of the query. A question about nothing in the knowledge base returns zero results with a reason.](diagrams/11-explain-why.svg)

- Always: address, provenance, trust and a relevance band.
- With `response_format: explain`: per-arm ranks and contributions, the recency factor, a per-query trace.
- Same numbers in the terminal: `memors-mcp search "<q>" --explain`.
