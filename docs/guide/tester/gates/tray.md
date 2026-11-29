# MemoRS Tray tests

MemoRS Tray (`tray/`) is the macOS menu-bar app. It is its own Go module and the only cgo
build in the repository, so its tests run separately:

```bash
make tray-test        # cd tray && go vet ./... && go test ./... -race -count=1
```

## What the suite covers

| Package | Tests cover |
|---|---|
| `app` | Agents appearing and leaving, unreachable servers, start/stop/restart, autostart, shutdown, a bad config shown to the user, first-run behaviour, the update check and its menu, relaunch after an update |
| `supervisor` | Starting and stopping the server, crashes, killing a stubborn process, the child's environment, log rotation, stopping a server the tray did not start |
| `setup` | The setup wizard (install, knowledge base, failure paths), settings (tabs, save, refuse bad input, conflicts), the Ask page (the model by the question box, the Summarize popup and both forms of write-up, the conversations pane and resuming), the Ask history page (totals, selection, pages, clearing, the run details of each question), access control, connect pages for each client, the updates page |
| `installer` | Install, refusing bad downloads, release lookup errors, the tray's own install and app bundle |
| `menu` | How each menu item renders |
| `discover` | Finding servers, refusing untrusted directories |
| `client` | Reading `/live.json` and the login link, errors, loopback only |
| `asklog` | The Ask history file: appending, reading past broken lines, permissions, clearing, dropping the older half at the size bound |
| small packages | `config`, `home`, `locate`, `loginitem`, `update`, `webpolicy`, `icon` |

Most supervisor tests do not start a real server. The test binary re-executes itself as a fake
`memors-mcp serve --http` (`TRAY_FAKE_MEMORS`, `TRAY_FAKE_MODE` in `supervisor_test.go`), so
crashes and slow shutdowns can be scripted.

## Tests switched on by environment variables

| Variable | Enables | Network |
|---|---|---|
| `MEMORS_TRAY_E2E_BIN=<path to memors-mcp>` | `TestE2ERealServer`: the supervisor against a real built server, with `MEMORS_MODEL=not-a-model` so nothing downloads and search runs keyword-only | No |
| `MEMORS_TRAY_LIVE_GITHUB=1` | `TestLiveGitHub` (installer) and `TestLiveWizard` (setup): download the real latest release | Yes |

```bash
make build && cd tray && MEMORS_TRAY_E2E_BIN="$PWD/../memors-mcp" go test ./internal/supervisor/ -run E2E -count=1 -v
```

CI runs the end-to-end test on every pull request. The live GitHub tests are for a person to
run before a release.

## Checks that are not Go tests

CI also checks that the tray binary does not link the server's dependencies (SQLite, the model
runtime, the MCP SDK). It builds the app bundle, verifies its code signature and that it
contains both `x86_64` and `arm64`, and runs it with `-version`.

## Manual checks: windows, tabs and closing

The Objective-C window layer (`internal/macwin`) has no tests. After a change to it, build the
app (`make tray && ./tray/memors-tray`) and check by hand:

1. **Settings…** → ⌘W with no edits: the window closes at once. The same after
   opening each tab, and after changing a field and changing it back.
2. Tick **Open MemoRS Tray when you log in** and change a server's address, then ⌘W:
   a sheet asks "Discard unsaved changes?" and lists both fields by name under "Not saved
   yet:". **Keep Editing** leaves the window and the edits in place; ⌘W again →
   **Discard** closes it.
3. Make the same edit, then use the close button on the tab (or the red close box when it is
   the only tab): the same sheet appears.
4. Tick **Advanced options**, type in **Environment for servers** on the **Servers** tab and
   **Save**: the page reloads and ⌘W now closes
   without asking (the saved values are the new defaults).
5. The setup assistant, **Updates** and **Configure Your Agent…** pages have no Dismiss button
   and close with ⌘W.
6. **Settings…** → click the **Servers** and **Ask** tabs, then ⌘W: closes without asking
   (choosing a tab is not an edit). Tick **Advanced options**, then ⌘W: the sheet asks
   and names it. Type in **API key or token** on the **Ask** tab, then ⌘W: the sheet
   names the field and does not show what was typed.
