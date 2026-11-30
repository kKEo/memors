# One question, several ways of looking

`search` looks at the same passages in several ways at once, merges the rankings and returns only what has real evidence behind it.

<!-- svggod pipeline
version: 1
diagram: flow
title: How a search runs
description: A question passes the scope filter, then several retrieval arms rank the same passages. Keyword, semantic and fact arms run by default, the exact arm joins for code-like questions, and the entity and graph arms join for questions about how things relate. The rankings are fused, weak matches are dropped, recency is applied, and the list is cut at the first large score gap and packed to a token budget.
direction: right
nodes:
  - { id: question, label: Question, kind: client }
  - { id: scope, label: Scope filter }
  - { id: keyword, label: Keyword }
  - { id: exact, label: Exact }
  - { id: semantic, label: Semantic }
  - { id: fact, label: Fact }
  - { id: structural, label: "Entity, graph" }
  - { id: fusion, label: Rank fusion, emphasis: true }
  - { id: trim, label: "Recency, cut, pack", width: 112 }
  - { id: results, label: Results, kind: document }
groups:
  - { id: arms, label: Retrieval arms, members: [keyword, exact, semantic, fact, structural] }
edges:
  - "question -> scope"
  - "scope -> arms"
  - "arms -> fusion"
  - "fusion -> trim"
  - "trim -> results"
notes:
  - { attach: trim, text: "Weak matches are dropped first", side: top }
-->

![How a search runs. A question passes the scope filter, then several retrieval arms rank the same passages. Keyword, semantic and fact arms run by default, the exact arm joins for code-like questions, and the entity and graph arms join for questions about how things relate. The rankings are fused, weak matches are dropped, recency is applied, and the list is cut at the first large score gap and packed to a token budget.](diagrams/10-search-pipeline.svg)

- Keyword, semantic and fact arms run by default; exact joins for code-like questions, entity and graph for questions about relations.
- Filters apply inside every arm, before ranking.
- Nothing strong enough means zero results, with a reason.
