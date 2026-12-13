// Package delegate is the logic behind the MCP tools: start interactive
// Claude Code workers with Code Mode in Herdr Core terminals, send them
// tasks, wait for them on the core's events, and read results from their
// transcripts.
package delegate

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/transcript"
)

// Config holds the service's settings.
type Config struct {
	ClaudeDir       string        // ~/.claude
	ClaudeBin       string        // "claude"
	Model           string        // default worker model
	PermissionMode  string        // default worker permission mode
	StartupTimeout  time.Duration // how long start_worker waits for a ready session
	TrustFolder     bool          // answer the folder-trust dialog for the given project dir
	RequireCodeMode bool          // stop and fail when Code Mode does not come up
}

// DefaultConfig returns the defaults, with overrides from the environment.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	c := Config{
		ClaudeDir:       filepath.Join(home, ".claude"),
		ClaudeBin:       "claude",
		Model:           "claude-opus-5-5",
		PermissionMode:  "auto",
		StartupTimeout:  90 * time.Second,
		TrustFolder:     true,
		RequireCodeMode: true,
	}
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		c.ClaudeDir = v
	}
	if v := os.Getenv("DELEGATE_CLAUDE_BIN"); v != "" {
		c.ClaudeBin = v
	}
	if v := os.Getenv("DELEGATE_MODEL"); v != "" {
		c.Model = v
	}
	if v := os.Getenv("DELEGATE_PERMISSION_MODE"); v != "" {
		c.PermissionMode = v
	}
	return c
}

// Service implements the tools.
type Service struct {
	api   hc.API
	store *registry.Store
	cfg   Config
	// pause is the short pause between screen checks during startup only.
	pause time.Duration
}

// New returns a service.
func New(api hc.API, store *registry.Store, cfg Config) *Service {
	return &Service{api: api, store: store, cfg: cfg, pause: 700 * time.Millisecond}
}

// Statuses reported to the orchestrator.
const (
	StatusIdle     = "idle"     // ready for a task
	StatusWorking  = "working"  // a task is running
	StatusDone     = "done"     // the last task finished
	StatusBlocked  = "blocked"  // waiting for an answer (permission or question)
	StatusError    = "error"    // the session reported an error
	StatusTimeout  = "timeout"  // wait returned before the task finished
	StatusDead     = "dead"     // the terminal is gone
	StatusStarting = "starting" // the session has not reported a status yet
)

// Screen markers printed by Claude Code.
const (
	markCodeModeOn      = "Code Mode (experimental) is on"
	markCodeModeMissing = "Code Mode (experimental) isn't available"
	markCodeModeLater   = "Code Mode (experimental) will be on after"
	markCodeModeConsent = "Yes, turn on Code Mode"
	markTrust           = "Yes, I trust this folder"
)

var nameRe = regexp.MustCompile(`[^a-z0-9_-]+`)

func sanitizeName(s string) string {
	s = nameRe.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-_")
	if len(s) > 24 {
		s = strings.Trim(s[:24], "-_")
	}
	return s
}

func terminalName(id string) string { return "cd-" + id }
func callerID(id string) string     { return "delegate-" + id }

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// WorkerInfo is one worker as list_workers and start_worker report it.
type WorkerInfo struct {
	Worker     string `json:"worker"`
	ProjectDir string `json:"project_dir"`
	Status     string `json:"status"`
	CodeMode   string `json:"code_mode"`
	Model      string `json:"model"`
	SessionID  string `json:"session_id"`
	Terminal   string `json:"terminal"`
	LastTaskID int    `json:"last_task_id,omitempty"`
	Note       string `json:"note,omitempty"`
}

func statusOf(t hc.Terminal) string {
	if t.State != "" && t.State != "live" {
		return StatusDead
	}
	switch t.Status.State {
	case "working":
		return StatusWorking
	case "blocked":
		return StatusBlocked
	case "error":
		return StatusError
	case "done":
		return StatusDone
	case "idle":
		return StatusIdle
	}
	return StatusStarting
}

