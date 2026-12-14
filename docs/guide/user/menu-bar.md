# The menu-bar app (macOS)

If you run memors-mcp as one shared server (`memors-mcp serve --http`, see
[Looking inside](looking-inside.md)), **MemoRS Tray** puts it in your menu bar. At a glance you
see which agents are connected right now, you can open the server's live page in a window of
its own, and you can start and stop servers without a terminal.

## Installing it

1. Download `memors-tray_X.Y.Z_darwin_universal.zip` from the
   [releases page](https://github.com/kKEo/memors/releases), unzip it and move
   **MemoRS Tray.app** to Applications.
2. Open it. The first time, macOS says it cannot check the developer: the app is not
   notarized. Open **System Settings › Privacy & Security** and click **Open Anyway**. (Or, in a
   terminal: `xattr -dr com.apple.quarantine "/Applications/MemoRS Tray.app"`.)
3. If memors-mcp is not installed yet, the **setup assistant** opens by itself (below). Otherwise
   MemoRS Tray finds it in the usual places (`~/.local/bin`, `/opt/homebrew/bin`,
   `/usr/local/bin`, `~/go/bin`).

## The setup assistant

**Servers ▸ Install or Update memors-mcp…** (or **Install memors-mcp…** at the top of the
menu, when it is missing) walks you through four steps:

1. **Welcome**: whether memors-mcp is installed, and which version.
2. **Install**: MemoRS Tray looks up the newest release on GitHub and downloads the one for your
   Mac. Before installing it checks the download against the checksums published with the
   release and makes sure the program runs. The default folder is `~/.local/bin`. If anything
   goes wrong, the memors-mcp you had stays as it was. After an update, **Restart them** restarts
   the servers MemoRS Tray started, so they run the new version.
3. **Knowledge base**: a name (pick an existing one or type a new one), the embedding model,
   whether a token is required, and whether the server starts with MemoRS Tray. **Save and start**
   starts it.
4. **Connect**: the MCP address and the `claude mcp add` line for Claude Code, with a **Copy**
   button. Once the server runs, **Configure your agent** opens the step-by-step guide for other
   agents (see below).

MemoRS Tray contacts GitHub on this Install step and for the daily update check (below).

## What the menu shows

```
Servers (1 running)                      ▸
    crportal · 127.0.0.1:8765 · running      ▸
        ● claude-code 2.1.4 — search (3s)
        ○ cursor 1.2 — idle 12m
    default · stopped                        ▸
    ─────────
    Start Server                             ▸
    Install or Update memors-mcp…
─────────
Ask Me Anything…
─────────
Settings…
Check for Updates…
─────────
Quit MemoRS Tray (stops 1 server)
```

- **Servers ▸** holds everything about your servers. Its title counts the ones that are up.
- Inside it, one line per server: its memory's name, its address and its state. The server's
  submenu (▸) has everything you can do with it.
- Under each server, one line per connected agent:
  - **●** the agent is busy (the call it is running is shown) or connected and active;
  - **○** its connection is open but it has been quiet.
- The number next to the menu-bar icon counts the **●** agents.

An agent disappears from the list when it disconnects. One that stays quiet for more than 30
minutes is dropped by the server and shows up again with its next request.

## Starting and stopping servers

- **Servers ▸ Start Server ▸** lists your memories. Pick one and MemoRS Tray starts a server for it on
  `127.0.0.1:8765`, or the next free port. It remembers the address, so the URL you give your
  agents never changes. **Add Server…** at the bottom of that list opens the form that sets up
  a server for a knowledge base that does not exist yet, with its own address and access setting.
- **Ask the Knowledge Base…** in a running server's submenu opens a window where you type a
  question and get an answer from that knowledge base (see below).
- **Configure Your Agent…** in a running server's submenu opens a window that walks you
  through connecting an agent to that server (see below).
- **Stop**, **Restart** and **Show Log** are in the same submenu. Servers you started in a
  terminal appear too, and you can stop them from here.
- Quitting MemoRS Tray stops the servers it started. To keep them running, set
  `"stop_on_quit": false`.

## Ask the knowledge base

**Ask the Knowledge Base…** opens a conversation window for one running server. Type a
question and press **Ask** (or ⌘↩); on an empty conversation you can also pick one of the
suggested questions. Follow-up questions see the earlier answers.

While the answer is on its way the window shows what is happening: each search and each
memory that is read, then the text as it is written. **Stop** ends it; what there was of the
answer stays, and **Try again** asks the same question once more.

An answer is formatted text, and it cites the memories it relies on. The `memo://` addresses
in it, and the **Sources** under it, are links: a click opens that memory in the server's own
window. Under each answer, the line of lookups unfolds to show what was searched and read,
**Copy answer** puts the answer on the clipboard, and **Ask again** (on the newest answer)
replaces it with a new one. If a question fails, the reason takes the answer's place, with
**Try again**. **New conversation** starts over; the one before stays in the list on the left.

Under the hood MemoRS Tray runs Claude Code in headless mode with nothing but that server's
MCP attached: no other MCP servers, skills, plugins, hooks or built-in tools. Claude can only
search and read the knowledge base, so the answer comes from your memory, not from the web or
your files. Each question is one Claude Code run, billed to the Claude account you are logged
in to, unless you choose another sign-in (below).

It needs Claude Code installed; the window says so when it is not found. MemoRS Tray looks on
`$PATH` and in the usual install folders; **Claude Code location** in Settings points it
elsewhere. Servers that require a client certificate (mTLS) cannot be asked this way.

### Summarizing a conversation

**Summarize…** under the question box writes the conversation up, once it has at least one
answer. It opens a popup with two choices and an optional box:

- **Summary**: a compact recap you can carry on from without rereading the conversation:
  what was asked, what was found, what follows from it and what is still open.
- **Article**: a piece with a title and a thesis, and the proof for it built from the
  answers, for a reader who has not seen the conversation.
- **Details** (optional): anything the write-up should take into account, such as its
  purpose, the target audience, the length or the language.

**Summarize** starts it; **Cancel**, or a click outside the popup, closes it. The write-up
arrives in the conversation the way an answer does and can be stopped the same way. It keeps
the `memo://` addresses of the answers it draws on, so its **Sources** open the same
memories. **Copy summary** puts it on the clipboard as Markdown.

**Regenerate…** on the newest write-up writes it again in its place. Its popup comes filled
in the way the write-up was asked for: the same form (which you can switch) and the same
instructions, which you can edit or replace. Two choices say what to start from:

- **Revise this one** (the default): Claude Code gets the write-up and changes it as the
  instructions say, keeping the rest. With no instructions it makes it clearer and tighter.
- **Write it anew**: from the conversation alone, as the first time.

A revision shows in the conversation as *Revise the write-up*, with the instructions under
it, and the history marks it as revising the one before. If it fails, **Try again** still
revises the same write-up.

A write-up is made from the conversation alone: Claude Code gets no tools and no knowledge
base for it, so it adds nothing the answers did not say. It covers the answered questions of
the conversation, which keeps the last 8 exchanges; earlier write-ups are left out of a new
one, but follow-up questions see them. It is one more Claude Code run, with the model and
the limits of your Ask settings, and it is listed in the history with its cost.

**New conversation from it**, under any summary or article, begins a new conversation from
that write-up. The new conversation opens with the write-up, marked *Carried on from a summary
of the conversation "…"*, and nothing else: the earlier answers are not carried over, but
every follow-up gets the write-up as its context, and a summary of the new conversation
includes it. The write-up stays first however long the conversation gets. The conversation
it came from stays in the list on the left, and the new one is listed too as soon as it is
begun. Carrying a write-up over runs nothing and costs nothing, so the history does not list
it as a question.

### Earlier conversations

The pane on the left of the Ask window lists the conversations held with this knowledge base,
the one asked something most recently first. Each shows its first question, when it was last
asked something and how many questions it has; the window's own conversation is highlighted.
Summaries and articles written of a conversation are listed under it.

Click a conversation to carry it on: it comes back as it was, with its answers, lookups,
sources and write-ups, and a follow-up, **Ask again** or **Summarize…** works on it as if it
had never left the window. Click a summary or an article to go straight to it. The
conversation it takes the place of is not lost; it stays in the list. Up to the last 8
exchanges come back, as the window keeps no more. Nothing can be chosen while a question is
being answered, and the pane is hidden when the window is narrow.

The list is made from the history below, so **Clear history…** empties it too. Questions
asked before MemoRS Tray kept conversations are grouped by guess: a question asked without
earlier answers begins one, and its follow-ups and write-ups belong to it.

### History and cost

Every question you ask is kept, with its answer and what it cost. **History…** under the
question box (or **Ask history…** on the **Ask** tab of Settings) opens the list:

- **Cost**: the number of questions, the tokens they took and what they cost today, in the
  last 7 days, in the last 30 days and in all. The cost is what Claude Code reports for each
  question, in US dollars. With Claude Code's own sign-in (a subscription) it is what the
  question would cost at API prices, not a charge. A question that was stopped or ran out of
  time reports no cost and is counted as *unknown*.
- **Questions**, newest first, 25 to a page: when it was asked, of which knowledge base, how
  long it took and what it cost. Click one to unfold the answer, the lookups behind it and
  everything recorded about the run: the model asked for and the models that worked, effort,
  sign-in, the limits it ran under, the tokens (input, cache, output, thinking), the cost of
  each model, how long Claude waited for the model, how the run ended and its session.
  Questions that failed or were stopped are listed too.
- The boxes at the top narrow the list to one knowledge base, or to questions and answers
  that contain some words; the cost table then shows that selection.

An answer under 1 dollar is shown to a hundredth of a cent, and the same figure appears under
each answer in the conversation.

The history is a file on your Mac, `~/.memors-mcp/ask-log.jsonl`, that only you can read;
nothing is sent anywhere. **Open the history file** shows it, and **Clear history…** deletes
it after asking. Clearing a conversation does not remove its questions from the history.

## Tidy up the knowledge base

A memory that grows collects loose ends: topics with no summary, facts that contradict each
other, notes of yours that never made it in. **Tidy Up the Knowledge Base…**, in a running
server's submenu, opens a window that deals with them. When the server has work waiting, the
menu item shows how much: **Tidy Up the Knowledge Base… (7)**.

The window has five pages. Two of them run Claude Code for you, and three are yours alone:

| Page | Who does it | What it is for |
|---|---|---|
| **Overview** | — | What is left, per namespace: pages to write, decisions, facts to review, lint findings. **Look for new work** scans again. |
| **Compact** | Claude Code | Writes the summary pages that are missing or out of date, then the book's outline, chapters and overview. |
| **Decisions** | you | Facts that contradict each other, names that may be one thing, passages stored twice. |
| **Documents** | you, then Claude Code | Stores your own folders of documents and notes, then has Claude read what is new. |
| **Promote** | you | Facts an agent recorded, with the passage each cites. The ones you vouch for become yours. |

A knowledge base with several namespaces gets a chooser at the right of the page links.

### Compact

**Start** runs Claude Code on the namespace the page shows. It works in rounds: each round is
Claude started afresh on the next few items, so a long run does not get slower or dearer as it
goes. The page shows each step as it happens, and what the run cost when it ends. A run stops
when:

- nothing is left to write;
- a round changed nothing, which means what is left needs you;
- its budget is used up (5 dollars by default);
- it reached its round limit (10 by default);
- you press **Stop**.

Closing the window does not stop a run. Open the page again and it shows the run where it is.
Only one run works on a knowledge base at a time.

Claude Code signs in as it does for [Ask](#ask-the-knowledge-base). For a compaction it can
list work, search, read and hand pages back. It cannot store documents, record facts, promote
or forget. Every page it hands back is checked against its sources before it is kept, as
described in [Keeping it tidy](keeping-tidy.md).

### Decisions

Each item shows both of its sides:

- **Two facts disagree**: both statements, who recorded each and when, and the passage each
  cites. **Keep this one** keeps that fact; the other becomes history. **Both hold: leave
  them** closes the item and keeps both. The page also says which one memors-mcp would
  suggest (the more trusted, then the newer), but it never chooses for you.
- **One thing or two?**: two names that look alike. **The same thing: merge** or **Different
  things**.
- **Stored twice?**: two passages that say nearly the same. **Seen** closes the item. Nothing
  is deleted.

You can add a reason; it is kept in the audit log with your decision.

### Documents

Add your folders on the **Tidy** tab of Settings first (**Folders and settings…**). Then:

- **Store and read** stores the files that are new or changed, and has Claude Code read them
  and record facts and notes from them.
- **Store** only stores the files. No model runs and nothing is spent.

Your files are stored as they are and marked as yours. A file is known by its path, so
storing a folder again only stores what changed. Markdown and plain text files are taken
(`.md`, `.markdown`, `.txt`), up to 2 MB each; folders whose name starts with a dot are
skipped.

What Claude records from your files is marked as an agent's, not yours. It waits on the
**Promote** page. Claude cannot change your files: the server refuses it.

When a stored file is deleted, moved or renamed, the page lists it under **No longer in their
folder**. **Forget** removes its document from the knowledge base; **Keep** leaves it there
and stops listing it. Nothing is forgotten on its own.

### Promote

The page lists the facts agents recorded, newest first, 25 to a page, each with the passage it
cites (or a warning that it cites none). Tick the ones you vouch for and choose **Promote the
ticked facts**, or **Promote all on this page**. A promoted fact is yours: it ranks above what
agents say, and an agent can no longer retire it.

Decisions, storing and promoting wait while a run is working on the knowledge base.

### What tidying costs

Each round of a run is listed in the [history](#history-and-cost) with what it cost, and the
cost table shows how much of each period went to tidying. Storing files, decisions and
promotions cost nothing.

### Choosing the account and the model

The question box shows the model that answers, **Model haiku** unless you choose another;
click it to change it. The line under the box shows the sign-in and effort, for example
*Claude Code's own sign-in · low effort*. **Ask settings…** next to it opens the **Ask** tab of Settings;
**‹ Back to Ask** returns to the conversation. What you save applies to the next question.
The last three items below show once **Advanced options** is ticked (see
[Settings](#settings)).

- **Sign in with**: *Claude Code's own sign-in* (the account you logged in to with `claude`),
  an *Anthropic API key*, a *long-lived token* (the one `claude setup-token` prints), or a
  cloud provider: *Amazon Bedrock*, *Google Vertex AI*, *Microsoft Foundry*.
- **API key or token**: type it once. MemoRS Tray keeps it in a file only you can read, never
  shows it again, and deletes it when you save another sign-in. Leave the field empty to keep
  the stored one.
- **Model** and **Effort**: an alias such as `sonnet` or `opus`, or a full model name. Left
  empty, `haiku` answers: the fastest and cheapest, and enough for most lookups. A smaller
  model and a lower effort answer faster and cost less.
- **Extra instructions**: added to what MemoRS Tray tells Claude, for example the language to
  answer in.
- **Claude Code location**: the `claude` file to run, when MemoRS Tray does not find it.
- **Steps per answer**, **Time limit** and **Cost limit per question**: when a question stops.
  The defaults are 12 steps, 180 seconds and no cost limit.
- **Environment for Claude Code**: `NAME=value` lines for Claude Code only. A cloud provider
  reads its profile, region or project from here.

Your own Claude Code settings (`~/.claude/settings.json`) are not read by this window, so a
model or a provider you set there has to be set here as well.

## Configure your agent

**Configure Your Agent…** opens a window that guides you through connecting one agent, in four
steps:

1. **Agent**: the server's knowledge base, MCP address, sign-in and the name the agent will use
   (`memors` for the `default` knowledge base, `memors-<name>` for the others). Pick **Claude
   Code**, **Claude Desktop**, **Codex** or **Other MCP client**.
2. **Add the server**:
   - *Claude Code*: the `claude mcp add` command to run once in a terminal, with a **Copy**
     button. An optional second part sets up the memors-hooks plugin, which makes Claude use
     the knowledge base without being asked: the commands that install it, and the command
     that writes the project's `.memors-kb` file so the plugin reads this knowledge base
     rather than `default`. The plugin's own server refuses to start while this one runs;
     disable it in `/mcp`.
   - *Claude Desktop*: **Open file** opens `claude_desktop_config.json` (and creates it if Claude
     Desktop has none yet), and **Copy configuration** copies the entry to add. Claude Desktop
     starts its own memors-mcp on the same knowledge base (the entry sets
     `MEMORS_SERVE_SHARED=1` to allow a second engine), so this works only for knowledge
     bases on this Mac, and its activity does not show in the stats window. Restart Claude
     Desktop afterwards.
   - *Codex*: the `codex mcp add … --url …` command to run once in a terminal, with a **Copy**
     button. When the server needs a token, the command names an environment variable
     (`MEMORS_TOKEN`, or `MEMORS_<NAME>_TOKEN` for a server with a token file of its own) and
     the page gives the `export` line to add to your shell profile: Codex does not store the
     token, it reads the variable each time it starts.
   - *Other*: the MCP address (Streamable HTTP) and, when the server needs a token, the
     `Authorization` header and the command that prints the token.
3. **Check**: where the agent lists its connected servers, and what to look at when it does not
   connect.
4. **Start using it**: the `ask` prompt (in Claude Code, `/mcp__<name>__ask`; Codex is asked in
   plain words), and how to teach the agent to search on its own.

The token itself is never shown or copied, only the `memors-mcp http-token` command that prints
it. Choosing the item for another server switches the same window to that server.

## The stats window

**Open Stats Window** shows the server's **Live** page in a window of its own. It reads top to
bottom:

- one sentence that says how long the server has been running, how many agents are connected
  and whether anything is in progress, with a line under it for anything that needs your
  attention (a document that could not be added, failed requests, no embedding model);
- **Agents**: each agent by name (Claude Code, Codex, …), whether it is connected or has left,
  how many calls it made and when it was last active;
- **Happening now**: what is running at this moment, such as an agent adding documents;
- **Knowledge base**: how many documents, passages, facts and pages it holds, its size and when
  it last changed;
- **What agents did since the server started**: each action in plain words, how often it was
  used and how long it usually takes.

The page updates every 5 seconds; **Pause updates** stops that. **Show technical details** adds
the tables for troubleshooting (session handles, the server's version and file, response-time
percentiles, ingest throughput). The window follows the light or dark appearance of your Mac.
The other pages (search, documents, facts) work in the window too. Links that leave the server
open in your normal browser.

If the server asks for a token, the window logs in by itself. There is nothing to paste.

## Settings

**Settings…** in the menu opens the settings window. It has four tabs, and one **Save**
button for all of them:

- **General**: open MemoRS Tray when you log in; stop the servers it started when it quits;
  check for updates once a day, with **Updates…** (below); which memors-mcp runs and its
  version, with **Check for updates…**; the embedding model for every server MemoRS Tray
  starts.
- **Servers**: each knowledge base MemoRS Tray can start, with its address, whether it needs a
  token, and whether it starts with MemoRS Tray. **Add server…** opens a form; **Save & Run**
  saves the server, starts it and shows the `claude mcp add` command to connect Claude Code
  (plus a link to the guide for other agents). Removing a server never deletes the knowledge base
  itself.
- **Ask**: how Claude Code signs in, the model and extra instructions (see
  [Ask the knowledge base](#ask-the-knowledge-base)).
- **Tidy**: your folders of documents and notes, each with the knowledge base and namespace
  it belongs in; the model that tidies, the cost limit of one run and extra instructions (see
  [Tidy up the knowledge base](#tidy-up-the-knowledge-base)). Choose a folder with
  **Choose…**, or type its path in the last row, and save.

**Advanced options**, at the right of the tabs, shows the options most people never change;
the choice is remembered when you save:

- *General*: the Web Inspector for MemoRS Tray's windows; finding memors-mcp automatically or
  using a specific file.
- *Servers*: extra environment for the servers.
- *Ask*: where Claude Code is, the limits on one question, and extra environment for Claude
  Code.
- *Tidy*: the rounds of one run, and the steps and time limit of one round.

An option that is hidden keeps its value and still applies. Under the tabs, links open
`tray.json` and the logs folder.

## One window, one tab per page

Everything MemoRS Tray opens (Settings, the setup assistant, Updates, Configure Your Agent,
and each server's Ask and Stats pages) shows in one window, each page as a tab in the tab bar
under the title. The tab bar appears once two pages are open.

- Choosing a page in the menu that is already open brings its tab forward; nothing is opened
  twice, and the other tabs keep what they showed.
- Click a tab to switch, or press ⌃⇥ and ⌃⇧⇥ (also ⌘⇧] and ⌘⇧[).
- To see two pages side by side, drag a tab out of the tab bar: it becomes a window of its own.
- A tab whose form has changes you have not saved shows an asterisk before its name, for
  example **\* MemoRS Tray Settings**. The asterisk goes away when you save, or when you
  put the fields back as they were.

⌘W closes the tab in front, as does the close button that appears on a tab under the
pointer; the window's close box closes the whole window. If a form has changes you have not saved, the window asks first and lists the fields
you changed (their names, never what you typed): **Keep Editing** returns to the form,
**Discard** closes it and drops the changes. A window with nothing changed closes at once.

While a window is open, MemoRS Tray also has an icon in the Dock and a place in the ⌘⇥
switcher, so you can get back to a window that is behind others or minimized. When the last
window closes, the icon leaves the Dock and MemoRS Tray is in the menu bar only, as before.
**Quit** in the Dock icon's menu is the same as **Quit MemoRS Tray** in the menu-bar menu: it
stops the servers MemoRS Tray started (unless *stop on quit* is off). ⌘Q does nothing in a
window, so a slip of the hand does not stop your servers.

The window shows what is saved in `~/.memors-mcp/tray.json`. You can also edit the file by hand:

```json
{
  "servers": [
    { "kb": "crportal", "addr": "127.0.0.1:8765", "autostart": true },
    { "kb": "work", "addr": "127.0.0.1:8766", "auth": "token" }
  ],
  "env": { "MEMORS_MODEL": "potion" },
  "stop_on_quit": true
}
```

- `autostart` starts that server whenever MemoRS Tray starts.
- `auth: "token"` keeps other people on a shared Mac out (see the operator guide).
- `env` passes settings to every server MemoRS Tray starts. Apps opened from the Dock do not see
  your terminal's variables, so put settings such as `MEMORS_MODEL` here.
- `memors_binary` is the memors-mcp to run; the setup assistant sets it to what it installed.
- `claude_binary` is the Claude Code executable **Ask the Knowledge Base…** runs, when it is
  not on `$PATH` or in a usual install folder.
- `ask` holds the Ask settings, for example
  `"ask": { "model": "haiku", "effort": "low", "max_turns": 8 }`. The operator guide lists
  every key.

Logs live in `~/.memors-mcp/logs/`: one file per server (`serve-<name>.log`) and `tray.log`.

## Updates

MemoRS Tray asks GitHub for the newest release a minute after it starts and then once a day.
When a newer MemoRS Tray or memors-mcp exists, the top of the menu says so: **Update MemoRS
Tray to vX.Y.Z…** or **Update memors-mcp to X.Y.Z…**. Either opens the **Updates** window, as
does **Check for Updates…** at the bottom of the menu, which asks GitHub again first. The window
shows both installed versions next to the newest release, with:

- **Update MemoRS Tray**: downloads the new app, checks it against the `.sha256` published with
  the release, makes sure it starts, swaps it in where MemoRS Tray is installed, and relaunches
  it. Servers MemoRS Tray started stop with it (unless *stop on quit* is off) and the ones set
  to start with it start again. If MemoRS Tray cannot replace itself, for example because macOS
  runs it from a temporary copy (open it from Applications, not from the Downloads folder), the
  window offers the release page instead.
- **Update memors-mcp…**: the setup assistant's Install step, as before.

A build without a release version (a development build) is never offered an update. To stop
the daily check, turn off **Check for updates once a day** in Settings; **Check for Updates…**
still works then.
