# Open questions and experts

**A search that finds nothing leaves a trace only if somebody records it.** A question is that
record: an agent says what it looked for and did not find, and the question waits until a client
that can reach the sources adds the answer. An expert is a client you registered for a
namespace; it is told about the namespace's questions first.

## How a question travels

| Step | Who | Call |
|---|---|---|
| Record | Any agent, after a search that found nothing | `inquire(question, context, namespace, scope, about, tried)` |
| Route | You, once per client and namespace | `memors-mcp expert add` |
| See | The expert, at the start of a session | `status` reports `questions_for_you`; `compact` lists those questions first |
| Answer | The expert | `ingest` or `remember` the knowledge, then `submit(item_id, answer: [addresses])` |
| Find | The agent that asked | `search` now returns the new records; `inquire` again returns the answer |

The server never pushes anything to a client. An expert learns of a question when it next calls
`status` or `compact`, which the memors-hooks plugin does at the start of every session.

A question is a work item of kind `question` in the same queue as compaction work. Two things
set it apart from the other kinds:

- A caller writes it. No scan creates one, so a skipped question does not come back.
- `compact` without `kinds` lists a question only to a client registered for it. A client that
  cannot answer is not handed the question as tidying work. `compact(kinds: ["question"])`
  lists every open question to anyone.

## Asking

A question is at most 500 characters; background goes into `context`. Asking a question that is
already open adds the asker to it and raises its `asks` count: two questions are the same when
they are in the same namespace and differ only in case, spacing or punctuation. Asking a question
that was answered before returns the addresses of that answer and opens nothing, unless the
call sets `reopen` or the answer has since been forgotten.

A search that finds nothing ends with a hint that names `inquire`. Nothing is recorded
automatically: typos and off-topic searches would fill the queue.

From the command line:

```bash
memors-mcp inquire "How are invoice numbers assigned?" --ns billing --context "writing the export job"
memors-mcp questions                       # open questions, all namespaces
memors-mcp questions --for claude-code     # only those claude-code is registered for
memors-mcp questions --state all --json
```

## Registering an expert

```bash
memors-mcp expert add --ns billing --actor claude-code --sources "the billing repository"
memors-mcp expert add --ns platform --library grpc/grpc-go --actor codex --sources "the grpc-go checkout"
memors-mcp expert ls
memors-mcp expert remove --ns billing --actor claude-code
```

`--actor` is the client's name as the Live page and the call log show it. Without `--library`
the client is told about every question in the namespace; with it, only about questions whose
scope names that library. `--sources` is free text shown with each question, so that the
answering agent knows where it is expected to look.

**Registration routes questions. It is not a permission.** A client's name is whatever the
client says it is, so the server cannot hold anyone to it:

- Any client may answer any question. When experts are registered and the answer comes from
  another client, `submit` reports a warning and still closes the question.
- An answer written through the tools has trust `agent`, like every other tool write. Raise it
  with `memors-mcp trust promote` once you have checked it.
- Only the command line can add or remove an expert. No tool does.

## Answering

The knowledge is added first, in the usual way; `submit` only links the question to it.

```bash
memors-mcp questions
memors-mcp submit 0199… --answer memo://doc/0199…,memo://fact/0199… --dry-run
memors-mcp submit 0199… --answer memo://doc/0199…,memo://fact/0199… --reason "from the billing repository"
memors-mcp submit 0199… --skip --reason "out of scope for this knowledge base"
```

An answer is one or more `memo://doc`, `chunk`, `source`, `page` or `fact` addresses. `submit`
refuses an address that does not exist, was forgotten, or names a fact that is no longer
current. It warns, and still closes the question, when:

| Warning | Meaning |
|---|---|
| Every answer was already in the knowledge base when the question was asked | The knowledge was there and search missed it. Look at the `tried` queries: the wording of the document and of the question differ |
| A fact in the answer cites no evidence passage | The fact rests on the answering agent's word alone |
| The submitter is not a registered expert for this question | Somebody else answered; check the answer |

`--skip` dismisses a question for good. An agent that only lacks the sources should leave the
question open instead.

## What is recorded

| Event | Audit `op` | Target |
|---|---|---|
| A question is asked, or asked again | `inquire` | `question/<item id>` |
| A question is answered | `answer` | `question/<item id>` |
| An expert is added or removed | `expert_add`, `expert_remove` | `memo://ns/<namespace>` |

`memors_kb_questions_open` counts the open questions, and `memors_kb_work_items_open` no longer
includes them. `memors_store_work_items_total{kind="question",event}` counts questions created,
answered (`done`) and dismissed (`skipped`). A question count that only grows means nobody with
the sources is connected: register an expert, or answer from the command line.