7. **Open Stats Window**, type in the search box, ⌘W: closes without asking (only POST forms count).

Window tabs, with two servers running:

1. Open **Settings…**, **Check for Updates…**, then **Ask the Knowledge Base…** and **Open
   Stats Window** for both servers: one window with six tabs.
2. Choose **Settings…** again: its tab comes forward, and no tab is added.
3. Edit a Settings field, switch to another tab, then click the red close box: the Settings
   tab comes forward with the "Discard unsaved changes?" sheet, and **Keep Editing** keeps it.
4. ⌃⇥ and ⌃⇧⇥ (and ⌘⇧], ⌘⇧[) switch tabs. ⌘↩ sends the question only on the Ask tab in front.
5. Stop a server: its Stats tab shows that the server has stopped. Start it again: the tab
   reloads.
6. Close every tab, move and resize nothing, open **Settings…**: the window is where it was
   and as large as it was.
7. Tick a checkbox in Settings: within a second the tab's label starts with an asterisk (and
   the window title, when Settings is the only tab). Untick it: the asterisk goes. Tick it
   and **Save**: the asterisk goes. Switching between General, Servers and Ask adds none.
8. In System Settings › Desktop & Dock, set **Prefer tabs** to *Never* and repeat step 1: still
   one window with tabs.

The Summarize popup, in an Ask window with Claude Code installed:

1. An empty conversation shows no **Summarize…**. Ask a question: once the answer is in,
   **Summarize…** appears under the question box.
2. Click it: a popup opens over the dimmed conversation, with **Summary** chosen, **Article**
   and an empty **Details** box. A click outside the popup, and **Cancel**, close it.
3. Choose **Article**, type a target audience in **Details** and press ⌘↩ (or **Summarize**):
   the request shows as the newest turn with the details under it, the text arrives as it is
   written, and the result has a title, the answers' **Sources**, a cost, **Copy summary**
   and **Regenerate…**.
4. **Summarize…** again with **Summary**: a second write-up with the headings of the compact
   form. **History…** lists both, each with a **Summary** line in its details.
5. **Regenerate…** on it: the popup has **Summary** chosen, **Revise this one** chosen and the
   details from step 4 in **Instructions**. Change them to *Make it shorter* and
   **Regenerate**: the turn reads *Revise the write-up, as a summary.* with the instruction,
   takes the place of the old write-up and is shorter. **History…** shows *revising the one
   before* and **Asked of it**.
6. **Regenerate…** with **Write it anew** and **Article**: a fresh article in its place.
7. **New conversation from it** under the article: a new conversation opens with the article
   alone, marked *Carried on from an article of the conversation "…"*, its sources linked,
   with **Copy summary** and no **Ask again** or **Regenerate…**. The pane lists both
   conversations. Ask a follow-up: the answer builds on the article. **History…** does not
   list the carried article as a question.
8. With a write-up taller than the window, **Copy summary**: the page comes back with the
   row of buttons under the write-up in view, showing **Copied ✓**, so **New conversation
   from it** and **Regenerate…** can be clicked without scrolling.

The conversations pane, in an Ask window with Claude Code installed:

1. With no history the pane on the left says conversations show up there. Ask two questions
   and **Summarize…**: the pane lists the conversation, highlighted, with its first question,
   *2 questions* and a **Summary** under it.
2. **New conversation** (in the pane or under the question box): the thread is empty, the
   first conversation stays in the pane, no longer highlighted. Ask a question: it is listed
   first.
3. Click the first conversation: its questions, answers, sources and summary come back, and
   **Summarize again** sits on the summary. Ask a follow-up: it knows the earlier answers, and
   the pane says *3 questions*. **Ask again** on it, then come back to it: the question is
   there once.
4. Click the **Summary** under it: the window scrolls to the summary.
5. While a question is being answered, every button in the pane is greyed out.
6. Narrow the window below 720 points: the pane goes, the conversation takes the width.
7. A conversation with another knowledge base, asked from that server's window, is not listed.
