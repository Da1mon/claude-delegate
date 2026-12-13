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
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/transcript"
)

// Config holds the service's settings.
type Config struct {
	ClaudeDir       string        // ~/.claude
	ClaudeBin       string        // absolute path to claude when it can be found
	Model           string        // default worker model
	PermissionMode  string        // default worker permission mode
	StartupTimeout  time.Duration // how long a session may take to become ready
	StartBudget     time.Duration // how long one start_worker call waits before answering "starting"
	TrustFolder     bool          // answer the folder-trust dialog for the given project dir
	RequireCodeMode bool          // stop and fail when Code Mode does not come up
	AllowedRoots    []string      // when set, project_dir must be inside one of these
	CodeMode        bool          // turn Code Mode on in workers (DELEGATE_CODE_MODE=0 turns it off, for benchmarks)
	AppendPrompt    string        // file passed to workers as --append-system-prompt-file (DELEGATE_WORKER_PROMPT_FILE)
}

// AllowedPermissionModes are the modes start_worker accepts. bypassPermissions
// and dontAsk are left out on purpose: a prompt injected into the orchestrator
// must not be able to start a worker that never asks.
var AllowedPermissionModes = []string{"auto", "acceptEdits", "default", "plan"}

func allowedMode(m string) bool {
	for _, a := range AllowedPermissionModes {
		if m == a {
			return true
		}
	}
	return false
}

// DefaultConfig returns the defaults, with overrides from the environment.
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	c := Config{
		ClaudeDir:       filepath.Join(home, ".claude"),
		ClaudeBin:       FindClaude(home),
		Model:           "claude-opus-5-5",
		PermissionMode:  "auto",
		StartupTimeout:  90 * time.Second,
		TrustFolder:     true,
		RequireCodeMode: true,
		CodeMode:        true,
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
	if v := strings.ToLower(os.Getenv("DELEGATE_TRUST_FOLDER")); v == "0" || v == "false" || v == "no" {
		c.TrustFolder = false
	}
	for _, r := range filepath.SplitList(os.Getenv("DELEGATE_ALLOWED_ROOTS")) {
		if r = strings.TrimSpace(r); r != "" {
			if real, err := filepath.EvalSymlinks(r); err == nil {
				r = real
			}
			c.AllowedRoots = append(c.AllowedRoots, filepath.Clean(r))
		}
	}
	if v := os.Getenv("DELEGATE_CODE_MODE"); v == "0" || v == "false" || v == "off" {
		c.CodeMode = false
		c.RequireCodeMode = false
	}
	c.AppendPrompt = os.Getenv("DELEGATE_WORKER_PROMPT_FILE")
	return c
}

// FindClaude returns the absolute path of claude: from PATH, else the native
// installer's ~/.local/bin. Herdr Core spawns workers with its own environment,
// and a core started by launchd has a PATH without ~/.local/bin, so a bare
// "claude" fails there with "No such file or directory". Falls back to "claude".
func FindClaude(home string) string {
	if p, err := exec.LookPath("claude"); err == nil {
		if abs, err := filepath.Abs(p); err == nil {
			return abs
		}
		return p
	}
	exe := "claude"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	var dirs []string
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "bin"), filepath.Join(home, ".claude", "local"),
			filepath.Join(home, ".npm-global", "bin"), filepath.Join(home, ".bun", "bin"))
	}
	if runtime.GOOS != "windows" {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
	}
	for _, d := range dirs {
		p := filepath.Join(d, exe)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	// Last: the user's login shell knows their PATH (nvm, asdf, custom dirs).
	if sh := os.Getenv("SHELL"); sh != "" && runtime.GOOS != "windows" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, sh, "-lc", "command -v claude").Output() //nolint:gosec // the user's own login shell
		if p := strings.TrimSpace(string(out)); err == nil && filepath.IsAbs(p) {
			return p
		}
	}
	return "claude"
}

// Service implements the tools.
type Service struct {
	api   hc.API
	store *registry.Store
	cfg   Config
	// pause is the short pause between screen checks during startup only.
	pause time.Duration

	mu       sync.Mutex
	starting map[string]startup // by session id
}

