# claude-delegate

[English](README.md) · **Русский**

MCP-сервер `delegate` позволяет Claude Desktop поручать тяжёлую работу с локальными файлами и кодом интерактивным сессиям Claude Code с включённым **Code Mode**. Сессии работают в постоянных терминалах [Herdr Core](https://herdr.dev/core/).

Claude Desktop остаётся оркестратором: он ставит задачу, ждёт и получает только итог. Сам ход работы со всеми чтениями файлов, командами и скриптами Code Mode остаётся в контексте воркера, поэтому контекст Desktop не засоряется. Внутри воркера Code Mode объединяет много вызовов инструментов в один JavaScript-скрипт, так что воркер работает быстрее и тратит меньше своего контекста.

## Установка одним промптом

Откройте вкладку **Code** в Claude Desktop (или Claude Code в терминале) и вставьте:

```text
Install the delegate MCP server for Claude Desktop from https://github.com/Da1mon/claude-delegate.
1. Do a dry run first. On macOS or Linux run:
   curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh -s -- --dry-run
   On Windows run in PowerShell:
   & ([scriptblock]::Create((irm https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.ps1))) -DryRun
2. Show me the prerequisite checks and the config diff. For each warn or FAIL line, explain it and propose the fix. If Herdr Core (hc) is missing, show me the install command from https://herdr.dev/core/ and run it only after I agree.
3. After I confirm the diff, run the same command with --yes (-Yes on Windows) instead of the dry-run flag, then run `delegate doctor` (~/.local/bin/delegate on macOS/Linux) and show me the result.
4. Tell me to quit Claude Desktop completely (Cmd+Q on macOS) and open it again.
5. Answer me in Russian.
```

Обычная вкладка чата в Claude Desktop не умеет запускать команды на компьютере, поэтому нужна вкладка Code или терминал.

Что делает установщик:

1. Определяет ОС и процессор и скачивает подходящий архив из [последнего релиза](https://github.com/Da1mon/claude-delegate/releases/latest) по обычному HTTPS и сверяет его с `checksums.txt` (это защита от битой загрузки; у каждого релиза есть ещё аттестация сборки: `gh attestation verify <архив> -R Da1mon/claude-delegate`). Нужно только то, что уже есть в системе (`curl` или `wget`, `tar`, `shasum`; на Windows PowerShell): ни GitHub CLI, ни Go не требуются.
2. Кладёт бинарник в `~/.local/bin/delegate` (на Windows в `%LOCALAPPDATA%\Programs\claude-delegate\delegate.exe`).
3. Запускает `delegate setup`. Он проверяет требования, показывает diff каждого конфига, который изменит, спрашивает подтверждение (или принимает `--yes`) и перед записью копирует файл в `~/.claude/backups/<файл>.<время>.bak`. Меняется две вещи:
   - в `~/.claude/settings.json` добавляется `"env": {"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE": "1"}` (пропустить: `--no-code-mode`);
   - в `claude_desktop_config.json` Claude Desktop добавляется `mcpServers.delegate`. Остальные ключи и ваш `env` у delegate сохраняются.
4. Запускает `delegate doctor`.

Без промпта ту же команду можно запустить в терминале самому: перед изменениями она спросит подтверждение.

```bash
curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh
```

При первом запуске воркер сам отвечает на два вопроса Claude Code: доверять ли папке проекта (папку назвали вы) и включить ли Code Mode.

### Требования

| | |
|---|---|
| ОС | Проверено на macOS с Apple Silicon (macOS 27.2). Есть сборки для macOS Intel и Linux. Сборки для Windows экспериментальные и не проверялись. |
| Claude Code | **2.1.323 или новее** (проверено на 2.1.346), нативная сборка, подписка Claude или Console-аккаунт. |
| Herdr Core | `hc`, проверено на 0.1.23: приложение Herdr или отдельная установка с [herdr.dev/core](https://herdr.dev/core/). Сервер должен быть запущен (`hc server start`). |
| Claude Desktop | macOS или Windows. Официального Desktop для Linux нет, но сервер работает и с другими MCP-клиентами. |

Всё это проверяет `delegate doctor`.

### Сборка из исходников

Нужен Go 1.27+ (и golangci-lint 2.x для `make lint`).

```bash
git clone https://github.com/Da1mon/claude-delegate.git
cd claude-delegate
./scripts/install.sh            # собрать, положить в ~/.local/bin, запустить delegate setup
```

## Как Claude понимает, когда его вызывать

При подключении сервер передаёт Claude короткую инструкцию в поле MCP `instructions`: когда делегировать, в каком порядке вызывать инструменты и что воркер в статусе `blocked` ждёт вашего решения. Описания инструментов и каждый ответ `wait` повторяют главные правила, потому что MCP-клиенты не обязаны показывать `instructions` модели. Ничего добавлять в CLAUDE.md не нужно, тем более что чаты Claude Desktop его не читают.

Пользоваться просто: попросите обычными словами, например: «Запусти воркер в ~/repos/app и найди все битые ссылки в документации».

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
             [--effort <уровень>] --append-system-prompt <советы воркеру>
         с Code Mode (инструмент REPL)
```

Поток одной задачи выглядит так. `send_task` вставляет промпт в терминал воркера. `wait` вызывает серверный `terminal.wait`: Herdr Core держит его, пока ход агента не закончится, сессия не попросит подтверждения или не истечёт таймаут. Когда ход закончен, `wait` читает ответ из `.jsonl`-транскрипта, а не с экрана, и возвращает его вместе с числом скриптов Code Mode, вызовов инструментов, токенов и размером контекста воркера.

К системному промпту каждого воркера добавляются короткие советы: работать скриптами Code Mode и печатать только то, что нужно для следующего шага («читай широко, печатай узко»), не заканчивать ход, пока в фоне что-то работает, и завершать каждую задачу коротким отчётом. `DELEGATE_WORKER_GUIDANCE=0` их отключает.

## Инструменты

| Инструмент | Аргументы | Ответ |
|---|---|---|
| `list_workers` | — | `workers[]`: `worker`, `project_dir`, `status`, `code_mode`, `model`, `effort`, `profile`, `session_id`, `last_task_id`, `context_tokens` |
| `start_worker` | `project_dir` (абсолютный), `name?`, `model?` (по умолчанию `claude-opus-5-5`), `permission_mode?` (по умолчанию `auto`, ещё `acceptEdits`, `default`, `plan`; `bypassPermissions` и `dontAsk` отклоняются), `effort?` (`low`, `medium`, `high`, `xhigh`, `max`; по умолчанию как решит Claude Code), `profile?` (`default` или `read_only`, см. ниже) | handle `worker`, `status: idle`, `code_mode: on`; через 40 с `status: starting`, и запуск заканчивает `wait` |
| `send_task` | `worker`, `prompt` (к промпту, который начинается с `/`, `!` или `#`, добавляется `Task: `, чтобы Claude Code не принял его за команду), `force?` (отправить, даже если контекст за пределом) | `task_id`, `status: working`, `context_tokens` и `note`, когда контекст перешёл порог предупреждения |
| `wait` | `worker`, `timeout_s?` (1–50, по умолчанию 45), `max_chars?` | `status`: `done` (с `result`), `blocked` (с `question` и `screen`), `timeout`, `stalled` (со `screen`), `error`, `dead`, `idle` (готов и задач нет, или задача не стартовала) |
| `get_result` | `worker`, `task_id?`, `max_chars?` (8000) | `answer`, `truncated`, `finished`, `interim`, `background_pending`, `code_mode_used`, `repl_calls`, `tool_calls`, `tools`, `output_tokens`, `input_tokens`, `cache_creation_input_tokens`, `cache_read_input_tokens` (каждый ответ модели считается один раз), `context_tokens`, `duration_ms`, `transcript_path` |
| `respond` | `worker`, `answer` (`yes`, `no`, номер варианта или текст для вопроса) или `keys` (`enter`, `esc`, стрелки, `tab`, `space`, `1`–`9`, `y`, `n`) | что отправлено, выбранный вариант `option` в том виде, как он был на экране, и новый `status`; работает только в статусе `blocked`, на запрос разрешения текстом ответить нельзя; `yes` нажимает вариант 1, только если он называется «Yes», а номер должен быть среди вариантов на экране; во время запуска работают и `keys`, например для вопроса о доверии папке при `DELEGATE_TRUST_FOLDER=0` |
| `stop_worker` | `worker` | `stopped`, `session_id`, команда `resume` для ручного продолжения |

Ошибки приходят как результат с `isError` и JSON `{code, message, hint, screen?}`. Тексты ошибок и подсказок на английском, их читает модель.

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
| `context_full` | `send_task`: контекст воркера больше `DELEGATE_CONTEXT_LIMIT`; запустите нового воркера или поставьте `force` для маленького уточнения |
| `invalid_args`, `task_not_found`, `transcript_not_found`, `internal` | остальные случаи |

`wait` никогда не длится дольше 50 с: MCP-клиенты обрывают слишком долгие вызовы, поэтому оркестратор просто вызывает `wait` снова, пока статус `timeout`. Внутри одного вызова delegate держит один событийный `terminal.wait`; только два редких случая ниже проверяются раз в секунду.

### Размер контекста, промежуточные ответы и зависания

- **Размер контекста.** `context_tokens` показывает, сколько было в контексте воркера после его последнего ответа (input, cache read и cache creation этого ответа). Воркер сохраняет сессию между задачами, поэтому его контекст растёт. После `DELEGATE_CONTEXT_WARN` (200k) `send_task` добавляет предупреждение, а после `DELEGATE_CONTEXT_LIMIT` (300k) отказывает с `context_full`, чтобы долгоживущий воркер не упёрся в автокомпакт посреди задачи. Значения по умолчанию рассчитаны на модель с большим окном контекста; для модели с меньшим окном уменьшите оба. Пока фоновая работа прошлой задачи не закончилась, `send_task` тоже отказывает, если не задан `force`. Тогда запустите нового воркера с промптом, в котором есть всё нужное; `force: true` всё же отправит маленькое уточнение.
- **Промежуточные ответы.** Воркер может закончить ход, пока запущенная им в фоне команда или агент ещё работают; тогда его последнее сообщение ещё не отчёт. delegate видит это по транскрипту (фоновый запуск без task-notification или остановки после него), возвращает ответ с `interim: true` и `background_pending`, а следующий `wait` ждёт, пока воркер сам продолжит работу, и возвращает итоговый отчёт. Обычно Claude Code, пока работает его фоновая задача, продолжает сообщать, что занят, и тогда `wait` сразу возвращает итоговый отчёт; флаг нужен для случаев, когда он сообщает, что свободен. В Code Mode скрипт не может использовать `run_in_background`: команда уходит в фон, когда переживает таймаут, с которым её ждали.
- **Зависание.** Если Herdr Core считает воркер закончившим, а в транскрипте нет ответа на задачу дольше `DELEGATE_STALL_GRACE` (15 с), `wait` возвращает `stalled` с экраном, а не `done` с пустым результатом.

### Ожидание из Claude Code: `delegate wait`

Оркестратору, который умеет запускать команды в фоне (сессия Claude Code: вкладка Code в Claude Desktop, тред проекта, терминал), не нужно вызывать `wait` каждые 50 с. Он отправляет задачу через `send_task` и запускает

```bash
~/.local/bin/delegate wait --worker app            # по умолчанию --timeout 2h
```

с `run_in_background`. Команда держит то же событийное ожидание в цикле, пока ждёт, не тратит токены и печатает тот же JSON, что и инструмент `wait`, когда задача готова или воркеру нужен ответ. Коды выхода: 0 готово, 3 blocked, 4 таймаут, 5 промежуточный ответ (запустите ещё раз за итоговым), 6 stalled, 1 ошибка, 2 неверные аргументы. Команда читает тот же реестр воркеров, что и MCP-сервер, поэтому, если вы меняли `DELEGATE_STATE_DIR`, задайте его и здесь. Вкладка чата Claude Desktop команды запускать не умеет, поэтому там остаётся инструмент `wait`.

### Правила разрешений для воркеров

Воркеры запускаются в auto-режиме. Через `--settings` им передаются правила из [`internal/delegate/worker-settings.json`](internal/delegate/worker-settings.json), и эти правила действуют только на воркеров, а не на ваши обычные сессии:

- **ask** (спросить): `git push` (и `git -C <папка> push`), `git reset --hard`, `git clean`, `git branch -D`, рекурсивный `rm` (`rm -r`, `rm -R`, `rm -rf`, `rm -fr`, в том числе с флагами после пути или как `/bin/rm`), `find … -delete`, `sudo`. Обычный `rm -f файл` решает auto mode воркера, чтобы воркер не останавливался на каждом временном файле.
- **deny** (запретить): голая оболочка, читающая ввод (`sh`, `bash`, `zsh`, в том числе с `-` или `-s`). Claude Code проверяет каждую часть конвейера отдельно, поэтому именно это правило останавливает `curl … | sh`.

E2E-тест запускает настоящий воркер с Code Mode и проверяет, что `git push` и `git -C . push` останавливаются на подтверждение, а `echo 'touch x' | sh` запрещается и ничего не создаёт.

**Кто отвечает воркеру в статусе `blocked`.** Его видит и решает чат-оркестратор в Claude Desktop. По инструкции он может сам одобрить действие, которое не выходит за папку проекта воркера и обратимо в ней (удалить сборку или временную папку внутри проекта). Всё необратимое или за пределами папки (`git push`, `git reset --hard`, `git clean`, удаление вне папки, `sudo`) он обязан нести вам. Учтите:

- Оркестратор тоже модель. Текст, подброшенный в файл, на веб-страницу или в вывод инструмента, может уговорить его одобрить больше, чем одобрили бы вы. Инструкция велит игнорировать такой текст, но гарантии это не даёт.
- В Claude Desktop нет auto mode: отдельного классификатора, который проверял бы решения чата, нет, решает сам чат. Классификатор auto mode работает только внутри воркера (Claude Code).
- Если за компьютером никого нет (ночные прогоны), воркер, которому нужно ваше решение, так и останется в `blocked`, пока вы не ответите.

**Воркеры только для чтения.** `start_worker` с `profile: "read_only"` нужен для ревью, аудита и исследований. Такой воркер дополнительно получает запрет на инструменты правки (`Edit`, `Write`, `MultiEdit`, `NotebookEdit`; скрипты Code Mode правят через те же инструменты) и хук `PreToolUse` `delegate hook read-only`, который отклоняет команду оболочки, пишущую внутрь проекта: перенаправления вывода, `rm`, `mv`, `cp`, `touch`, `tee`, `sed -i`, команды git, меняющие репозиторий, установку пакетов, `find -delete`. Писать вне проекта (в свой scratchpad, в `/tmp`) можно, в том числе через here-document. При сбое хук запрещает: вызов, который он не смог прочитать, и вызов при хуке, который не запустился, отклоняются. Хук читает команду так, как прочитал бы её ревьюер, а не оболочка: что запишет скрипт или интерпретатор, он не оценивает.

Эти правила страхуют от случайностей, но не являются защитой. В документации Claude Code сказано, что правило Bash покрывает обычное написание команды и обходится другим написанием, а в auto mode классификатор оценивает скрипт Code Mode целиком. Запускайте воркеров только в папках, которым доверяете; ограничить их можно через `DELEGATE_ALLOWED_ROOTS`.

### Настройки через переменные окружения

Переменные задаются в блоке `env` записи `delegate` в конфиге Desktop; `delegate setup` их сохраняет.

| Переменная | Значение |
|---|---|
| `DELEGATE_MODEL` | модель по умолчанию (`claude-opus-5-5`) |
| `DELEGATE_PERMISSION_MODE` | режим по умолчанию (`auto`) |
| `DELEGATE_EFFORT` | уровень effort воркеров по умолчанию (`low`, `medium`, `high`, `xhigh`, `max`); пусто — как решит Claude Code |
| `DELEGATE_CONTEXT_WARN` | после этого размера контекста `send_task` добавляет предупреждение, в токенах (`200k`); `0` отключает |
| `DELEGATE_CONTEXT_LIMIT` | после этого размера контекста `send_task` отказывает, если не задан `force` (`300k`); `0` отключает |
| `DELEGATE_STALL_GRACE` | сколько ждать ответа от закончившего воркера, прежде чем вернуть `stalled` (`15s`) |
| `DELEGATE_WORKER_GUIDANCE` | `0`, чтобы не добавлять советы к системному промпту воркеров |
| `DELEGATE_HC_BIN` | путь к `hc`, если он не в `~/.local/bin` и не в PATH |
| `DELEGATE_CLAUDE_BIN` | команда claude. По умолчанию delegate ищет её сам: в своём PATH, затем в `~/.local/bin`, `~/.claude/local`, `~/.npm-global/bin`, `~/.bun/bin`, `/opt/homebrew/bin`, `/usr/local/bin` и, наконец, через ваш login shell |
| `DELEGATE_TRUST_FOLDER` | `0`, чтобы воркер сам не отвечал «да» на вопрос Claude Code «доверять ли папке»; тогда `start_worker` остановится на нём, и решите вы |
| `DELEGATE_ALLOWED_ROOTS` | папки (через `:`, на Windows через `;`), внутри которых должен быть `project_dir`; пусто — любая папка |
| `DELEGATE_STATE_DIR` | папка реестра воркеров (в нём открытым текстом хранятся последние 50 промптов каждого воркера) и записи об установке |
| `CLAUDE_CONFIG_DIR` | папка Claude Code, если она не `~/.claude` |

## Почему так, а не иначе

Решение принималось по результатам исследования и экспериментов от 13.12.2026.

| Вариант | Итог |
|---|---|
| **Herdr Core + интерактивный claude** | **Выбран.** Code Mode официально работает только в интерактивной сессии в терминале. У Herdr Core есть JSON-RPC API, статусы ходов агента, серверный `wait` с таймаутом и восстановление терминалов. |
| `claude -p` на задачу | Отброшен. Проверено: в `-p` Code Mode молча не включается, задача идёт обычными инструментами. |
| Фоновые сессии `claude --bg` | Отброшены. Проверено: Claude Code пишет «Code Mode … isn't available: for now it doesn't work in new background jobs». |
| Claude Agent SDK как исполнитель | Отброшен: в SDK не было Code Mode. |
| ACP/A2A-мосты (claude-agent-acp, a2acode) | Отброшены: они построены на Agent SDK, без Code Mode, а Desktop не является ни ACP-, ни A2A-клиентом. |
| `@cloudflare/codemode` прямо в Desktop | Отброшен: это code mode без Claude Code. Его исполнитель рассчитан на Cloudflare Workers, локальный сандбокс пришлось бы писать самим. |
| Старый TUI herdr 0.9.5, Rex, tmux | Не нужны: Herdr Core уже даёт API со статусами агента. У tmux статусы пришлось бы угадывать по экрану, у Rex нет публичного API. |

Язык выбран Go: официальный [go-sdk](https://github.com/modelcontextprotocol/go-sdk) входит в Tier 1, полностью поддерживает спецификацию 2026-07-28 и откатывается на старый handshake, а результат собирается в один бинарник без рантайма. Rust SDK поддерживает новую спецификацию только в бете, а TypeScript потребовал бы держать рантайм.

## Ограничения

- Code Mode экспериментальный: Anthropic может изменить или убрать его в любом релизе. Если он пропадёт, `start_worker` вернёт `code_mode_unavailable` и не станет молча работать без него.
- Code Mode требует полное имя модели (`claude-opus-5-5`, `claude-sonnet-5-5`, `claude-haiku-5-5`, `claude-fable-5-2`). С алиасами вроде `sonnet` он не включается.
- Готовность сессии и строка «Code Mode … is on» определяются по экрану при запуске. Если Claude Code поменяет эти тексты, понадобится правка в `service.go`.
- Ответ на подтверждения рассчитан на текущие диалоги Claude Code: пронумерованные варианты, выбранный отмечен `❯`. `respond` переводит выделение стрелками и нажимает Enter (`yes` — только проверив, что вариант 1 называется «Yes»), а `no` нажимает Esc. Claude Code не принимает нажатия сразу после появления диалога разрешения, поэтому нажатие, после которого диалог не изменился, повторяется, до 4 раз примерно за 6 с.
- Промежуточные ответы распознаются по записям, которые Claude Code пишет в транскрипт сейчас (вызовы с `run_in_background`, записи `<task-notification>`, инструменты остановки). Если формат изменится, промежуточный ответ будет считаться итоговым.
- Сессии с Code Mode продолжаются только с включённым Code Mode. Если переменную убрать, Claude Code переводит такую сессию на обычные инструменты.
- Пока работает только локальная машина: удалённые машины Herdr (`--on`) не поддерживаются.
- Если Herdr Core перезапустится, воркеры не восстанавливаются (иначе они потеряли бы правила разрешений): они получают статус `dead`, и их нужно запустить заново.
- Code Mode не включается при некоторых настройках: `apiKeyHelper`, шлюз или прокси, изменённая телеметрия, Bedrock или Vertex и ещё несколько из [документации Code Mode](https://code.claude.com/docs/en/code-mode). `delegate doctor` предупреждает о тех, что есть в `settings.json`; `start_worker` тогда вернёт `code_mode_unavailable`.
- Если у аккаунта нет auto mode, Claude Code стартует в обычном режиме, и воркер будет спрашивать разрешение почти на каждое действие.
- MCP-клиент может не передать модели поле `instructions`. На этот случай главные правила продублированы в описаниях инструментов.
- Бинарники не нотаризованы. `curl` не ставит на macOS флаг карантина, поэтому установщик работает; архив, скачанный в браузере, может потребовать `xattr -d com.apple.quarantine delegate`.

## Разработка

```bash
make test    # юнит-тесты с -race (фейковый Herdr Core, фикстуры транскриптов)
make lint    # gofmt, go vet, golangci-lint
make e2e     # настоящие воркеры в Herdr Core; тратит лимит подписки (несколько минут)
make sandbox # install.sh во временный HOME + весь MCP-поток с фейковым claude; без модели и ключа API
./scripts/build-release.sh v0.0.0-dev   # все архивы релиза в dist/
```

E2E-тест создаёт временную папку с markdown-файлами и запускает воркер через `bin/delegate` по MCP. Он проверяет, что найдены все битые ссылки и не найдено лишних, что в транскрипте есть вызовы `REPL`, что приходит `context_tokens`, что `git push` останавливается на подтверждение, что строгий `respond` отказывает на варианте, которого нет в настоящем диалоге, а `yes` выбирает «1. Yes», что конвейер в `sh` запрещён, что команда, которую скрипт Code Mode отправил в фон, не возвращается промежуточным ответом под видом итогового (`delegate wait` отдаёт отчёт, написанный после её завершения), и что воркер только для чтения с уровнем effort отклоняет запись через свой хук. Затем он останавливает воркеров.

`make sandbox` (scripts/sandbox-test.sh) не трогает вашу настоящую систему. Он ставит `HOME` во временную папку, кладёт туда конфиг Claude Desktop и настройки Claude Code и устанавливает свежесобранный архив через `install.sh`. Проверяется, что dry run ничего не меняет, что установка сохраняет существующие записи и делает бэкап обоих файлов, что повторная установка ничего не меняет и что `delegate doctor` проходит. Затем `go test -tags sandbox ./e2e` гоняет установленный бинарник с отдельным Herdr Core и фейковым `claude` (`e2e/fakeclaude`), который пишет готовый транскрипт с Code Mode. Этот прогон покрывает handshake MCP, список инструментов, `start_worker` → `send_task` → `wait` → `get_result`, запрос разрешения на `git push` с ответом «нет» и «да» через `respond`, меню без «Yes», на котором строгий `respond` отказывает, размер контекста с предупреждением и пределом (`context_full`, затем `force`), промежуточный и итоговый ответ через установленный `delegate wait`, зависший воркер со статусом `stalled`, воркер только для чтения с уровнем effort, чей хук (установленный бинарник) отклоняет запись, и `stop_worker`. В конце `--uninstall` должен вернуть оба файла, а бэкапы должны совпадать с исходными файлами. Workflow `sandbox` запускает тот же скрипт на чистом раннере `macos-latest` (Apple Silicon) при каждом пуше в `staging`, предварительно поставив Claude Code и Herdr Core официальными установщиками. На `make e2e` остаётся только работа самой модели и Code Mode.

Релизы: пушите тег `vX.Y.Z`, и workflow `release` соберёт архивы darwin/linux/windows × amd64/arm64 с `checksums.txt` и опубликует их. Теги с `-` (например, `v0.2.0-rc.1`) становятся пре-релизами: `releases/latest` их пропускает, поэтому обычная установка их не возьмёт.

### Проверка релиза до main

Изменения сначала попадают в ветку `staging`. Там ставится тег пре-релиза, и он устанавливается установщиком из staging:

```bash
git checkout staging && git tag v0.2.0-rc.1 && git push origin v0.2.0-rc.1
curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/staging/install.sh | sh -s -- --prerelease
```

`--prerelease` берёт самый новый релиз, включая пре-релизы; `--version v0.2.0-rc.1` берёт конкретный. Когда всё работает, `staging` вливается в `main`, и там ставится тег `vX.Y.Z`.

## Удаление

```bash
curl -fsSL https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.sh | sh -s -- --uninstall
# оставить Code Mode в settings.json:
~/.local/bin/delegate uninstall --keep-code-mode && rm ~/.local/bin/delegate
```

На Windows: `& ([scriptblock]::Create((irm https://raw.githubusercontent.com/Da1mon/claude-delegate/main/install.ps1))) -Uninstall`.

Удаление показывает diff, делает резервные копии и удаляет реестр воркеров. `CLAUDE_CODE_EXPERIMENTAL_CODE_MODE` убирается, только если его добавил `delegate setup` (`--remove-code-mode` уберёт его в любом случае). Воркеры, которые ещё работают в Herdr, не трогаются: остановите их через `stop_worker` или `hc kill`. Можно вернуть и прежние файлы целиком из `~/.claude/backups/`. После удаления перезапустите Claude Desktop.

## Лицензия

[MIT](LICENSE)