func info(w registry.Worker, status string) WorkerInfo {
	wi := WorkerInfo{
		Worker: w.ID, ProjectDir: w.ProjectDir, Status: status, CodeMode: w.CodeMode,
		Model: w.Model, SessionID: w.SessionID, Terminal: w.Terminal,
	}
	if t, ok := w.LastTask(); ok {
		wi.LastTaskID = t.ID
	}
	return wi
}

// List returns every registered worker with its live status.
func (s *Service) List(ctx context.Context) ([]WorkerInfo, error) {
	ws, err := s.store.List()
	if err != nil {
		return nil, err
	}
	out := make([]WorkerInfo, 0, len(ws))
	for _, w := range ws {
		t, err := s.api.Get(ctx, w.Terminal)
		if err != nil {
			if errors.Is(err, hc.ErrUnavailable) {
				return nil, fromHC(err, w.ID)
			}
			out = append(out, info(w, StatusDead))
			continue
		}
		out = append(out, info(w, statusOf(t)))
	}
	return out, nil
}

// StartParams are start_worker's arguments.
type StartParams struct {
	ProjectDir     string
	Name           string
	Model          string
	PermissionMode string
}

// Start launches an interactive claude with Code Mode in a new terminal and
// waits until it is ready for a task.
func (s *Service) Start(ctx context.Context, p StartParams) (WorkerInfo, error) {
	dir, err := resolveDir(p.ProjectDir)
	if err != nil {
		return WorkerInfo{}, err
	}
	name := p.Name
	if name == "" {
		name = filepath.Base(dir)
	}
	id := sanitizeName(name)
	if id == "" {
		return WorkerInfo{}, errf(CodeInvalidArgs, "Имя: латиница, цифры, - и _.", "недопустимое имя воркера %q", name)
	}
	model := firstNonEmpty(p.Model, s.cfg.Model)
	mode := firstNonEmpty(p.PermissionMode, s.cfg.PermissionMode)

	// An old handle with the same id: refuse if alive, forget if dead.
	if old, err := s.store.Get(id); err == nil {
		if t, gerr := s.api.Get(ctx, old.Terminal); gerr == nil && t.State == "live" {
			return WorkerInfo{}, errf(CodeWorkerExists,
				"Используйте этот воркер (send_task) или остановите его (stop_worker), либо задайте другое name.",
				"воркер %q уже запущен в %s", id, old.ProjectDir)
		} else if errors.Is(gerr, hc.ErrUnavailable) {
			return WorkerInfo{}, fromHC(gerr, id)
		}
		_ = s.api.Remove(ctx, old.Terminal)
	}

	settings, err := WorkerSettingsJSON()
	if err != nil {
		return WorkerInfo{}, err
	}
	sid := newUUID()
	argv := []string{
		s.cfg.ClaudeBin,
		"--model", model,
		"--permission-mode", mode,
		"--session-id", sid,
		"--name", "delegate: " + id,
		"--settings", settings,
	}
	t, err := s.api.Run(ctx, hc.RunParams{
		Argv:     argv,
		Cwd:      dir,
		Name:     terminalName(id),
		Env:      map[string]string{"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE": "1"},
		Labels:   map[string]string{"delegate": "worker", "delegate-worker": id},
		Keep:     true,
		NoParent: true,
		NoNotify: true,
	})
	if err != nil {
		return WorkerInfo{}, fromHC(err, id)
	}
	w := registry.Worker{
		ID: id, Terminal: t.Address, ProjectDir: dir, SessionID: sid, Model: model,
		CodeMode: "unknown", CreatedAt: time.Now().UTC(),
	}
	if err := s.save(w); err != nil {
		return WorkerInfo{}, err
	}

	codeMode, status, err := s.awaitReady(ctx, w)
	if err != nil {
		return WorkerInfo{}, err
	}
	w.CodeMode = codeMode
	if err := s.save(w); err != nil {
		return WorkerInfo{}, err
	}
	if codeMode != "on" && s.cfg.RequireCodeMode {
		screen := s.screen(ctx, w.Terminal, 40)
		_ = s.api.Kill(ctx, w.Terminal)
		_ = s.api.Remove(ctx, w.Terminal)
		_ = s.forget(w.ID)
		return WorkerInfo{}, &Error{
			Code:    CodeCodeModeUnavailable,
			Message: "Code Mode не включился: " + codeMode,
			Hint: "Проверьте модель (полное имя, например claude-opus-5-5), версию Claude Code (>= 2.1.323) и " +
				"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE=1 в ~/.claude/settings.json.",
			Screen: screen,
		}
	}
	wi := info(w, status)
	if codeMode != "on" {
		wi.Note = "Code Mode не включён: воркер работает обычными инструментами."
	}
	return wi, nil
}