// New returns a service.
func New(api hc.API, store *registry.Store, cfg Config) *Service {
	if cfg.StartBudget <= 0 {
		cfg.StartBudget = 40 * time.Second
	}
	return &Service{api: api, store: store, cfg: cfg, pause: 700 * time.Millisecond, starting: map[string]startup{}}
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
		return WorkerInfo{}, errf(CodeInvalidArgs, "Use a-z, 0-9, - and _.", "invalid worker name %q", name)
	}
	if !s.dirAllowed(dir) {
		return WorkerInfo{}, errf(CodeInvalidArgs,
			"DELEGATE_ALLOWED_ROOTS limits workers to: "+strings.Join(s.cfg.AllowedRoots, ", ")+". Ask the user.",
			"%s is outside the allowed folders", dir)
	}
	model := firstNonEmpty(p.Model, s.cfg.Model)
	mode := firstNonEmpty(p.PermissionMode, s.cfg.PermissionMode)
	if !allowedMode(mode) {
		return WorkerInfo{}, errf(CodeInvalidArgs, "Use one of: "+strings.Join(AllowedPermissionModes, ", ")+".",
			"permission_mode %q is not allowed", mode)
	}

	// An old handle with the same id: refuse if alive, forget if dead.
	if old, err := s.store.Get(id); err == nil {
		if t, gerr := s.api.Get(ctx, old.Terminal); gerr == nil && t.State == "live" {
			return WorkerInfo{}, errf(CodeWorkerExists,
				"Use this worker (send_task), stop it (stop_worker), or pick another name.",
				"worker %q is already running in %s", id, old.ProjectDir)
		} else if errors.Is(gerr, hc.ErrUnavailable) {
			return WorkerInfo{}, fromHC(gerr, id)
		}
		_ = s.api.Remove(ctx, old.Terminal)
	}

	settings, err := WorkerSettingsJSON(s.cfg.CodeMode)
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
	if s.cfg.AppendPrompt != "" {
		argv = append(argv, "--append-system-prompt-file", s.cfg.AppendPrompt)
	}
	codeModeEnv := "1"
	if !s.cfg.CodeMode {
		codeModeEnv = "0"
	}
	t, err := s.api.Run(ctx, hc.RunParams{
		Argv:   argv,
		Cwd:    dir,
		Name:   terminalName(id),
		Env:    map[string]string{"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE": codeModeEnv},
		Labels: map[string]string{"delegate": "worker", "delegate-worker": id},
		// No Keep: Herdr would bring a lost terminal back with a resume
		// command that has neither --settings nor --permission-mode, or as a
		// plain shell. A lost worker is reported dead instead.
		Keep:     false,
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

	codeMode, status, err := s.awaitReady(ctx, w, s.cfg.StartBudget)
	if errors.Is(err, errStillStarting) {
		wi := info(w, StatusStarting)
		wi.Note = "Still starting: call wait until it reports idle, then send_task."
		return wi, nil
	}
	if err != nil {
		return WorkerInfo{}, err
	}
	return s.finishStart(ctx, w, codeMode, status)
}

// finishStart records how startup ended and enforces Code Mode.
func (s *Service) finishStart(ctx context.Context, w registry.Worker, codeMode, status string) (WorkerInfo, error) {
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
			Message: "Code Mode did not turn on: " + codeMode,
			Hint: "Check the model (a full id such as claude-opus-5-5), the Claude Code version (>= 2.1.323) and " +
				"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE=1 in ~/.claude/settings.json (run `delegate doctor`).",
			Screen: screen,
		}
	}
	wi := info(w, status)
	if codeMode != "on" {
		wi.Note = "Code Mode is off: the worker uses ordinary tools."
	}
	return wi, nil
}

// errStillStarting means the session is not ready yet, but its startup
// time is not over: the caller reports "starting" and wait finishes it.
var errStillStarting = errors.New("still starting")

// startup is what awaitReady has already done for a worker, kept between
// calls (start_worker, then wait).
type startup struct {
	codeMode                       string
	answeredTrust, answeredConsent bool
}

