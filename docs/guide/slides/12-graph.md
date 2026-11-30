# A graph that is an index, not an oracle

The knowledge base records which passages mention which things. Search uses that graph only for questions about relations, and it always leads back to passages.

<!-- svggod routing
version: 1
diagram: flow
title: When the graph joins a search
description: Every question goes to the text arms. A routing check asks whether the question names two or more known things or asks how a known thing relates. If yes, the entity arm and the graph arm also run over the mention graph and vote in the same rank fusion. If no, only the text arms run. The explore tool walks the same mention graph by hand.
direction: right
nodes:
  - { id: question, label: Question, kind: client }
  - { id: text, label: Text arms }
  - { id: route, label: About relations?, kind: decision, emphasis: true }
  - { id: entity, label: Entity arm }
  - { id: walk, label: Graph arm }
  - { id: mentions, label: Mention graph, kind: datastore }
  - { id: fusion, label: Rank fusion }
  - { id: explore, label: explore, kind: client }
groups:
  - { id: structural, label: Structural arms, members: [entity, walk] }
edges:
  - "question -> text"
  - "question -> route"
  - "route -> structural: yes"
  - "text -> fusion"
  - "structural -> fusion"
  - "structural ..> mentions: reads"
  - "explore -> mentions: walks by hand"
-->

![When the graph joins a search. Every question goes to the text arms. A routing check asks whether the question names two or more known things or asks how a known thing relates. If yes, the entity arm and the graph arm also run over the mention graph and vote in the same rank fusion. If no, only the text arms run. The explore tool walks the same mention graph by hand.](diagrams/12-graph-routing.svg)

- Joins when the question names two or more known things, or asks how one relates.
- The graph arm runs personalised PageRank from each named thing.
- `explore` returns each neighbour with passage addresses to read.