// awaitReady answers the startup dialogs and reads the Code Mode line.
func (s *Service) awaitReady(ctx context.Context, w registry.Worker) (codeMode, status string, err error) {
	deadline := time.Now().Add(s.cfg.StartupTimeout)
	codeMode = "unknown"
	answeredTrust, answeredConsent := false, false
	for {
		t, err := s.api.Get(ctx, w.Terminal)
		if err != nil {
			return "", "", fromHC(err, w.ID)
		}
		st := statusOf(t)
		if st == StatusDead {
			return "", "", &Error{Code: CodeWorkerDead, Message: "claude завершился при запуске",
				Hint: "Проверьте, что `claude` запускается в этой папке вручную.", Screen: s.screen(ctx, w.Terminal, 40)}
		}
		screen := s.screen(ctx, w.Terminal, 0)
		switch {
		case strings.Contains(screen, markTrust) && !answeredTrust:
			if !s.cfg.TrustFolder {
				return "", "", &Error{Code: CodeStartupStuck, Message: "Claude Code спрашивает, доверять ли папке",
					Hint: "Ответьте через respond или запустите claude в этой папке один раз вручную.", Screen: screen}
			}
			if err := s.api.Keys(ctx, w.Terminal, []string{"down", "enter"}); err != nil {
				return "", "", fromHC(err, w.ID)
			}
			answeredTrust = true
			continue
		case strings.Contains(screen, markCodeModeConsent) && !answeredConsent:
			if err := s.api.Keys(ctx, w.Terminal, []string{"down", "enter"}); err != nil {
				return "", "", fromHC(err, w.ID)
			}
			answeredConsent = true
			continue
		}
		if line := lineWith(screen, markCodeModeMissing); line != "" {
			codeMode = "unavailable: " + strings.TrimSpace(strings.TrimPrefix(line, "⚠"))
		} else if strings.Contains(screen, markCodeModeOn) {
			codeMode = "on"
		} else if strings.Contains(screen, markCodeModeLater) {
			codeMode = "off: включится только после перезапуска сессии"
		}
		if st == StatusIdle || st == StatusDone {
			if codeMode == "unknown" {
				codeMode = "off"
			}
			return codeMode, StatusIdle, nil
		}
		if st == StatusBlocked {
			return "", "", &Error{Code: CodeStartupStuck, Message: "при запуске Claude Code ждёт ответа",
				Hint: "Ответьте через respond (воркер уже зарегистрирован) или остановите его.", Screen: screen}
		}
		if time.Now().After(deadline) {
			return "", "", &Error{Code: CodeStartupStuck, Message: "сессия не стала готовой за отведённое время",
				Hint: "Посмотрите экран и ответьте через respond, либо stop_worker.", Screen: screen}
		}
		// The core holds this until the program reports a status, or the
		// timeout passes; the pause keeps an idle-but-not-ready screen from
		// spinning.
		if _, err := s.api.Wait(ctx, w.Terminal, callerID(w.ID), 3*time.Second); err != nil {
			return "", "", fromHC(err, w.ID)
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(s.pause):
		}
	}
}

