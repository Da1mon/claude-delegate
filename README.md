# claude-delegate

MCP-сервер `delegate` позволяет Claude Desktop поручать тяжёлую работу с локальными файлами и кодом интерактивным сессиям Claude Code с включённым **Code Mode**. Сессии работают в постоянных терминалах [Herdr Core](https://herdr.dev/core/).

Claude Desktop остаётся оркестратором: он ставит задачу, ждёт и получает только итог. Сам ход работы со всеми чтениями файлов, командами и скриптами Code Mode остаётся в контексте воркера, поэтому контекст Desktop не засоряется. Внутри воркера Code Mode объединяет много вызовов инструментов в один JavaScript-скрипт, так что воркер работает быстрее и тратит меньше своего контекста.

## Схема

```
Claude Desktop (оркестратор)
   │  stdio, MCP (2026-07-28 или 2025-11-25, версию согласует go-sdk)
   ▼
delegate  (~/.local/bin/delegate, один Go-бинарник)
   ├─ registry  ~/.local/state/claude-delegate/workers.json   handle → терминал, папка, session id
   ├─ Herdr Core JSON-RPC через `hc connect`
   │     terminal.run → terminal.send → terminal.wait (событийно, без поллинга) → terminal.keys/read
   └─ чтение транскрипта ~/.claude/projects/<slug(папки)>/<session-id>.jsonl
   ▼
Herdr Core: постоянные терминалы, по одному на проект
   └─ claude --model claude-opus-5-5 --permission-mode auto --session-id <uuid> --settings <правила>
         с Code Mode (инструмент REPL)
```

Поток одной задачи выглядит так. `send_task` вставляет промпт в терминал воркера. `wait` вызывает серверный `terminal.wait`: Herdr Core держит его, пока ход агента не закончится, сессия не попросит подтверждения или не истечёт таймаут. Когда ход закончен, `wait` читает ответ из `.jsonl`-транскрипта, а не с экрана, и возвращает его вместе с числом скриптов Code Mode, вызовов инструментов и токенов.

## Требования

- macOS (проверено на macOS 27.2, arm64).
- Claude Code **2.1.323 или новее** (проверено на 2.1.346), нативная сборка, подписка Claude или Console-аккаунт.
- Herdr Core (`hc`, проверено на 0.1.23). Подойдёт приложение Herdr или отдельная установка с [herdr.dev/core](https://herdr.dev/core/).
- Go 1.27+ для сборки. Для `make lint` нужен ещё golangci-lint 2.x.

## Установка

```bash
gh repo clone Da1mon/claude-delegate
cd claude-delegate
./scripts/install.sh
```

Скрипт делает три вещи и перед каждой правкой сохраняет копию файла в `~/.claude/backups/<файл>.<время>.bak`:

1. Собирает бинарник и кладёт его в `~/.local/bin/delegate`.
2. Добавляет `"env": {"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE": "1"}` в `~/.claude/settings.json`. Переменная задаётся в settings.json, а не через `export`, потому что так её видят и сессии, которые Herdr поднимает заново после рестарта.
3. Добавляет в `~/Library/Application Support/Claude/claude_desktop_config.json` такой блок:

   ```json
   "mcpServers": {
     "delegate": { "command": "/Users/<you>/.local/bin/delegate", "args": [] }
   }
   ```

После этого полностью закройте Claude Desktop (Cmd+Q) и откройте снова.

При первом запуске воркер сам отвечает на два вопроса Claude Code: доверять ли папке проекта (папку назвали вы) и включить ли Code Mode.

## Использование

В Claude Desktop достаточно попросить обычными словами, например: «Запусти воркер в ~/repos/app и найди все битые ссылки в документации». Desktop сам вызовет инструменты.

| Инструмент | Аргументы | Ответ |
|---|---|---|
| `list_workers` | — | `workers[]`: `worker`, `project_dir`, `status`, `code_mode`, `model`, `session_id`, `last_task_id` |
| `start_worker` | `project_dir` (абсолютный), `name?`, `model?` (по умолчанию `claude-opus-5-5`), `permission_mode?` (по умолчанию `auto`) | handle `worker`, `status: idle`, `code_mode: on` |
| `send_task` | `worker`, `prompt` | `task_id`, `status: working` |
| `wait` | `worker`, `timeout_s?` (1–50, по умолчанию 45), `max_chars?` | `status`: `done` (с `result`), `blocked` (с `question` и `screen`), `timeout`, `error`, `dead`, `idle` (задача не стартовала) |
| `get_result` | `worker`, `task_id?`, `max_chars?` (8000) | `answer`, `truncated`, `finished`, `code_mode_used`, `repl_calls`, `tool_calls`, `tools`, `output_tokens`, `duration_ms`, `transcript_path` |
| `respond` | `worker`, `answer` (`yes`, `no`, номер варианта или текст) или `keys` | что отправлено и новый `status` |
| `stop_worker` | `worker` | `stopped`, `session_id`, команда `resume` для ручного продолжения |

Ошибки приходят как результат с `isError` и JSON `{code, message, hint, screen?}`. Коды ошибок:

| Код | Когда |
|---|---|
| `mux_unavailable` | Herdr Core не запущен или `hc` не найден; в подсказке сказано, как его запустить |
| `worker_not_found` | нет воркера с таким handle |
| `worker_exists` | воркер с таким именем уже работает |
| `worker_dead` | терминал или claude завершился |
| `worker_busy` | воркер ещё выполняет задачу |
| `worker_blocked` / `worker_not_blocked` | сессия ждёт ответа или, наоборот, не ждёт его |
| `code_mode_unavailable` | Code Mode не включился, причина взята из строки «isn't available» |
| `startup_stuck` | сессия не стала готовой за 90 с; в ответе есть экран |
| `invalid_args`, `task_not_found`, `transcript_not_found`, `internal` | остальные случаи |

`wait` никогда не длится дольше 50 с: MCP-клиенты обрывают слишком долгие вызовы, поэтому оркестратор просто вызывает `wait` снова, пока статус `timeout`. Внутри одного вызова delegate ничего не опрашивает в цикле, а держит один событийный `terminal.wait`.

### Правила разрешений для воркеров

Воркеры запускаются в auto-режиме. Через `--settings` им передаются правила из [`internal/delegate/worker-settings.json`](internal/delegate/worker-settings.json), и эти правила действуют только на воркеров, а не на ваши обычные сессии:

- **ask** (спросить): `git push`, `rm -rf`, `rm -fr`, `rm -r`, `sudo`. Воркер переходит в `blocked`, и Desktop отвечает через `respond` или спрашивает вас.
- **deny** (запретить): `curl … | sh/bash/zsh`, `wget … | sh/bash/zsh`.

В e2e-тесте проверено, что Claude Code показывает «Rule Bash(git push *) from command line arguments overrides auto mode» и ждёт ответа.

### Настройки через переменные окружения

Переменные можно задать в блоке `env` записи `delegate` в конфиге Desktop.

| Переменная | Значение |
|---|---|
| `DELEGATE_MODEL` | модель по умолчанию (`claude-opus-5-5`) |
| `DELEGATE_PERMISSION_MODE` | режим по умолчанию (`auto`) |
| `DELEGATE_HC_BIN` | путь к `hc`, если он не в `~/.local/bin` и не в PATH |
| `DELEGATE_CLAUDE_BIN` | команда claude (по умолчанию `claude` из PATH Herdr Core) |
| `DELEGATE_STATE_DIR` | папка реестра воркеров |
| `CLAUDE_CONFIG_DIR` | папка Claude Code, если она не `~/.claude` |

## Почему так, а не иначе

Решение принималось по результатам исследования и экспериментов от 13.12.2026.

| Вариант | Итог |
|---|---|
| **Herdr Core + интерактивный claude** | **Выбран.** Code Mode официально работает только в интерактивной сессии в терминале. У Herdr Core есть JSON-RPC API, статусы ходов агента, серверный `wait` с таймаутом и восстановление терминалов. |
| `claude -p` на задачу | Отброшен. Проверено: в `-p` Code Mode молча не включается, задача идёт обычными инструментами. |
| Фоновые сессии `claude --bg` | Отброшены. Проверено: Claude Code пишет «Code Mode … isn't available: for now it doesn't work in new background jobs». |
| Claude Agent SDK как исполнитель | Отброшен: в SDK нет Code Mode. |
| ACP/A2A-мосты (claude-agent-acp, a2acode) | Отброшены: они построены на Agent SDK, без Code Mode, а Desktop не является ни ACP-, ни A2A-клиентом. |
| `@cloudflare/codemode` прямо в Desktop | Отброшен: это code mode без Claude Code. Его исполнитель рассчитан на Cloudflare Workers, локальный сандбокс пришлось бы писать самим. |
| Старый TUI herdr 0.9.5, Rex, tmux | Не нужны: Herdr Core уже даёт API со статусами агента. У tmux статусы пришлось бы угадывать по экрану, у Rex нет публичного API. |

Язык выбран Go: официальный [go-sdk](https://github.com/modelcontextprotocol/go-sdk) входит в Tier 1, полностью поддерживает спецификацию 2026-07-28 и откатывается на старый handshake, а результат собирается в один бинарник без рантайма. Rust SDK поддерживает новую спецификацию только в бете, а TypeScript потребовал бы держать рантайм.

## Ограничения

- Code Mode экспериментальный: Anthropic может изменить или убрать его в любом релизе. Если он пропадёт, `start_worker` вернёт `code_mode_unavailable` и не станет молча работать без него.
- Code Mode требует полное имя модели (`claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5`, `claude-fable-5-2`). С алиасами вроде `sonnet` он не включается.
- Готовность сессии и строка «Code Mode … is on» определяются по экрану при запуске. Если Claude Code поменяет эти тексты, понадобится правка в `service.go`.
- Ответ на подтверждения (`respond: yes` нажимает «1», `no` нажимает Esc) рассчитан на текущие диалоги Claude Code.
- Сессии с Code Mode продолжаются только с включённым Code Mode. Если переменную убрать, Claude Code переводит такую сессию на обычные инструменты.
- Пока работает только локальная машина: удалённые машины Herdr (`--on`) не поддерживаются.

## Разработка

```bash
make test    # юнит-тесты с -race (фейковый Herdr Core, фикстуры транскриптов)
make lint    # gofmt, go vet, golangci-lint
make e2e     # настоящий воркер в Herdr Core; тратит лимит подписки (~20 с)
```

E2E-тест создаёт временную папку с markdown-файлами и запускает воркер через `bin/delegate` по MCP. Он проверяет, что найдены все битые ссылки и не найдено лишних, что в транскрипте есть вызовы `REPL`, что `git push` останавливается на подтверждение и `respond` снимает блокировку, а затем останавливает воркер.

## Откат

```bash
./scripts/uninstall.sh                   # убрать delegate и Code Mode из конфигов, удалить бинарник
./scripts/uninstall.sh --keep-code-mode  # то же, но Code Mode в settings.json оставить
```

Можно вернуть и прежние файлы целиком из `~/.claude/backups/` (`settings.json.<время>.bak`, `claude_desktop_config.json.<время>.bak`). После отката перезапустите Claude Desktop. Если вы ставили golangci-lint только ради этого проекта, удалите его через `brew uninstall golangci-lint`.
