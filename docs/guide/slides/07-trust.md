# Trust: who vouched for what

Every record carries its provenance: the source, a trust level and its dates. The assistant can ask for more trust with `promote`; only you can grant it.

<!-- svggod levels
version: 1
diagram: state
title: Trust levels and who may change them
description: A record the assistant saves starts at trust level agent; one you save from the terminal starts at user. Only a person can promote a record, from agent to user and from user to curated, by accepting a dialog or running memors-mcp trust promote. A person can also demote it. The assistant's promote tool can only ask.
direction: right
nodes:
  - { id: begin, kind: start }
  - { id: agent, label: agent }
  - { id: user, label: user, emphasis: true }
  - { id: curated, label: curated }
edges:
  - "begin -> agent: assistant saves"
  - "agent -> user: you promote"
  - "user -> curated: you promote"
  - "curated -> agent: you demote"
notes:
  - { attach: agent, text: The assistant's promote only asks you, side: bottom }
  - { attach: user, text: What you save yourself starts here, side: top }
-->

![Trust levels and who may change them. A record the assistant saves starts at trust level agent; one you save from the terminal starts at user. Only a person can promote a record, from agent to user and from user to curated, by accepting a dialog or running memors-mcp trust promote. A person can also demote it. The assistant's promote tool can only ask.](diagrams/07-trust-levels.svg)

- You approve in a dialog, or run `memors-mcp trust promote`.
- Every change of trust is logged with who made it.