// SendResult is send_task's answer.
type SendResult struct {
	Worker string `json:"worker"`
	TaskID int    `json:"task_id"`
	Status string `json:"status"`
	Note   string `json:"note,omitempty"`
}

// Send gives a task to an idle worker.
func (s *Service) Send(ctx context.Context, id, prompt string) (SendResult, error) {
	if strings.TrimSpace(prompt) == "" {
		return SendResult{}, errf(CodeInvalidArgs, "", "пустой prompt")
	}
	w, err := s.worker(id)
	if err != nil {
		return SendResult{}, err
	}
	t, err := s.api.Get(ctx, w.Terminal)
	if err != nil {
		return SendResult{}, fromHC(err, id)
	}
	switch statusOf(t) {
	case StatusDead:
		return SendResult{}, errf(CodeWorkerDead, "Запустите воркер заново через start_worker.", "терминал воркера %q завершён", id)
	case StatusBlocked:
		return SendResult{}, &Error{Code: CodeWorkerBlocked, Message: "воркер ждёт ответа на вопрос",
			Hint: "Ответьте через respond.", Screen: s.screen(ctx, w.Terminal, 0)}
	case StatusWorking:
		return SendResult{}, errf(CodeWorkerBusy, "Дождитесь окончания текущей задачи через wait.", "воркер %q занят", id)
	case StatusStarting:
		return SendResult{}, errf(CodeWorkerBusy, "Повторите через несколько секунд.", "воркер %q ещё не готов", id)
	}
	res, err := s.api.Send(ctx, w.Terminal, prompt, callerID(id), false)
	if err != nil {
		return SendResult{}, fromHC(err, id)
	}
	task := registry.Task{ID: len(w.Tasks) + 1, Prompt: prompt, BaseTurn: res.Turn, SentAt: time.Now().UTC()}
	if err := s.store.Update(func(m map[string]registry.Worker) error {
		cur, ok := m[id]
		if !ok {
			return fmt.Errorf("%w: %q", registry.ErrNotFound, id)
		}
		task.ID = len(cur.Tasks) + 1
		cur.Tasks = append(cur.Tasks, task)
		m[id] = cur
		return nil
	}); err != nil {
		return SendResult{}, err
	}
	out := SendResult{Worker: id, TaskID: task.ID, Status: StatusWorking}
	if res.Started != nil && !*res.Started {
		out.Note = "Задача отправлена, но воркер пока не начал работу; wait покажет, что происходит."
	}
	return out, nil
}

// WaitResult is wait's answer.
type WaitResult struct {
	Worker   string `json:"worker"`
	TaskID   int    `json:"task_id,omitempty"`
	Status   string `json:"status"`
	Elapsed  string `json:"elapsed"`
	Question string `json:"question,omitempty"`
	Screen   string `json:"screen,omitempty"`
	Hint     string `json:"hint,omitempty"`
	// Result is the task's result when Status is done.
	Result *Result `json:"result,omitempty"`
}

// MaxWait bounds a single wait call: MCP clients time out long tool calls,
// so the orchestrator waits in short calls and repeats.
const MaxWait = 50 * time.Second

