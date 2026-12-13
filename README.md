# claude-delegate

**English** · [Русский](README.ru.md)

`delegate` is an MCP server that lets Claude Desktop hand heavy work on local files and code to interactive Claude Code sessions with **Code Mode** turned on. The sessions live in persistent [Herdr Core](https://herdr.dev/core/) terminals.

Claude Desktop stays the orchestrator: it sets the task, waits, and gets back only the result. The work itself, with every file read, command and Code Mode script, stays in the worker's context, so Desktop's context stays clean. Inside the worker, Code Mode folds many tool calls into one JavaScript script, so the worker is faster and spends less of its own context.

## Install with one prompt

Open the **Code** tab in Claude Desktop (or Claude Code in a terminal) and paste:

```text
Install the delegate MCP server for Claude Desktop from https://github.com/Da1mon/claude-delegate.
1. Do a dry run first. On macOS or Linux run:
   curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh -s -- --dry-run
   On Windows run in PowerShell:
   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.ps1))) -DryRun
2. Show me the prerequisite checks and the config diff. For each warn or FAIL line, explain it and propose the fix. If Herdr Core (hc) is missing, show me the install command from https://herdr.dev/core/ and run it only after I agree.
3. After I confirm the diff, run the same command with --yes (-Yes on Windows) instead of the dry-run flag, then run `delegate doctor` (~/.local/bin/delegate on macOS/Linux) and show me the result.
4. Tell me to quit Claude Desktop completely (Cmd+Q on macOS) and open it again.
```

The chat tab of Claude Desktop cannot run commands on your computer, so use the Code tab or a terminal.

What the installer does:

1. Detects your OS and CPU and downloads the matching archive from the [latest release](https://github.com/Da1mon/claude-delegate/releases/latest) over plain HTTPS and checks it against `checksums.txt` (that catches a broken download; each release also has a build provenance attestation: `gh attestation verify <archive> -R Da1mon/claude-delegate`). It needs only what the OS already has (`curl` or `wget`, `tar`, `shasum`; PowerShell on Windows), no GitHub CLI or Go.
2. Installs the binary to `~/.local/bin/delegate` (`%LOCALAPPDATA%\Programs\claude-delegate\delegate.exe` on Windows).
3. Runs `delegate setup`. Setup checks the prerequisites, shows a diff of every config file it will change, asks for confirmation (or takes `--yes`), and copies each file to `~/.claude/backups/<file>.<time>.bak` before writing it. It changes two things:
   - adds `"env": {"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE": "1"}` to `~/.claude/settings.json` (skip with `--no-code-mode`);
   - adds `mcpServers.delegate` to Claude Desktop's `claude_desktop_config.json`, keeping every other key and any `env` you already set for delegate.
4. Runs `delegate doctor`.

Without a prompt, run the same command yourself in a terminal: it asks before it changes anything.

```bash
curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh
```

On first use, the worker answers two Claude Code questions by itself: whether to trust the project folder (you named it) and whether to turn on Code Mode.

### Requirements

| | |
|---|---|
| OS | macOS on Apple Silicon is tested (macOS 27.2). macOS Intel and Linux builds are provided. Windows builds are experimental and untested. |
| Claude Code | **2.1.323 or newer** (tested on 2.1.346), native build, Claude subscription or Console account. |
| Herdr Core | `hc`, tested on 0.1.23: the Herdr app or a standalone install from [herdr.dev/core](https://herdr.dev/core/). Its server must be running (`hc server start`). |
| Claude Desktop | macOS or Windows. Linux has no official Desktop; the server still works with other MCP clients. |

`delegate doctor` checks all of this.

### Build from source

Needs Go 1.27+ (and golangci-lint 2.x for `make lint`).

```bash
git clone https://github.com/Da1mon/claude-delegate.git
cd claude-delegate
./scripts/install.sh            # build, install to ~/.local/bin, run delegate setup
```

## How Claude knows when to use it

The server sends Claude a short guide in the MCP `instructions` field when it connects: when to delegate, the call order, and that a `blocked` worker needs your decision. Every tool description and every `wait` answer repeats the rules that matter, because MCP clients are not required to show `instructions` to the model. You don't need to add anything to CLAUDE.md, which Claude Desktop chats don't read anyway.

To use it, ask in plain words, for example: "Start a worker in ~/repos/app and find all broken links in the docs."

## Architecture

```
Claude Desktop (orchestrator)
   │  stdio, MCP (2026-07-28 or 2025-11-25, negotiated by go-sdk)
   ▼
delegate  (~/.local/bin/delegate, one Go binary)
   ├─ registry  ~/.local/state/claude-delegate/workers.json   handle → terminal, folder, session id
   ├─ Herdr Core JSON-RPC via `hc connect`
   │     terminal.run → terminal.send → terminal.wait (event-driven, no polling) → terminal.keys/read
   └─ transcript reader ~/.claude/projects/<slug(folder)>/<session-id>.jsonl
   ▼
Herdr Core: persistent terminals, one per project
   └─ claude --model claude-opus-5-5 --permission-mode auto --session-id <uuid> --settings <rules>
             [--effort <level>] --append-system-prompt <worker guidance>
         with Code Mode (the REPL tool)
```

One task goes like this. `send_task` pastes the prompt into the worker's terminal. `wait` calls the server-side `terminal.wait`: Herdr Core holds it until the agent's turn ends, the session asks for confirmation, or the timeout passes. When the turn is over, `wait` reads the answer from the `.jsonl` transcript rather than from the screen, and returns it together with the number of Code Mode scripts, tool calls, tokens and the worker's context size.

Every worker gets a short guidance appended to its system prompt: work in Code Mode scripts and print only what the next step needs ("read wide, print narrow"), do not end a turn with work still running in the background, and end each task with a short report. `DELEGATE_WORKER_GUIDANCE=0` turns it off.

## Tools

| Tool | Arguments | Answer |
|---|---|---|
| `list_workers` | — | `workers[]`: `worker`, `project_dir`, `status`, `code_mode`, `model`, `effort`, `profile`, `session_id`, `last_task_id`, `context_tokens` |
| `start_worker` | `project_dir` (absolute), `name?`, `model?` (default `claude-opus-5-5`), `permission_mode?` (`auto` by default, or `acceptEdits`, `default`, `plan`; `bypassPermissions` and `dontAsk` are refused), `effort?` (`low`, `medium`, `high`, `xhigh`, `max`; default Claude Code's own), `profile?` (`default` or `read_only`, see below) | handle `worker`, `status: idle`, `code_mode: on`; after 40 s `status: starting`, and `wait` finishes the startup |
| `send_task` | `worker`, `prompt` (one starting with `/`, `!` or `#` gets a `Task: ` prefix, so Claude Code doesn't read it as a command), `force?` (send past the context limit) | `task_id`, `status: working`, `context_tokens`, and a `note` once the context is past the warning size |
| `wait` | `worker`, `timeout_s?` (1–50, default 45), `max_chars?` | `status`: `done` (with `result`), `blocked` (with `question` and `screen`), `timeout`, `stalled` (with `screen`), `error`, `dead`, `idle` (ready, no task, or the task did not start) |
| `get_result` | `worker`, `task_id?`, `max_chars?` (8000) | `answer`, `truncated`, `finished`, `interim`, `background_pending`, `code_mode_used`, `repl_calls`, `tool_calls`, `tools`, `output_tokens`, `input_tokens`, `cache_creation_input_tokens`, `cache_read_input_tokens` (each response counted once), `context_tokens`, `duration_ms`, `transcript_path` |
| `respond` | `worker`, `answer` (`yes`, `no`, option number, or text for a question) or `keys` (`enter`, `esc`, arrows, `tab`, `space`, `1`–`9`, `y`, `n`) | what was sent, the `option` picked as the screen showed it, and the new `status`; works only while the worker is `blocked`, and a permission prompt takes no free text; `yes` presses option 1 only when it reads "Yes", and a number must be an option on the screen; during startup `keys` also work, e.g. for the trust dialog with `DELEGATE_TRUST_FOLDER=0` |
| `stop_worker` | `worker` | `stopped`, `session_id`, a `resume` command to continue by hand |

Errors come back as a result with `isError` and JSON `{code, message, hint, screen?}`:

| Code | When |
|---|---|
| `mux_unavailable` | Herdr Core is not running or `hc` was not found; the hint says how to start it |
| `worker_not_found` | no worker with that handle |
| `worker_exists` | a worker with that name is already running |
| `worker_dead` | the terminal or claude has exited |
| `worker_busy` | the worker is still on a task |
| `worker_blocked` / `worker_not_blocked` | the session is waiting for an answer, or is not |
| `code_mode_unavailable` | Code Mode did not turn on; the reason is taken from the "isn't available" line |
| `startup_stuck` | the session was not ready within 90 s; the screen is included |
| `context_full` | `send_task`: the worker's context is past `DELEGATE_CONTEXT_LIMIT`; start a fresh worker, or set `force` for a small follow-up |
| `invalid_args`, `task_not_found`, `transcript_not_found`, `internal` | everything else |

`wait` never takes longer than 50 s, because MCP clients cut off long calls. The orchestrator just calls `wait` again while the status is `timeout`. Within one call delegate holds a single event-driven `terminal.wait`; only the two rare cases below look again once a second.

### Context size, interim and stalled answers

- **Context size.** `context_tokens` is what the worker's context held after its latest response (input plus cache read plus cache creation of that response). A worker keeps its session between tasks, so its context grows. Past `DELEGATE_CONTEXT_WARN` (200k) `send_task` adds a note; past `DELEGATE_CONTEXT_LIMIT` (300k) it refuses with `context_full`, so that a long-lived worker does not run into compaction in the middle of a task. The defaults suit a model with a large context window; set both lower for a smaller one. While the previous task's background work still runs, `send_task` refuses too, unless `force` is set. Start a fresh worker then, with a prompt that carries what it needs; `force: true` sends a small follow-up anyway.
- **Interim answers.** A worker may end its turn while a command or agent it started in the background still runs; its last message is then not the report. delegate sees this in the transcript (a background start with no task-notification or kill after it), returns the answer with `interim: true` and `background_pending`, and the next `wait` holds until the worker goes on by itself and returns the final report. Claude Code usually keeps reporting work while a background task of its own runs, and then `wait` simply returns the final report; the flag covers the cases where it reports idle. In Code Mode a script cannot use `run_in_background`: a command goes to the background when it outlives the timeout it was awaited with.
- **Stalled.** If Herdr Core reports the worker settled but the transcript has no answer for the task for `DELEGATE_STALL_GRACE` (15 s), `wait` returns `stalled` with the screen, instead of `done` with nothing.

### Waiting from Claude Code: `delegate wait`

An orchestrator that can run shell commands in the background (a Claude Code session: the Code tab of Claude Desktop, a project thread, a terminal) does not need to call `wait` every 50 s. It sends the task with `send_task` and runs

```bash
~/.local/bin/delegate wait --worker app            # --timeout 2h by default
```

with `run_in_background`. The command holds the same event-driven wait in a loop, costs no tokens while it waits, and prints the same JSON as the `wait` tool once the task is done or the worker needs an answer. Exit codes: 0 done, 3 blocked, 4 timeout, 5 interim (run it again for the final report), 6 stalled, 1 error, 2 wrong arguments. It reads the same worker registry as the MCP server, so set the same `DELEGATE_STATE_DIR` if you changed it. The chat tab of Claude Desktop cannot run commands, so there the `wait` tool stays.

### Permission rules for workers

Workers run in auto mode. They get the rules in [`internal/delegate/worker-settings.json`](internal/delegate/worker-settings.json) via `--settings`, and these rules apply only to workers, not to your own sessions:

- **ask**: `git push` (also `git -C <dir> push`), `git reset --hard`, `git clean`, `git branch -D`, recursive `rm` (`rm -r`, `rm -R`, `rm -rf`, `rm -fr`, also with the flags after the path or as `/bin/rm`), `find … -delete`, `sudo`. A plain `rm -f file` is left to the worker's auto mode, so workers don't stop on every temp file.
- **deny**: a bare shell reading its input (`sh`, `bash`, `zsh`, also with `-` or `-s`). Claude Code checks each part of a pipeline separately, so this is what stops `curl … | sh`.

The e2e test runs a real Code Mode worker and checks that `git push` and `git -C . push` stop for approval and that `echo 'touch x' | sh` is denied and creates nothing.

**Who answers a `blocked` worker.** The orchestrating chat in Claude Desktop sees `blocked` and decides. Its instructions let it approve by itself an action that stays inside the worker's project folder and can be undone there (deleting build output or temp folders in it). Anything irreversible or outside the folder (`git push`, `git reset --hard`, `git clean`, deleting outside the folder, `sudo`) it must bring to you. Keep in mind:

- The orchestrator is a model too. Text planted in a file, web page or tool output could talk it into approving more than you would. Its instructions tell it to ignore such text, but that is not a guarantee.
- Claude Desktop has no auto mode: no separate classifier checks the chat's decisions, the chat itself decides. The auto-mode classifier runs only inside the worker (Claude Code).
- With nobody at the computer (overnight runs), a worker that needs your decision stays `blocked` until you answer.

**Read-only workers.** `start_worker` with `profile: "read_only"` is for reviews, audits and research. Such a worker also gets deny rules for the edit tools (`Edit`, `Write`, `MultiEdit`, `NotebookEdit`; Code Mode scripts edit through the same tools) and a `PreToolUse` hook, `delegate hook read-only`, which refuses a shell command that writes inside the project: output redirections, `rm`, `mv`, `cp`, `touch`, `tee`, `sed -i`, git commands that change the repository, package installs, `find -delete`. Writing outside the project (its scratchpad, `/tmp`) is allowed, here-documents included. The hook fails closed: a call it cannot read, or a hook that cannot run, is refused. It reads the command the way a reviewer would, not the way a shell does: what a script or interpreter writes is not judged.

These rules are a safety net against accidents, not a security boundary. Claude Code's docs say a Bash rule covers the usual way to write a command and can be bypassed by another spelling, and in auto mode the classifier judges a Code Mode script as a whole. Start workers only in folders you trust; `DELEGATE_ALLOWED_ROOTS` limits which ones.

### Environment variables

Set them in the `env` block of the `delegate` entry in Desktop's config; `delegate setup` keeps them.

| Variable | Meaning |
|---|---|
| `DELEGATE_MODEL` | default model (`claude-opus-5-5`) |
| `DELEGATE_PERMISSION_MODE` | default mode (`auto`) |
| `DELEGATE_EFFORT` | default effort level for workers (`low`, `medium`, `high`, `xhigh`, `max`); empty leaves Claude Code's own |
| `DELEGATE_CONTEXT_WARN` | `send_task` adds a note past this context size, in tokens (`200k`); `0` turns it off |
| `DELEGATE_CONTEXT_LIMIT` | `send_task` refuses past this context size unless `force` is set (`300k`); `0` turns it off |
| `DELEGATE_STALL_GRACE` | how long a settled worker without an answer is looked at before `stalled` (`15s`) |
| `DELEGATE_WORKER_GUIDANCE` | `0` to stop appending the worker guidance to workers' system prompts |
| `DELEGATE_HC_BIN` | path to `hc` if it is not in `~/.local/bin` or PATH |
| `DELEGATE_CLAUDE_BIN` | the claude command. By default delegate finds it: its own PATH, then `~/.local/bin`, `~/.claude/local`, `~/.npm-global/bin`, `~/.bun/bin`, `/opt/homebrew/bin`, `/usr/local/bin`, then your login shell |
| `DELEGATE_TRUST_FOLDER` | `0` to stop workers from answering Claude Code's "trust this folder?" dialog themselves; then `start_worker` stops there and you decide |
| `DELEGATE_ALLOWED_ROOTS` | folders (separated by `:`, `;` on Windows) that `project_dir` must be inside; empty means any folder |
| `DELEGATE_STATE_DIR` | folder of the worker registry (it keeps the last 50 prompts of each worker in plain text) and the install record |
| `CLAUDE_CONFIG_DIR` | Claude Code's folder if it is not `~/.claude` |

## Why this design

Chosen after research and experiments on 2026-12-13.

| Option | Result |
|---|---|
| **Herdr Core + interactive claude** | **Chosen.** Code Mode officially works only in an interactive terminal session. Herdr Core has a JSON-RPC API, agent turn states, a server-side `wait` with a timeout, and terminal recovery. |
| `claude -p` per task | Dropped. Tested: in `-p` Code Mode silently stays off and the task runs on ordinary tools. |
| Background sessions `claude --bg` | Dropped. Tested: Claude Code says "Code Mode … isn't available: for now it doesn't work in new background jobs". |
| Claude Agent SDK as the executor | Dropped: the SDK had no Code Mode. |
| ACP/A2A bridges (claude-agent-acp, a2acode) | Dropped: built on the Agent SDK without Code Mode, and Desktop is neither an ACP nor an A2A client. |
| `@cloudflare/codemode` right in Desktop | Dropped: code mode without Claude Code. Its executor targets Cloudflare Workers, so a local sandbox would have to be written. |
| The old herdr 0.9.5 TUI, Rex, tmux | Not needed: Herdr Core already has an API with agent states. With tmux, states would have to be guessed from the screen; Rex has no public API. |

Go was chosen because the official [go-sdk](https://github.com/modelcontextprotocol/go-sdk) is Tier 1, fully supports the 2026-07-28 spec and falls back to the older handshake, and the result is a single binary with no runtime. The Rust SDK supports the new spec only in beta, and TypeScript would need a runtime.

## Limitations

- Code Mode is experimental: Anthropic may change or remove it in any release. If it disappears, `start_worker` returns `code_mode_unavailable` rather than silently running without it.
- Code Mode needs a full model id (`claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5`, `claude-fable-5-2`). It does not turn on with aliases like `sonnet`.
- Session readiness and the "Code Mode … is on" line are detected on screen at startup. If Claude Code changes these texts, `service.go` needs an update.
- Answers to confirmations target the current Claude Code dialogs: numbered options, the highlighted one marked with `❯`. `respond` moves the highlight with the arrows and presses Enter (`yes` only after checking that option 1 reads "Yes"), and `no` presses Esc. Claude Code ignores keys that arrive right after a permission dialog appears, so a press that leaves the dialog as it was is repeated, up to 4 times over about 6 s.
- Interim answers are recognized from the transcript records Claude Code writes today (`run_in_background` tool calls, `<task-notification>` records, kill tools). If that format changes, an interim answer is reported as final.
- Code Mode sessions resume only with Code Mode on. If the variable is removed, Claude Code moves such a session to ordinary tools.
- Only the local machine is supported: remote Herdr machines (`--on`) are not.
- If Herdr Core restarts, workers are not brought back (that would lose their permission rules): they report `dead`, and you start them again.
- Code Mode stays off with some settings: an `apiKeyHelper`, a gateway or proxy, changed telemetry, Bedrock or Vertex, and a few more listed in the [Code Mode docs](https://code.claude.com/docs/en/code-mode). `delegate doctor` warns about the ones in `settings.json`; `start_worker` then fails with `code_mode_unavailable`.
- If your account has no auto mode, Claude Code starts in the default mode, and the worker asks before most actions.
- MCP clients may not pass the `instructions` field to the model. Tool descriptions carry the key rules for that case.
- The binaries are not notarized. `curl` does not set the macOS quarantine flag, so the installer works; an archive downloaded in a browser may need `xattr -d com.apple.quarantine delegate`.

## Development

```bash
make test    # unit tests with -race (fake Herdr Core, transcript fixtures)
make lint    # gofmt, go vet, golangci-lint
make e2e     # real workers in Herdr Core; uses your subscription quota (a few minutes)
make sandbox # install.sh into a temp HOME + the MCP flow with a fake claude; no model, no API key
./scripts/build-release.sh v0.0.0-dev   # all release archives into dist/
```

The e2e test creates a temp folder with markdown files and starts a worker through `bin/delegate` over MCP. It checks that every broken link is found and nothing extra, that the transcript has `REPL` calls, that `context_tokens` is reported, that `git push` stops for confirmation, that strict `respond` refuses an option the real dialog does not have and `yes` picks "1. Yes", that the pipe to `sh` is denied, that a command a Code Mode script moved to the background never comes back as an interim answer taken for final (`delegate wait` returns the report written after it ended), and that a read-only worker with an effort level refuses a shell write through its hook. Then it stops the workers.

`make sandbox` (scripts/sandbox-test.sh) never touches your real setup. It sets `HOME` to a temp folder, seeds a Claude Desktop config and Claude Code settings, and installs the freshly built archive with `install.sh`. It checks that a dry run changes nothing, that install keeps the existing entries and backs both files up, that a second install changes nothing, and that `delegate doctor` passes. Then it runs `go test -tags sandbox ./e2e` against the installed binary, with a private Herdr Core and a fake `claude` (`e2e/fakeclaude`) that writes a canned Code Mode transcript. That run covers the MCP handshake, the tool list, `start_worker` → `send_task` → `wait` → `get_result`, a `git push` permission prompt answered both ways with `respond`, a menu without "Yes" that strict `respond` refuses, the context size with its warning and limit (`context_full`, then `force`), an interim answer and the final one through the installed `delegate wait`, a hung worker reported `stalled`, a read-only worker with an effort level whose hook (the installed binary) refuses a write, and `stop_worker`. Last, `--uninstall` must restore both files, and the backups must be the original files. The `sandbox` workflow runs the same script on a clean `macos-latest` runner (Apple Silicon) for every push to `staging`, after installing Claude Code and Herdr Core from their official installers. Only the model's own work and Code Mode itself are left to `make e2e`.

Releases: push a tag `vX.Y.Z` and the `release` workflow builds darwin/linux/windows × amd64/arm64 archives with `checksums.txt` and publishes them. Tags with a `-` (like `v0.2.0-rc.1`) become pre-releases: `releases/latest` skips them, so normal installs don't pick them up.

### Testing a release before main

Changes land on the `staging` branch first. Tag a pre-release there and install it with the staging installer:

```bash
git checkout staging && git tag v0.2.0-rc.1 && git push origin v0.2.0-rc.1
curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/staging/install.sh | sh -s -- --prerelease
```

`--prerelease` takes the newest release, pre-releases included; `--version v0.2.0-rc.1` takes an exact one. When it works, merge `staging` into `main` and tag `vX.Y.Z` there.

## Uninstall

```bash
curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh -s -- --uninstall
# keep Code Mode in settings.json:
~/.local/bin/delegate uninstall --keep-code-mode && rm ~/.local/bin/delegate
```

On Windows: `& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.ps1))) -Uninstall`.

Uninstall shows the diff, backs the files up, and removes the worker registry. It removes `CLAUDE_CODE_EXPERIMENTAL_CODE_MODE` only if `delegate setup` added it (`--remove-code-mode` removes it anyway). Workers still running in Herdr are not touched: stop them with `stop_worker` or `hc kill`. You can also restore whole files from `~/.claude/backups/`. Restart Claude Desktop afterwards.

## License

[MIT](LICENSE)
