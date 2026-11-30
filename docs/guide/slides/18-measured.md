# Measured, not assumed

Every change has to pass the same gates before it merges. Search quality is a number scored against a recorded baseline, not an impression.

<!-- svggod gates
version: 1
diagram: flow
title: A change passing through the gates
description: A change enters the pull request gate, where contract and golden tests, the retrieval benchmark, living-system scenarios and the race detector with fuzz seeds all have to pass before it is merged. After the merge, a nightly run scores retrieval again with the real embedding model and publishes a report.
direction: right
nodes:
  - { id: change, label: A change, kind: document }
  - { id: goldens, label: Contract and golden tests }
  - { id: bench, label: Retrieval benchmark, emphasis: true }
  - { id: scenarios, label: Living-system scenarios }
  - { id: race, label: Race detector and fuzz seeds }
  - { id: merged, label: Merged, kind: state }
  - { id: nightly, label: Real-model report, kind: document }
groups:
  - { id: gate, label: Every pull request, members: [goldens, bench, scenarios, race] }
edges:
  - "change -> gate"
  - "gate -> merged: all pass"
  - { from: merged, to: nightly, label: "every night", style: async }
-->

![A change passing through the gates. A change enters the pull request gate, where contract and golden tests, the retrieval benchmark, living-system scenarios and the race detector with fuzz seeds all have to pass before it is merged. After the merge, a nightly run scores retrieval again with the real embedding model and publishes a report.](diagrams/18-measured-gates.svg)

- `make eval` runs the retrieval benchmark and fails on a ranking regression.
- Scenarios script agents and a human over time, check invariants after every step, and are drawn as pictures.