// Wait blocks on the core's own wait (event-driven, no polling here) until
// the worker's current task ends, it blocks, or timeout passes.
func (s *Service) Wait(ctx context.Context, id string, timeout time.Duration, maxChars int) (WaitResult, error) {
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	if timeout > MaxWait {
		timeout = MaxWait
	}
	w, err := s.worker(id)
	if err != nil {
		return WaitResult{}, err
	}
	start := time.Now()
	wr, err := s.api.Wait(ctx, w.Terminal, callerID(id), timeout)
	if err != nil {
		return WaitResult{}, fromHC(err, id)
	}
	out := WaitResult{Worker: id, Elapsed: time.Since(start).Round(100 * time.Millisecond).String()}
	if task, ok := w.LastTask(); ok {
		out.TaskID = task.ID
	}
	t, gerr := s.api.Get(ctx, w.Terminal)
	if gerr != nil && errors.Is(gerr, hc.ErrUnavailable) {
		return WaitResult{}, fromHC(gerr, id)
	}
	st := statusOf(t)
	if gerr != nil || wr.Reason == "exit" {
		st = StatusDead
	}
	switch {
	case st == StatusDead:
		out.Status = StatusDead
		out.Hint = "Сессия завершилась. Результат последней задачи можно прочитать через get_result; для новых задач — start_worker."
	case st == StatusBlocked:
		out.Status = StatusBlocked
		out.Question = strings.TrimSpace(strings.Join(nonEmpty(t.Status.Kind, t.Status.Msg), ": "))
		out.Screen = tail(s.screen(ctx, w.Terminal, 0), 30)
		out.Hint = "Ответьте через respond: answer = yes, no, номер варианта или текст."
	case st == StatusError:
		out.Status = StatusError
		out.Screen = tail(s.screen(ctx, w.Terminal, 0), 30)
	case !wr.Ended || st == StatusWorking:
		out.Status = StatusTimeout
		out.Hint = "Задача ещё выполняется: вызовите wait снова."
	case wr.Reason == "not_started":
		out.Status = StatusIdle
		out.Screen = tail(s.screen(ctx, w.Terminal, 0), 20)
		out.Hint = "Воркер не начал задачу: посмотрите экран; при необходимости отправьте её снова."
	default:
		out.Status = StatusDone
		if out.TaskID > 0 {
			if r, rerr := s.settledResult(ctx, id, out.TaskID, maxChars); rerr == nil {
				out.Result = &r
				if !r.Finished {
					out.Hint = "Транскрипт ещё дописывается: если ответ неполный, вызовите get_result."
				}
			} else {
				out.Hint = "Результат не прочитан: " + rerr.Error()
			}
		}
	}
	return out, nil
}

// settleTime bounds how long wait gives Claude Code to flush the end of a
// turn to the transcript after the core has already reported "done".
var settleTime = 5 * time.Second

