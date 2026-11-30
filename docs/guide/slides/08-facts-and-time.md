# Facts keep their history

`remember` records one fact with its evidence and validity dates. A correction passes `supersedes`: the old fact stays as history, and `as_of` answers with what was believed on a date.

<!-- svggod history
version: 1
diagram: timeline
title: A fact, its correction and two as_of questions
description: An invented example. On 10 January the fact that the API limit is 100 per minute is recorded. A question with as_of 1 March answers 100. On 3 April a correction records 200 per minute and supersedes the old fact, which is kept as history. A question with as_of 1 May answers 200.
nodes:
  - { id: old, label: "remember: limit is 100", when: 10 Jan }
  - { id: ask-old, label: "as_of 1 Mar answers 100", when: 1 Mar, kind: client }
  - { id: new, label: "supersedes: limit is 200", when: 3 Apr, emphasis: true }
  - { id: ask-new, label: "as_of 1 May answers 200", when: 1 May, kind: client }
groups:
  - { id: before, label: 100 is current, members: [old, ask-old] }
  - { id: after, label: "200 is current, 100 is history", members: [new, ask-new] }
-->

![A fact, its correction and two as_of questions. An invented example. On 10 January the fact that the API limit is 100 per minute is recorded. A question with as_of 1 March answers 100. On 3 April a correction records 200 per minute and supersedes the old fact, which is kept as history. A question with as_of 1 May answers 200.](diagrams/08-facts-and-time-history.svg)

- The example is invented: an API rate limit that changed in April.
- `as_of` follows when a fact was recorded, not when it was true.
