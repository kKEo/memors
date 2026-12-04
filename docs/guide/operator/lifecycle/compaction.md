# Compaction and pages

**The server never writes prose.** Compaction is a queue of work items that an agent, or a
person, completes. The server checks the result before storing it.

## Work items

`compact`, through the tool or `memors-mcp compact`, scans a namespace and creates items:

| Kind | Created when |
|---|---|
| `page` | An entity has 3 or more live passages and no page |
| `stale` | A page's sources changed or were forgotten, or the entity gained 2 or more passages since the page was built |
| `conflict` | Two live facts about one subject overlap in time and disagree |
| `merge` | An open merge candidate exists |
| `duplicate` | Two passages from different documents are near duplicates (word 3-gram Jaccard of at least 0.75) |

Each item's payload carries everything needed to do it: the passages, the facts and the previous
page. No second call is needed.

The queue also holds items of kind `question`. A scan does not create them: an agent records one
with `inquire` when the knowledge base lacks something. See
[Open questions and experts](questions.md).

## Submitting

```bash
memors-mcp compact --ns default --kinds page,stale --json
memors-mcp submit 42 --content-file page.md --title "Quorum replication" --dry-run
memors-mcp submit 42 --content-file page.md --title "Quorum replication"
memors-mcp submit 43 --keep memo://fact/0199…
memors-mcp submit 44 --accept            # merge item
memors-mcp submit 45 --skip --reason "not worth a page"
```

`compact` scans first, so it writes the work items it finds. `compact --no-scan` only lists
what is already open and changes nothing. `--kinds` limits the scan and the listing. With
`--json --evidence`, the output also carries the passages that back the facts of conflict
items, under `evidence`. `submit --json` prints the report as JSON.

Every page submission reports:

- **diff**: a line diff against the previous page.
- **omission check**: recorded facts about the subject whose content words are mostly absent
  from the page. Less than 75% coverage is flagged.
- **corruption check**: page sentences that share fewer than half of their content words with
  any source.

Pages are stored as `is_inference = 1`, with the passages they cite. They are searchable with
`granularity: page`, and marked `stale` when a source changes. Raw rows are never modified.

## Lint

```bash
memors-mcp lint --json
```

Reports contradictions, orphan entities, missing pages, stale pages and expired facts, with
addresses. Lint changes nothing.

```bash
memors-mcp tidy --json
```

`tidy` counts what is left per namespace: open work items by kind (as the last scan left them),
lint findings by kind, and facts by trust. It changes nothing. MemoRS Tray shows these counts in
its Tidy window.

## The optional Ollama executor

For unattended page writing from the terminal:

```bash
MEMORS_OLLAMA_MODEL=qwen2.5:7b-instruct memors-mcp compact --kinds page --executor ollama          # dry run
MEMORS_OLLAMA_MODEL=qwen2.5:7b-instruct memors-mcp compact --kinds page --executor ollama --apply  # submit
```

- The endpoint is `MEMORS_OLLAMA_URL`, default `http://127.0.0.1:11434`. It must be loopback
  unless `--allow-remote` is passed.
- Use a non-thinking instruction model. Every page still goes through the same checks.
- No MCP code path can reach the executor.

Every executor takes its model from `--model <name>` when the flag is given, and from its
environment variable otherwise:

```bash
memors-mcp compact --kinds page --executor ollama --model qwen2.5:7b-instruct
memors-mcp compact --kinds page --executor claude --model claude-haiku-5-5
```

## The optional OpenAI-compatible executor

`--executor openai` does the same work through any server that speaks the OpenAI chat
completions API: LM Studio, llama.cpp's server, vLLM, Ollama's `/v1`, a gateway such as
LiteLLM, or a hosted service.

```bash
export MEMORS_OPENAI_URL=http://127.0.0.1:1234/v1     # the part before /chat/completions
export MEMORS_OPENAI_MODEL=qwen2.5-7b-instruct
memors-mcp compact --kinds page --executor openai          # dry run
memors-mcp compact --kinds page --executor openai --apply  # submit
```

- `MEMORS_OPENAI_URL` is required, and so is a model, from `--model` or `MEMORS_OPENAI_MODEL`;
  there is no default endpoint.
- The URL must be loopback unless `--allow-remote` is passed. With `--allow-remote` the
  passages and facts of every item leave the machine: like the Claude executors below, it sends
  knowledge-base content to another host only when you ask for it.
- `MEMORS_OPENAI_API_KEY`, when set, is sent as a bearer token. A key is sent to another
  machine over `https://` only.
- The request asks for structured output (`response_format` with a JSON schema) at
  temperature 0. A server that ignores the schema still works when the model answers with the
  JSON object the prompt asks for; a code fence or a thinking block around it is tolerated.
- Every page still goes through the same checks, and no MCP code path can reach the executor.

## The optional Claude executors

`--executor claude` writes with a Claude model through the Claude API, and
`--executor claude-foundry` through Claude on Microsoft Foundry. Both use Anthropic's Go SDK.

```bash
# Claude API
export ANTHROPIC_API_KEY=sk-ant-…
memors-mcp compact --kinds page --executor claude          # dry run
memors-mcp compact --kinds page --executor claude --apply  # submit

# Microsoft Foundry, with the resource's API key
export ANTHROPIC_FOUNDRY_API_KEY=…
export ANTHROPIC_FOUNDRY_RESOURCE=example-resource   # or ANTHROPIC_FOUNDRY_BASE_URL
export MEMORS_CLAUDE_MODEL=my-claude-deployment      # the deployment name
memors-mcp compact --kinds page --executor claude-foundry
```

- **These executors are always remote.** The passages and facts of every item they write go to
  Anthropic, or to your Foundry resource. Naming the executor is the consent; `--allow-remote`
  is not needed and changes nothing here. A dry run sends the same content and costs the same
  tokens: it only skips storing the page.
- `--model`, or `MEMORS_CLAUDE_MODEL`, picks the model, default `claude-opus-5-5`. On Foundry it is the
  deployment name, which defaults to the model id but can be anything you chose in the portal.
  A cheaper model such as `claude-haiku-5-5` is often enough for pages.
- **Claude API credential:** `ANTHROPIC_API_KEY`, else `ANTHROPIC_AUTH_TOKEN`, else a profile
  saved by `ant auth login`.
- **Foundry credential:** the API key only. Microsoft Entra ID sign-in is not supported, so
  Claude Mythos deployments, which accept nothing else, cannot be used.
- The request asks for structured output (`output_config.format`), so the model must support
  it. It sets no temperature, thinking or effort: the model's defaults apply.
- On the Claude API, requests to `claude-fable-5-2`, `claude-fable-5-1`, `claude-opus-5-5`,
  `claude-opus-5` and `claude-sonnet-5-5` carry `fallbacks: "default"` (beta
  `server-side-fallback-2026-07-01`): when the model declines an item on policy grounds, the
  API serves it with another model in the same call. Foundry has no such fallback. A request
  that is still declined, or a page cut off at 16,000 output tokens, fails with a message and
  the item stays open for you or an agent.
- Every page still goes through the same checks, and no MCP code path can reach the executors.

## Observing it

`memors_kb_work_items_open`, `memors_kb_pages`, `memors_kb_pages_stale`,
`memors_store_work_items_total{kind,event}` and `memors_store_pages_marked_stale_total`.
