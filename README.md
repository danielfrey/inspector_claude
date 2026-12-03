# Inspector Claude

<img src="assets/inspector.svg" width="110" align="left" alt="">

A terminal browser and full-text search over your local **Claude Code** session
transcripts — the JSONL files under `~/.claude/projects/<encoded-project>/<session-uuid>.jsonl`.

A static browser view is built in as well — no web server needed — and for longer
sessions it often gives a better overview. It has its own table of contents,
keyboard shortcuts to toggle the detail level, and jumps between sections.

<br clear="left">

Single static Go binary (CGO off), so it cross-compiles trivially and has no
runtime dependencies. Interactive [Bubble Tea](https://github.com/charmbracelet/bubbletea)
TUI plus a pipe-friendly plain-CLI mode.

This is a generated project at an early alpha stage, but I thought it might be
useful to others as well. Pull requests are welcome.

## Install

macOS, via Homebrew:

```sh
brew tap danielfrey/tap
brew trust danielfrey/tap          # Homebrew 7+ requires this for third-party taps
brew install inspector_claude
```

## Build from source

```sh
make build          # -> ./bin/inspector_claude
make install        # -> $GOBIN / $GOPATH/bin
make cross          # -> ./dist/inspector_claude-<os>-<arch> for darwin/linux/windows
```

Requires Go 1.24+ (the charmbracelet deps pull it in automatically via the
toolchain directive).

## Usage

```sh
inspector_claude                       # interactive TUI
inspector_claude --list                # list all sessions, newest first
inspector_claude --search "kamal 2.8"  # sessions matching a query, most hits first
inspector_claude --show <session-id>   # print one session (id, id-prefix, or path)
inspector_claude --show <id> --conversation  # conversation only (no tool calls/thinking)
inspector_claude --resume <session-id>  # continue that chat in claude, in its own cwd
inspector_claude --pdf <session-id>     # render as PDF and open it (print from there)
inspector_claude --pdf <id> --out x.pdf  # write the PDF to a file ("-" = stdout)
inspector_claude --root /path/to/dir   # use a non-default transcripts root
inspector_claude --export <project-path>               # project's Claude data -> <name>.claude_sessions
inspector_claude --import x.claude_sessions [--to <path>]  # restore it, optionally elsewhere
inspector_claude --move <old-path> --to <new-path>     # follow a moved project folder
```

### Two browse views

`tab` toggles between them; both share the search box, and `enter` opens the
chat from either:

- **List** — a flat, chronological list of every session across all projects.
- **Projects** — two panes: projects on the left (newest activity first, with
  session counts), the selected project's sessions on the right.

### TUI keys

| Context  | Keys | Action |
|----------|------|--------|
| List/Proj | type           | full-text search across **all** sessions |
| List/Proj | `tab`          | switch between list and projects view |
| List     | `↑`/`↓`, `ctrl+n` | move selection |
| List     | `pgup`/`pgdn`   | page |
| List     | `enter`         | open session |
| List/Proj | `ctrl+r`       | resume the selected session in `claude` (its own cwd) |
| List     | `esc`           | clear search / quit |
| Projects | `←`/`→`         | switch pane (projects ↔ sessions) |
| Projects | `↑`/`↓`         | move within the active pane |
| Projects | `enter`         | left: into sessions · right: open chat |
| Projects | `esc`           | clear search / quit |
| Detail  | `↑`/`↓`, `j`/`k` | scroll |
| Detail  | `space`, `pgup`/`pgdn` | page |
| Detail  | `/`             | search within this chat (own term; `enter` keep, `esc` cancel) |
| Detail  | `n` / `N`       | next / previous match |
| Detail  | `t`             | toggle technical lines (tool calls/results/thinking) |
| Detail  | `f`             | toggle live-follow (auto-reload as the file grows) |
| Detail  | `ctrl+r` / `R`  | resume this session in `claude` (its own cwd) |
| Detail  | `r`             | reload now (Cmd-R is captured by the terminal/OS) |
| List/Proj/Detail | `ctrl+o` | open this chat in the browser (standalone HTML) |
| List/Proj/Detail | `ctrl+p` | export this chat as PDF and open it (print from there) |
| Detail  | `g` / `G`       | top / bottom |
| Detail  | `esc` / `q`     | back to list |

### Browser view keys

The standalone HTML file (`ctrl+o` in the TUI, or `--open` from the CLI) carries
its own shortcuts, deliberately close to the TUI's:

| Keys | Action |
|------|--------|
| `t`             | cycle the detail level: `0` questions + answers → `1` + intermediate steps → `2` + tool calls, results and injected context (wraps) |
| `n` / `shift+n` | jump to the next / previous question or answer |
| click a Claude role line | expand/collapse every technical block of that turn at once |
| click `▸`/`▾`   | the same, via the explicit toggle at the right edge of the role line |

The toolbar at the top mirrors both: **Pos** shows which question/answer you are
on and keeps updating while you scroll, and the **0 1 2** buttons set the detail
level by mouse. The chosen level is remembered in the browser's local storage, so
the next chat you open starts where you left off. A collapsed **Table of
Contents** sits above the conversation; each entry links to its section.

Keys only fire without cmd/ctrl/alt, and are ignored while you type in a field —
so the browser's own `⌘F` search keeps working.

### Subagents and machine-written turns

Two kinds of content are easy to misread in a raw transcript, so the viewer
handles them explicitly:

- **Subagent transcripts.** Since Claude Code 2.1 an agent's work is no longer
  inlined; it lives in `<session-id>/subagents/agent-*.jsonl` next to the
  session file. Those runs are read and spliced in right after the tool call
  that spawned them, marked `╭─ agent · <type> · <description>` and indented
  (a `<details>` block in the browser and PDF views). They are also part of the
  full-text search, so a session can be found by something only its agent said.
- **Turns nobody typed.** A background task reports back as a `user` turn, and a
  compaction injects its summary the same way — both usually in English, even in
  a conversation held in another language. They are labelled `⚑ TASK
  NOTIFICATION` and `⟲ CONTEXT COMPACTED` instead of `▶ YOU`, and kept out of
  the table of contents, which stays an index of real questions and answers.
  Background tasks and agents may also report back in the middle of Claude's
  turn, as `queued_command` attachments; those are labelled the same way.
- **Injected context.** Besides the conversation, Claude Code feeds the model
  context of its own — environment, CLAUDE.md and memory, tool, agent and skill
  listings, a file that changed on disk, a new working directory — and records
  it as `attachment` lines where it happened. It appears as `⚙ context · <what>
  · <size>`: in the browser view as a collapsed block holding the full text, in
  the terminal and the PDF as that one line, since at the start of a session it
  easily runs to 50 KB. It is not searchable, so words of the system prompt do
  not make every session match. (Since 2.1.33x Claude Code also logs each raw
  API request as `api-request*` lines; those are bookkeeping and ignored.)

All three count as technical content: detail level `2` shows them, the
conversation-only view and the condensed levels leave them out.

What *you* type while Claude is still working is the opposite case: your words,
recorded as if they were not. Claude receives such a message in the middle of
its turn, and newer Claude Code versions file it as a `queued_command`
attachment rather than a user line. It is shown as yours at every level —
`▶ YOU · while Claude was working` — and is searchable; since Claude's turn
goes on after it, the narration before it stays an intermediate step.

### Two independent searches

The **global** search (the box in the list/projects views) filters which
sessions are shown. When you open a chat it **adopts** that term — the matches
are already highlighted and `n`/`N` walk them. Inside the chat, `/` starts a
**local** search that overrides the highlight for that chat only (`enter` keeps
it, `esc` restores the adopted term). Leaving the chat, the global search is
untouched, so the list filter is exactly as you left it.

`t` switches between the full transcript and a conversation-only view that hides
tool calls, tool results and thinking.

### Markdown & live view

The chat renders inline markdown — **bold**, `inline code`, *italics*,
headings, bullet/numbered lists, blockquotes, fenced code blocks and aligned
tables — while keeping search matches highlighted on top.

### Open in the browser (no server)

`ctrl+o` renders the current chat to a **standalone HTML file** (markdown as real
HTML — headings, bold, code, tables, collapsible thinking/tool blocks; light and
dark) under your temp dir and opens it in the default browser. No web server, no
port — it works offline and from a shared binary. From the CLI:

```sh
inspector_claude --open <id>          # render + open in the browser
inspector_claude --html <id> > x.html # render HTML to stdout (to save/share)
```

A `● live` indicator shows that the open session is being followed: because
transcripts only ever grow, the app polls the file once a second (read-only)
and, if you are scrolled to the bottom, tails new turns as they are written —
so you can watch a session happening in another Claude Code window in real time.
Press `f` to pause/resume following, `r` to reload immediately.

### Print as PDF

`ctrl+p` renders the current chat to a **PDF** under your temp dir and opens it in
the default viewer — ready to print or to save. By default the PDF holds the
conversation only: your questions and Claude's final answers, with no thinking,
tool calls or tool results. From the CLI:

```sh
inspector_claude --pdf <id>               # render + open in the PDF viewer
inspector_claude --pdf <id> --out x.pdf   # write to a file
inspector_claude --pdf <id> --out - > x.pdf  # write to stdout
inspector_claude --pdf <id> --detail 1    # + Claude's intermediate steps
inspector_claude --pdf <id> --detail 2    # + thinking, tool calls and results
```

`--detail` is the CLI's version of the `t` key, and `ctrl+p` from an open chat
exports at the detail level currently on screen. The PDF is typeset directly
(A4, markdown as real typography: headings, bold/italic, inline code, lists,
blockquotes, code boxes and tables), with a clickable table of contents of all
questions and answers plus their page numbers. Fonts are compiled into the
binary, so this needs no browser, no headless Chrome and no system fonts — it is
still one static executable, about 2 MB larger for it.

### Moving projects: export, import, move (CLI only)

Claude Code ties a project's sessions to its absolute path: the transcripts live
in `~/.claude/projects/<encoded path>/` (every character but letters and digits
becomes `-`), and the path is also written into the data itself. Copying a
project to another Mac or moving its folder therefore loses its history in
`claude --resume`. Three commands take care of it:

```sh
# on the old machine
inspector_claude --export ~/development/rails/min_p          # -> ./min_p.claude_sessions
inspector_claude --export . --out /Volumes/stick/min_p.claude_sessions

# on the new machine — same path, or wherever the project lives now
inspector_claude --import min_p.claude_sessions
inspector_claude --import min_p.claude_sessions --to ~/code/min_p

# same machine, project folder moved (before or after you move it yourself)
inspector_claude --move ~/development/rails/marktplatz --to ~/development/rails__new/marktplatz
```

What travels with a project (and with every path below it, such as subfolders
and worktrees that got sessions of their own):

| Data | Where |
|------|-------|
| sessions, subagent runs, saved tool output | `~/.claude/projects/<dir>/` |
| project memory | `~/.claude/projects/<dir>/memory/` |
| `/rewind` checkpoints | `~/.claude/file-history/<session>/` |
| plans the sessions wrote | `~/.claude/plans/<slug>.md` |
| prompt history (arrow-up recall) | the project's lines of `~/.claude/history.jsonl`, plus long pastes in `paste-cache/` |
| permissions, MCP servers, trust | the project's entry in `~/.claude.json` (`projects`, `githubRepoPaths`) |

(`--move` leaves checkpoints, plans and pastes where they are: they are filed by
session, not by path.)

The project path is rewritten wherever it was recorded — every entry's `cwd`,
paths in messages and tool calls, checkpoint keys, memory files, history lines,
settings keys — and so is the path of `~/.claude` itself when the new machine's
user name differs. A path is only replaced where it stands on its own:
`…/min_p` never touches `…/min_p_v3`. Two things are left as they are on
purpose: the contents of checkpoints (they are your files' old contents) and
Claude Code's `api-request*` log lines (hash-keyed copies of raw API requests,
not the conversation; editing them could break those hashes). Modification
times are kept, so session lists keep their order.

- **Nothing is lost on import.** Files already there stay unless the archive
  holds the same session grown further (then it is updated); a file that
  differs otherwise is reported and kept (`--overwrite` replaces it). History
  lines are merged by time without duplicates, existing settings for the path
  win (`--overwrite` again). Importing the same archive twice changes nothing.
- **`--dry-run`** shows what `--import` or `--move` would do.
- **Quit claude in that project first.** A running session writes its state
  back under the old path; both commands refuse while one runs there
  (`--force` overrides).
- `--move` does not move the project folder itself — use `mv` or the Finder,
  before or after. If claude was already started at the new place, the old
  sessions are merged in; a file name present on both sides stops the move
  before anything changes.
- On macOS, paths are matched without regard to case, as the file system does,
  and an existing target path takes the case it has on disk.
- The archive is a gzip'd tar (`manifest.json` first), readable with `tar tzf`.

### Source badge

Each session shows how it was launched, read from the transcript's `entrypoint`
field: **`cli`** for the Claude Code CLI, **`tw`** (orange) for the SDK/ACP
entrypoint that drives Claude from Tidewave. The badge appears in the list, the
projects pane, the chat header and `--list`.

## How it works

Each transcript line is one JSON object with a `type` and, for turns, a
`message.content` that is either a string or an array of blocks
(`text` / `thinking` / `tool_use` / `tool_result`). On start-up every file is
indexed into lightweight metadata (project from `cwd`, git branch, timestamps,
message count, a searchable lowercased text blob); full entries are re-read
lazily only when you open a session.

The on-disk format is **not** an officially documented or stable schema, so the
parser is deliberately tolerant: unknown fields are ignored, missing fields are
zero, and an unparseable line is skipped. A future format change should at worst
degrade rendering — never crash the tool.

## Layout

```
main.go                     CLI entry, flags, plain-CLI modes (--list/--search/--show)
tui.go                      Bubble Tea model: list + detail views, search, highlight
render.go                   transcript entries -> display lines
html.go                     transcript entries -> standalone HTML (--html/--open)
pdf.go                      transcript entries -> PDF (--pdf), fonts embedded
migrate_cli.go              --export / --import / --move output
internal/session/session.go tolerant JSONL reader + on-disk index (Scan/ReadEntries)
internal/migrate/           project data: export archive, import, move, path rewriting
```
