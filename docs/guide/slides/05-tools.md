# Eleven tools, one knowledge base

The assistant works with the knowledge base through eleven tools, and each one has a single job.

<!-- svggod tools
version: 1
diagram: layers
title: The eleven tools by purpose
description: The eleven tools of memors-mcp in four bands. Put in holds ingest and remember. Get out holds search, read, explore and inquire. Keep tidy holds forget, compact and submit. Oversee holds promote and status.
direction: down
nodes:
  - { id: ingest, label: ingest }
  - { id: remember, label: remember }
  - { id: search, label: search, emphasis: true }
  - { id: read, label: read }
  - { id: explore, label: explore }
  - { id: inquire, label: inquire }
  - { id: forget, label: forget }
  - { id: compact, label: compact }
  - { id: submit, label: submit }
  - { id: promote, label: promote }
  - { id: status, label: status }
groups:
  - { id: put, label: Put in, members: [ingest, remember] }
  - { id: get, label: Get out, members: [search, read, explore, inquire] }
  - { id: tidy, label: Keep tidy, members: [forget, compact, submit] }
  - { id: oversee, label: Oversee, members: [promote, status] }
-->

![The eleven tools by purpose. The eleven tools of memors-mcp in four bands. Put in holds ingest and remember. Get out holds search, read, explore and inquire. Keep tidy holds forget, compact and submit. Oversee holds promote and status.](diagrams/05-tools-tools.svg)

- `promote` only asks: a person decides whether to raise trust.
- `inquire` records what a search did not find, for a client that can reach the sources.
- `compact` proposes tidying work and `submit` hands it back; the server never calls a language model.
