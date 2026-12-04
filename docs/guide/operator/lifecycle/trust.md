# Trust administration

| From → To | MCP tool call | CLI (human) | Elicitation dialog (human) |
|---|---|---|---|
| create `agent` | yes | — | — |
| create `user` / `curated` | no | yes (`--trust`) | — |
| `agent` → `user` / `curated` | no; `promote` asks | `trust promote` | yes, when accepted |
| lower trust | no | `trust demote` | — |
| forget or supersede `agent` records | yes | yes | — |
| forget or supersede `user` / `curated` records | no | yes | — |
| revise an `agent` document | yes | yes | — |
| revise a `user` / `curated` document | no | yes (`ingest`) | — |

## Commands

```bash
memors-mcp trust ls                                      # everything above agent trust
memors-mcp trust promote memo://doc/0199… --to curated
memors-mcp trust demote  memo://fact/0199… --to agent
memors-mcp facts ls --trust agent --evidence --json      # what an agent recorded, with its evidence
memors-mcp trust promote memo://fact/01a1… memo://fact/01a2… --to user --if-trust agent --json
```

`promote` and `demote` take several addresses. Each is its own audited change: one that fails
does not stop the others, and the command exits 1 at the end if any failed. `--if-trust agent`
leaves alone every record that is not at `agent` trust now, so a list made earlier cannot lower
a record someone promoted further in the meantime. `--json` prints one result per address
(`uri`, `from`, `to`, `applied`, `skipped`, `error`).

`facts ls --trust agent` lists the facts waiting for a person. `--limit` and `--offset` page
through them, and `--evidence` adds the passage each fact cites.

## The `promote` tool

When an agent calls `promote`:

1. If the client supports elicitation, it shows the human a dialog with the excerpt, the source
   and the target level. Accepting it applies the change through the `elicitation` channel.
   Declining or cancelling changes nothing.
2. If the client does not support elicitation, the tool returns the exact `memors-mcp trust
   promote …` command for a human to run.

Outcomes are counted in
`memors_mcp_elicitations_total{tool="promote",outcome=asked|accept|decline|cancel|unsupported}`.

> **Warning.** Hooks or settings that auto-accept elicitation dialogs defeat this gate. If you
> run such a client, do not rely on trust levels.

## Auditing trust

Every change is an `audit` row, with `op` `promote` or `demote` and the channel it came
through. Inspect it with `sqlite3`:

```bash
sqlite3 ~/.memors-mcp/kb/default.db \
  "SELECT datetime(ts/1000,'unixepoch'), actor, channel, op, target_uri FROM audit WHERE op IN ('promote','demote') ORDER BY ts DESC LIMIT 20"
```