// awaitReady answers the startup dialogs and reads the Code Mode line.
// It gives up after budget with errStillStarting, and after the worker's
// whole startup time with startup_stuck.
func (s *Service) awaitReady(ctx context.Context, w registry.Worker, budget time.Duration) (codeMode, status string, err error) {
	deadline := w.CreatedAt.Add(s.cfg.StartupTimeout)
	stop := time.Now().Add(budget)
	st0 := s.startupState(w)
	codeMode = st0.codeMode
	answeredTrust, answeredConsent := st0.answeredTrust, st0.answeredConsent
	defer func() {
		s.mu.Lock()
		s.starting[w.SessionID] = startup{codeMode, answeredTrust, answeredConsent}
		s.mu.Unlock()
	}()
	for {
		t, err := s.api.Get(ctx, w.Terminal)
		if err != nil {
			return "", "", fromHC(err, w.ID)
		}
		st := statusOf(t)
		if st == StatusDead {
			return "", "", &Error{Code: CodeWorkerDead, Message: "claude exited during startup",
				Hint: "Check that `claude` starts in this folder by hand.", Screen: s.screen(ctx, w.Terminal, 40)}
		}
		screen := s.screen(ctx, w.Terminal, 0)
		switch {
		case strings.Contains(screen, markTrust) && !answeredTrust:
			if !s.cfg.TrustFolder {
				return "", "", &Error{Code: CodeStartupStuck, Message: "Claude Code asks whether to trust the folder",
					Hint: "Ask the user. To trust it: respond with keys [\"down\",\"enter\"], then call wait; " +
						"otherwise stop_worker.", Screen: screen}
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
			codeMode = "off: it turns on only after the session restarts"
		}
		if st == StatusIdle || st == StatusDone {
			if codeMode == "unknown" {
				codeMode = "off"
			}
			return codeMode, StatusIdle, nil
		}
		if st == StatusBlocked {
			return "", "", &Error{Code: CodeStartupStuck, Message: "Claude Code is waiting for an answer during startup",
				Hint: "Answer with respond (the worker is registered) or stop it.", Screen: screen}
		}
		if time.Now().After(deadline) {
			return "", "", &Error{Code: CodeStartupStuck, Message: "the session did not become ready in time",
				Hint: "Read the screen and answer with respond, or stop_worker.", Screen: screen}
		}
		if time.Now().After(stop) {
			return codeMode, StatusStarting, errStillStarting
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
		return SendResult{}, errf(CodeInvalidArgs, "", "empty prompt")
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
		return SendResult{}, errf(CodeWorkerDead, "Start the worker again with start_worker.", "worker %q's terminal has exited", id)
	case StatusBlocked:
		return SendResult{}, &Error{Code: CodeWorkerBlocked, Message: "the worker is waiting for an answer",
			Hint: "Show the user the question, then answer with respond.", Screen: s.screen(ctx, w.Terminal, 0)}
	case StatusWorking:
		return SendResult{}, errf(CodeWorkerBusy, "Wait for the current task with wait; do not resend it.", "worker %q is busy", id)
	case StatusStarting:
		return SendResult{}, errf(CodeWorkerBusy, "Call wait until the worker is idle.", "worker %q is not ready yet", id)
	}
	if w.CodeMode == "unknown" {
		return SendResult{}, errf(CodeWorkerBusy, "Still starting: call wait until it reports idle.", "worker %q is not ready yet", id)
	}
	prompt = safePrompt(prompt)
	turnIndex := s.turnCount(w)
	res, err := s.api.Send(ctx, w.Terminal, prompt, callerID(id), false)
	if err != nil {
		return SendResult{}, fromHC(err, id)
	}
	task := registry.Task{ID: len(w.Tasks) + 1, Prompt: prompt, TurnIndex: turnIndex, SentAt: time.Now().UTC()}
	if err := s.store.Update(func(m map[string]registry.Worker) error {
		cur, ok := m[id]
		if !ok {
			return fmt.Errorf("%w: %q", registry.ErrNotFound, id)
		}
		task.ID = 1
		if n := len(cur.Tasks); n > 0 {
			task.ID = cur.Tasks[n-1].ID + 1
		}
		cur.Tasks = append(cur.Tasks, task)
		if len(cur.Tasks) > maxTasks { // keep the registry small: old prompts are not needed
			cur.Tasks = cur.Tasks[len(cur.Tasks)-maxTasks:]
		}
		m[id] = cur
		return nil
	}); err != nil {
		return SendResult{}, err
	}
	out := SendResult{Worker: id, TaskID: task.ID, Status: StatusWorking}
	if res.Started != nil && !*res.Started {
		out.Note = "The task was sent but the worker has not started yet; wait shows what happens."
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
	if w.CodeMode == "unknown" { // start_worker answered "starting": finish the startup here
		codeMode, status, err := s.awaitReady(ctx, w, timeout)
		out := WaitResult{Worker: id, Elapsed: time.Since(start).Round(100 * time.Millisecond).String()}
		if errors.Is(err, errStillStarting) {
			out.Status, out.Hint = StatusTimeout, "Still starting: call wait again."
			return out, nil
		}
		if err != nil {
			return WaitResult{}, err
		}
		if _, err := s.finishStart(ctx, w, codeMode, status); err != nil {
			return WaitResult{}, err
		}
		out.Status, out.Hint = StatusIdle, "Ready: send_task."
		return out, nil
	}
	if _, ok := w.LastTask(); !ok { // nothing to wait for
		t, err := s.api.Get(ctx, w.Terminal)
		if err != nil {
			return WaitResult{}, fromHC(err, id)
		}
		if st := statusOf(t); st == StatusIdle || st == StatusDone {
			return WaitResult{Worker: id, Status: StatusIdle, Elapsed: "0s", Hint: "No task was sent yet: send_task."}, nil
		}
	}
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
		out.Hint = "The session ended. get_result reads the last task's result; start_worker for new tasks."
	case st == StatusBlocked:
		out.Status = StatusBlocked
		out.Question = strings.TrimSpace(strings.Join(nonEmpty(t.Status.Kind, t.Status.Msg), ": "))
		out.Screen = tail(s.screen(ctx, w.Terminal, 0), 30)
		out.Hint = "The worker asks for permission or input. You may approve an action confined to the project folder; for anything irreversible or outside it (push, reset --hard, clean, sudo, deletes outside the folder) ask the user, then call respond (yes, no, an option number or text)."
	case st == StatusError:
		out.Status = StatusError
		out.Screen = tail(s.screen(ctx, w.Terminal, 0), 30)
	case !wr.Ended || st == StatusWorking:
		out.Status = StatusTimeout
		out.Hint = "Still working: call wait again. Do not resend the task."
	case wr.Reason == "not_started":
		out.Status = StatusIdle
		out.Screen = tail(s.screen(ctx, w.Terminal, 0), 20)
		out.Hint = "The worker did not start the task: read the screen; send it again if needed."
	default:
		out.Status = StatusDone
		if out.TaskID > 0 {
			if r, rerr := s.settledResult(ctx, id, out.TaskID, maxChars); rerr == nil {
				out.Result = &r
				if !r.Finished {
					out.Hint = "The transcript is still being written: if the answer looks incomplete, call get_result."
				}
			} else {
				out.Hint = "Could not read the result: " + rerr.Error()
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
	InputTokens    int64          `json:"input_tokens"`
	CacheCreation  int64          `json:"cache_creation_input_tokens"`
	CacheRead      int64          `json:"cache_read_input_tokens"`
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
			return Result{}, errf(CodeTaskNotFound, "", "worker %q has no task %d", id, taskID)
		}
	}
	path, err := transcript.Path(s.cfg.ClaudeDir, w.ProjectDir, w.SessionID)
	if err != nil {
		return Result{}, errf(CodeTranscriptNotFound, "The session has not written its transcript yet; try again later.", "%v", err)
	}
	turns, err := transcript.ParseFile(path)
	if err != nil {
		return Result{}, err
	}
	turn, ok := findTaskTurn(turns, w.Tasks, task, occurrence)
	if !ok {
		return Result{}, errf(CodeTaskNotFound, "The task is not in the transcript yet; call wait first.",
			"task %d is not in the transcript", taskID)
	}
	ans, cut := truncate(turn.Answer, maxChars)
	return Result{
		TaskID: task.ID, Answer: ans, Truncated: cut, Finished: turn.Finished,
		CodeModeUsed: turn.ReplCalls() > 0, ReplCalls: turn.ReplCalls(), ToolCalls: turn.TotalToolCalls(),
		Tools: turn.ToolCalls, OutputTokens: turn.Usage.OutputTokens,
		InputTokens: turn.Usage.InputTokens, CacheCreation: turn.Usage.CacheCreationInputTokens, CacheRead: turn.Usage.CacheReadInputTokens, DurationMs: turn.DurationMs,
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
		return RespondResult{}, errf(CodeWorkerDead, "", "worker %q's terminal has exited", id)
	}
	// During startup (code mode still unknown) a dialog may not report a
	// status, e.g. the folder-trust question with DELEGATE_TRUST_FOLDER=0:
	// keys are allowed then too.
	starting := w.CodeMode == "unknown" && len(keys) > 0
	if st != StatusBlocked && !starting {
		return RespondResult{}, errf(CodeWorkerNotBlocked, "Use send_task for a new task.",
			"worker %q is not waiting for an answer (status %s)", id, st)
	}
	for _, k := range keys {
		if !allowedKey(k) {
			return RespondResult{}, errf(CodeInvalidArgs, "Allowed keys: "+strings.Join(respondKeys, ", ")+".",
				"key %q is not allowed", k)
		}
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
		return RespondResult{}, errf(CodeInvalidArgs, "", "answer or keys is required")
	case t.Status.Kind == "permission":
		// A permission dialog is a menu, not a text field: typed text could
		// pick an option such as "don't ask again".
		return RespondResult{}, errf(CodeInvalidArgs, "Answer a permission prompt with yes, no or an option number.",
			"free text cannot answer a permission prompt")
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

// respondKeys are the keys respond may press: enough to move through a
// dialog, nothing that interrupts the session or changes its mode.
var respondKeys = []string{"enter", "esc", "up", "down", "left", "right", "tab", "space",
	"1", "2", "3", "4", "5", "6", "7", "8", "9", "y", "n"}

func allowedKey(k string) bool {
	for _, a := range respondKeys {
		if k == a {
			return true
		}
	}
	return false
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

func (s *Service) startupState(w registry.Worker) startup {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.starting[w.SessionID]; ok {
		return st
	}
	return startup{codeMode: "unknown"}
}

func (s *Service) worker(id string) (registry.Worker, error) {
	w, err := s.store.Get(id)
	if errors.Is(err, registry.ErrNotFound) {
		return w, errf(CodeWorkerNotFound, "list_workers lists workers; start_worker starts one.", "no worker %q", id)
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
		return "", errf(CodeInvalidArgs, "Give an absolute path to the project folder; ask the user if unsure.", "project_dir must be an absolute path: %q", dir)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", errf(CodeInvalidArgs, "", "project folder is not accessible: %v", err)
	}
	st, err := os.Stat(real)
	if err != nil || !st.IsDir() {
		return "", errf(CodeInvalidArgs, "", "%q is not a folder", dir)
	}
	return real, nil
}

func (s *Service) dirAllowed(dir string) bool {
	if len(s.cfg.AllowedRoots) == 0 {
		return true
	}
	for _, r := range s.cfg.AllowedRoots {
		if rel, err := filepath.Rel(r, dir); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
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
	return string(r[:n]) + "\n…[truncated]", true
}

// maxTasks is how many tasks the registry keeps per worker.
const maxTasks = 50

// safePrompt keeps Claude Code from reading a prompt as a slash command
// (/), a shell command (!) or a memory note (#): those start no turn, and !
// would run outside the permission rules.
func safePrompt(p string) string {
	t := strings.TrimSpace(p)
	if t != "" && strings.ContainsRune("/!#", rune(t[0])) {
		return "Task: " + t
	}
	return p
}

// turnCount is how many turns the worker's transcript has now (0 when it has
// none yet).
func (s *Service) turnCount(w registry.Worker) int {
	path, err := transcript.Path(s.cfg.ClaudeDir, w.ProjectDir, w.SessionID)
	if err != nil {
		return 0
	}
	turns, err := transcript.ParseFile(path)
	if err != nil {
		return 0
	}
	return len(turns)
}

// findTaskTurn finds the task's turn: the first matching prompt at or after
// the position recorded at send time, else by occurrence. Turns that follow
// an unfinished turn and match no task prompt are free-text answers given
// with respond, and are merged into it.
func findTaskTurn(turns []transcript.Turn, tasks []registry.Task, task registry.Task, occurrence int) (transcript.Turn, bool) {
	i := -1
	if task.Prompt != "" {
		i = transcript.FindTurnFrom(turns, task.Prompt, task.TurnIndex)
	}
	if i < 0 { // older registries: the n-th occurrence of the prompt
		seen := 0
		for j := range turns {
			if task.Prompt == "" || transcript.Normalize(turns[j].Prompt) == transcript.Normalize(task.Prompt) {
				seen++
				i = j
				if seen == occurrence {
					break
				}
			}
		}
		if i < 0 || (occurrence > 0 && seen != occurrence) {
			return transcript.Turn{}, false
		}
	}
	turn := turns[i]
	for j := i + 1; j < len(turns) && !turn.Finished && !isTaskPrompt(tasks, turns[j].Prompt); j++ {
		turn = turn.Merge(turns[j])
	}
	return turn, true
}

func isTaskPrompt(tasks []registry.Task, prompt string) bool {
	for _, t := range tasks {
		if transcript.Normalize(t.Prompt) == transcript.Normalize(prompt) {
			return true
		}
	}
	return false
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
