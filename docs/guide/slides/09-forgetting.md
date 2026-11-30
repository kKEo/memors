# Forgetting, with a reason

`forget` retires a document or fact and always records why. The record leaves every index, and its address then answers "forgotten on … because …".

<!-- svggod states
version: 1
diagram: state
title: Live, forgotten, redacted
description: A live record is found by search. Forget with a reason makes it forgotten, so it leaves every index and is never returned by search, while its text is kept for audit. Redact, from a live or a forgotten record, also erases the stored text. A forgotten or redacted address answers with the date and the reason.
direction: right
nodes:
  - { id: begin, kind: start }
  - { id: live, label: Live }
  - { id: forgotten, label: Forgotten, emphasis: true }
  - { id: redacted, label: Redacted }
edges:
  - "begin -> live: saved"
  - "live -> forgotten: forget + reason"
  - "forgotten -> redacted: redact"
  - "live -> redacted: forget + redact"
notes:
  - { attach: forgotten, text: Out of every index; text kept for audit, side: top }
  - { attach: redacted, text: Stored text erased, side: top }
-->

![Live, forgotten, redacted. A live record is found by search. Forget with a reason makes it forgotten, so it leaves every index and is never returned by search, while its text is kept for audit. Redact, from a live or a forgotten record, also erases the stored text. A forgotten or redacted address answers with the date and the reason.](diagrams/09-forgetting-states.svg)

- A tool call may retire only records written by tools.
- Records you saved or approved need you: `memors-mcp forget`.
