# Token benchmark

Checks that a Claude Desktop orchestrator really hands file-heavy work to a
delegate worker, that the worker really uses Code Mode, and how many tokens
that saves.

## What runs

A seeded fixture (`bench/fixture`, 275 files, ~3 MB): Markdown docs with 26
broken links, 100 service logs, and a small Go module. Each run gets a fresh
git copy of it. Four tasks, each with a deterministic check (`bench/check`):

| task | what | check |
|---|---|---|
| links | find broken relative links and anchors under docs/ | precision/recall on file:line |
| stats | per-service requests, errors, p95 latency over the logs | every field exact |
| rename | rename calc.ComputeTotal to SumLineItems, keep traps | go/ast facts + go test |
| control | change one line of docs/README.md | exact file |

Arms (`bench/tasks.go`):

- **A**: `claude -p` alone in the project, ordinary tools, Code Mode off.
- **B**: orchestrator (`claude -p` with only the delegate MCP, no built-in tools,
  a Desktop-like system prompt) and a delegate worker with Code Mode off.
- **C**: as B, worker with Code Mode.
- **D**: as C, plus `prompts/worker-hint.md` appended to the worker's system prompt.
- **E** (optional): `claude -p` alone with Code Mode.

Task prompts never mention delegate: the orchestrator has to pick it from the
server's instructions and tool descriptions.

## Metrics

From the transcripts (`~/.claude/projects/...`, usage counted once per model
response): input, output, cache write and cache read tokens of the main agent
and of the workers, model calls, tool calls (REPL = Code Mode scripts), the
main agent's peak context, the bytes delegate returned to the orchestrator
(`DELEGATE_TRACE_FILE`), wall time and the check's score. Tokens are summed as
input-token equivalents: input + 1.25 x cache write + 0.1 x cache read + 5 x output.

## Running

```sh
scripts/bench-overnight.sh -start-at 01:00          # A,B,C,D x 4 tasks x 3 reps
go run ./bench/cmd/bench run -arms C -tasks links -reps 1 -out ~/delegate-bench/try
go run ./bench/cmd/bench report -in ~/delegate-bench/night-YYYYMMDD
```

Results go to `~/delegate-bench/<name>/`: `results.jsonl`, `report.md` (rewritten
after every run), and `runs/<task>-<arm>-<rep>/` with the repo copy, the
orchestrator's JSON output, delegate's trace and state. Rerunning with the same
`-out` skips finished runs. On a usage limit the runner waits (`-limit-wait`,
default 30 min) and retries.

Needs Herdr Core running and Claude Code logged in, like delegate itself.

## Tuning texts

`-text FILE` passes `DELEGATE_TEXT_FILE` to delegate: a JSON file that replaces
the server instructions and any tool description, so wordings can be compared
without a rebuild:

```json
{"instructions": "...", "tools": {"send_task": "...", "wait": "..."}}
```

Worker-side variants go in `prompts/worker-hint.md` (arm D).