// settledResult reads the result, re-reading the local transcript briefly
// until the turn's closing record is there.
func (s *Service) settledResult(ctx context.Context, id string, taskID, maxChars int) (Result, error) {
	deadline := time.Now().Add(settleTime)
	for {
		r, err := s.Result(ctx, id, taskID, maxChars)
		if (err == nil && r.Finished) || time.Now().After(deadline) {
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, err
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// Result is a task's result, read from the transcript.
type Result struct {
	TaskID         int            `json:"task_id"`
	Answer         string         `json:"answer"`
	Truncated      bool           `json:"truncated,omitempty"`
	Finished       bool           `json:"finished"`
	CodeModeUsed   bool           `json:"code_mode_used"`
	ReplCalls      int            `json:"repl_calls"`
	ToolCalls      int            `json:"tool_calls"`
	Tools          map[string]int `json:"tools,omitempty"`
	OutputTokens   int64          `json:"output_tokens"`
	DurationMs     int64          `json:"duration_ms,omitempty"`
	TranscriptPath string         `json:"transcript_path"`
}

// Result reads task taskID (0 = the last) of a worker from its transcript.
func (s *Service) Result(_ context.Context, id string, taskID, maxChars int) (Result, error) {
	if maxChars <= 0 {
		maxChars = 8000
	}
	w, err := s.worker(id)
	if err != nil {
		return Result{}, err
	}
	var task registry.Task
	occurrence := 0
	if len(w.Tasks) > 0 {
		if taskID <= 0 {
			taskID = w.Tasks[len(w.Tasks)-1].ID
		}
		found := false
		for _, t := range w.Tasks {
			if transcriptNormalize(t.Prompt) == transcriptNormalize(taskPrompt(w.Tasks, taskID)) {
				occurrence++
			}
			if t.ID == taskID {
				task, found = t, true
				break
			}
		}
		if !found {
			return Result{}, errf(CodeTaskNotFound, "", "у воркера %q нет задачи %d", id, taskID)
		}
	}
	path, err := transcript.Path(s.cfg.ClaudeDir, w.ProjectDir, w.SessionID)
	if err != nil {
		return Result{}, errf(CodeTranscriptNotFound, "Сессия ещё не записала транскрипт; повторите позже.", "%v", err)
	}
	turns, err := transcript.ParseFile(path)
	if err != nil {
		return Result{}, err
	}
	turn, ok := transcript.FindTurn(turns, task.Prompt, occurrence)
	if !ok {
		return Result{}, errf(CodeTaskNotFound, "Задача ещё не попала в транскрипт; повторите через wait.",
			"задача %d не найдена в транскрипте", taskID)
	}
	ans, cut := truncate(turn.Answer, maxChars)
	return Result{
		TaskID: task.ID, Answer: ans, Truncated: cut, Finished: turn.Finished,
		CodeModeUsed: turn.ReplCalls() > 0, ReplCalls: turn.ReplCalls(), ToolCalls: turn.TotalToolCalls(),
		Tools: turn.ToolCalls, OutputTokens: turn.Usage.OutputTokens, DurationMs: turn.DurationMs,
		TranscriptPath: path,
	}, nil
}

// RespondResult is respond's answer.
type RespondResult struct {
	Worker string `json:"worker"`
	Sent   string `json:"sent"`
	Status string `json:"status"`
}

// Respond answers a blocked worker's question or permission prompt.
// answer: "yes" (first option), "no" (Esc), a digit (that option), or text.
func (s *Service) Respond(ctx context.Context, id, answer string, keys []string) (RespondResult, error) {
	w, err := s.worker(id)
	if err != nil {
		return RespondResult{}, err
	}
	t, err := s.api.Get(ctx, w.Terminal)
	if err != nil {
		return RespondResult{}, fromHC(err, id)
	}
	st := statusOf(t)
	if st == StatusDead {
		return RespondResult{}, errf(CodeWorkerDead, "", "терминал воркера %q завершён", id)
	}
	if len(keys) == 0 && st != StatusBlocked {
		return RespondResult{}, errf(CodeWorkerNotBlocked, "Для новой задачи используйте send_task.",
			"воркер %q не ждёт ответа (статус %s)", id, st)
	}
	var sent string
	a := strings.TrimSpace(strings.ToLower(answer))
	switch {
	case len(keys) > 0:
		sent = "keys: " + strings.Join(keys, " ")
		err = s.api.Keys(ctx, w.Terminal, keys)
	case a == "yes" || a == "y" || a == "да":
		sent = "1"
		err = s.api.Keys(ctx, w.Terminal, []string{"1"})
	case a == "no" || a == "n" || a == "нет":
		sent = "esc"
		err = s.api.Keys(ctx, w.Terminal, []string{"esc"})
	case len(a) == 1 && a[0] >= '1' && a[0] <= '9':
		sent = a
		err = s.api.Keys(ctx, w.Terminal, []string{a})
	case a == "":
		return RespondResult{}, errf(CodeInvalidArgs, "", "нужен answer или keys")
	default:
		sent = "text"
		_, err = s.api.Send(ctx, w.Terminal, answer, callerID(id), true)
	}
	if err != nil {
		return RespondResult{}, fromHC(err, id)
	}
	t, err = s.api.Get(ctx, w.Terminal)
	if err != nil {
		return RespondResult{}, fromHC(err, id)
	}
	return RespondResult{Worker: id, Sent: sent, Status: statusOf(t)}, nil
}

// StopResult is stop_worker's answer.
type StopResult struct {
	Worker    string `json:"worker"`
	Stopped   bool   `json:"stopped"`
	SessionID string `json:"session_id"`
	Resume    string `json:"resume"`
}

// Stop ends a worker's terminal and forgets its handle. The conversation
// stays on disk and can be resumed by hand.
func (s *Service) Stop(ctx context.Context, id string) (StopResult, error) {
	w, err := s.worker(id)
	if err != nil {
		return StopResult{}, err
	}
	if err := s.api.Kill(ctx, w.Terminal); err != nil {
		if errors.Is(err, hc.ErrUnavailable) {
			return StopResult{}, fromHC(err, id)
		}
		// already finished or gone: fine
	}
	_ = s.api.Remove(ctx, w.Terminal)
	if err := s.forget(id); err != nil {
		return StopResult{}, err
	}
	return StopResult{
		Worker: id, Stopped: true, SessionID: w.SessionID,
		Resume: fmt.Sprintf("cd %q && claude --resume %s", w.ProjectDir, w.SessionID),
	}, nil
}

// --- helpers

func (s *Service) worker(id string) (registry.Worker, error) {
	w, err := s.store.Get(id)
	if errors.Is(err, registry.ErrNotFound) {
		return w, errf(CodeWorkerNotFound, "Список воркеров — list_workers; новый — start_worker.", "нет воркера %q", id)
	}
	return w, err
}

func (s *Service) save(w registry.Worker) error {
	return s.store.Update(func(m map[string]registry.Worker) error {
		if cur, ok := m[w.ID]; ok && cur.SessionID == w.SessionID {
			w.Tasks = cur.Tasks
		}
		m[w.ID] = w
		return nil
	})
}

func (s *Service) forget(id string) error {
	return s.store.Update(func(m map[string]registry.Worker) error {
		delete(m, id)
		return nil
	})
}

func (s *Service) screen(ctx context.Context, terminal string, lines int) string {
	r, err := s.api.Read(ctx, terminal, lines)
	if err != nil {
		return ""
	}
	return r.Text
}

func resolveDir(dir string) (string, error) {
	if dir == "" || !filepath.IsAbs(dir) {
		return "", errf(CodeInvalidArgs, "Укажите абсолютный путь к папке проекта.", "project_dir должен быть абсолютным путём: %q", dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errf(CodeInvalidArgs, "", "папка проекта недоступна: %v", err)
	}
	st, err := os.Stat(real)
	if err != nil || !st.IsDir() {
		return "", errf(CodeInvalidArgs, "", "%q не папка", dir)
	}
	return real, nil
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

func nonEmpty(a ...string) []string {
	var out []string
	for _, s := range a {
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func lineWith(text, mark string) string {
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, mark) {
			return strings.TrimSpace(l)
		}
	}
	return ""
}

// tail keeps the last n non-empty lines.
func tail(text string, n int) string {
	var lines []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(squeezeRules(l), " ")
		if strings.TrimSpace(l) != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// squeezeRules drops the long box-drawing rules Claude Code draws across the
// screen: they cost the orchestrator tokens and carry nothing. A line that is
// only a rule becomes empty; a rule inside a line shrinks to "──".
func squeezeRules(l string) string {
	var b strings.Builder
	run := 0
	for _, r := range l {
		if r >= 0x2500 && r <= 0x257F {
			run++
			if run <= 2 {
				b.WriteRune('─')
			}
			continue
		}
		run = 0
		b.WriteRune(r)
	}
	out := b.String()
	if strings.Trim(out, "─ ") == "" {
		return ""
	}
	return out
}

func truncate(s string, n int) (string, bool) {
	r := []rune(s)
	if len(r) <= n {
		return s, false
	}
	return string(r[:n]) + "\n…[обрезано]", true
}

func taskPrompt(tasks []registry.Task, id int) string {
	for _, t := range tasks {
		if t.ID == id {
			return t.Prompt
		}
	}
	return ""
}

func transcriptNormalize(s string) string { return strings.Join(strings.Fields(s), " ") }
