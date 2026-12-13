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
         with Code Mode (the REPL tool)
```

One task goes like this. `send_task` pastes the prompt into the worker's terminal. `wait` calls the server-side `terminal.wait`: Herdr Core holds it until the agent's turn ends, the session asks for confirmation, or the timeout passes. When the turn is over, `wait` reads the answer from the `.jsonl` transcript rather than from the screen, and returns it together with the number of Code Mode scripts, tool calls and tokens.

## Tools

| Tool | Arguments | Answer |
|---|---|---|
| `list_workers` | — | `workers[]`: `worker`, `project_dir`, `status`, `code_mode`, `model`, `session_id`, `last_task_id` |
| `start_worker` | `project_dir` (absolute), `name?`, `model?` (default `claude-opus-5-5`), `permission_mode?` (`auto` by default, or `acceptEdits`, `default`, `plan`; `bypassPermissions` and `dontAsk` are refused) | handle `worker`, `status: idle`, `code_mode: on`; after 40 s `status: starting`, and `wait` finishes the startup |
| `send_task` | `worker`, `prompt` (one starting with `/`, `!` or `#` gets a `Task: ` prefix, so Claude Code doesn't read it as a command) | `task_id`, `status: working` |
| `wait` | `worker`, `timeout_s?` (1–50, default 45), `max_chars?` | `status`: `done` (with `result`), `blocked` (with `question` and `screen`), `timeout`, `error`, `dead`, `idle` (ready, no task, or the task did not start) |
| `get_result` | `worker`, `task_id?`, `max_chars?` (8000) | `answer`, `truncated`, `finished`, `code_mode_used`, `repl_calls`, `tool_calls`, `tools`, `output_tokens`, `input_tokens`, `cache_creation_input_tokens`, `cache_read_input_tokens` (each response counted once), `duration_ms`, `transcript_path` |
| `respond` | `worker`, `answer` (`yes`, `no`, option number, or text for a question) or `keys` (`enter`, `esc`, arrows, `tab`, `space`, `1`–`9`, `y`, `n`) | what was sent and the new `status`; works only while the worker is `blocked`, and a permission prompt takes no free text; during startup `keys` also work, e.g. for the trust dialog with `DELEGATE_TRUST_FOLDER=0` |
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
| `invalid_args`, `task_not_found`, `transcript_not_found`, `internal` | everything else |

`wait` never takes longer than 50 s, because MCP clients cut off long calls. The orchestrator just calls `wait` again while the status is `timeout`. Within one call delegate polls nothing: it holds a single event-driven `terminal.wait`.

### Permission rules for workers

Workers run in auto mode. They get the rules in [`internal/delegate/worker-settings.json`](internal/delegate/worker-settings.json) via `--settings`, and these rules apply only to workers, not to your own sessions:

- **ask**: `git push` (also `git -C <dir> push`), `git reset --hard`, `git clean`, `git branch -D`, recursive `rm` (`rm -r`, `rm -R`, `rm -rf`, `rm -fr`, also with the flags after the path or as `/bin/rm`), `find … -delete`, `sudo`. A plain `rm -f file` is left to the worker's auto mode, so workers don't stop on every temp file.
- **deny**: a bare shell reading its input (`sh`, `bash`, `zsh`, also with `-` or `-s`). Claude Code checks each part of a pipeline separately, so this is what stops `curl … | sh`.

The e2e test runs a real Code Mode worker and checks that `git push` and `git -C . push` stop for approval and that `echo 'touch x' | sh` is denied and creates nothing.

**Who answers a `blocked` worker.** The orchestrating chat in Claude Desktop sees `blocked` and decides. Its instructions let it approve by itself an action that stays inside the worker's project folder and can be undone there (deleting build output or temp folders in it). Anything irreversible or outside the folder (`git push`, `git reset --hard`, `git clean`, deleting outside the folder, `sudo`) it must bring to you. Keep in mind:

- The orchestrator is a model too. Text planted in a file, web page or tool output could talk it into approving more than you would. Its instructions tell it to ignore such text, but that is not a guarantee.
- Claude Desktop has no auto mode: no separate classifier checks the chat's decisions, the chat itself decides. The auto-mode classifier runs only inside the worker (Claude Code).
- With nobody at the computer (overnight runs), a worker that needs your decision stays `blocked` until you answer.

These rules are a safety net against accidents, not a security boundary. Claude Code's docs say a Bash rule covers the usual way to write a command and can be bypassed by another spelling, and in auto mode the classifier judges a Code Mode script as a whole. Start workers only in folders you trust; `DELEGATE_ALLOWED_ROOTS` limits which ones.

### Environment variables

Set them in the `env` block of the `delegate` entry in Desktop's config; `delegate setup` keeps them.

| Variable | Meaning |
|---|---|
| `DELEGATE_MODEL` | default model (`claude-opus-5-5`) |
| `DELEGATE_PERMISSION_MODE` | default mode (`auto`) |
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
- Answers to confirmations (`respond: yes` presses "1", `no` presses Esc) target the current Claude Code dialogs.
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
make e2e     # a real worker in Herdr Core; uses your subscription quota (~20 s)
make sandbox # install.sh into a temp HOME + the MCP flow with a fake claude; no model, no API key
./scripts/build-release.sh v0.0.0-dev   # all release archives into dist/
```

The e2e test creates a temp folder with markdown files and starts a worker through `bin/delegate` over MCP. It checks that every broken link is found and nothing extra, that the transcript has `REPL` calls, that `git push` stops for confirmation and `respond` unblocks it, and then stops the worker.

`make sandbox` (scripts/sandbox-test.sh) never touches your real setup. It sets `HOME` to a temp folder, seeds a Claude Desktop config and Claude Code settings, and installs the freshly built archive with `install.sh`. It checks that a dry run changes nothing, that install keeps the existing entries and backs both files up, that a second install changes nothing, and that `delegate doctor` passes. Then it runs `go test -tags sandbox ./e2e` against the installed binary, with a private Herdr Core and a fake `claude` (`e2e/fakeclaude`) that writes a canned Code Mode transcript. That run covers the MCP handshake, the tool list, `start_worker` → `send_task` → `wait` → `get_result`, a `git push` permission prompt answered both ways with `respond`, and `stop_worker`. Last, `--uninstall` must restore both files, and the backups must be the original files. The `sandbox` workflow runs the same script on a clean `macos-latest` runner (Apple Silicon) for every push to `staging`, after installing Claude Code and Herdr Core from their official installers. Only the model's own work and Code Mode itself are left to `make e2e`.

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
