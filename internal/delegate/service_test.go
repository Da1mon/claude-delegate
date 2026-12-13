package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/transcript"
)

// fakeAPI imitates Herdr Core with a scripted Claude Code session.
type fakeAPI struct {
	mu        sync.Mutex
	term      hc.Terminal
	screens   []string // shown in order on each read; the last one sticks
	reads     int
	keys      [][]string
	sent      []string
	runParams hc.RunParams
	unavail   bool
	// onKeys changes the session when keys are pressed (dialogs).
	onKeys func(f *fakeAPI, keys []string)
	// wait is what Wait returns; nil means "ended with the current status".
	wait *hc.WaitResult
	// onSend changes the session after a send (the task runs).
	onSend func(f *fakeAPI)
	killed bool
}

func (f *fakeAPI) err() error {
	if f.unavail {
		return hc.ErrUnavailable
	}
	return nil
}

func (f *fakeAPI) Run(_ context.Context, p hc.RunParams) (hc.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return hc.Terminal{}, err
	}
	f.runParams = p
	f.term.Address, f.term.Name, f.term.Cwd = "t9", p.Name, p.Cwd
	if f.term.State == "" {
		f.term.State = "live"
	}
	return f.term, nil
}

func (f *fakeAPI) Get(_ context.Context, terminal string) (hc.Terminal, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return hc.Terminal{}, err
	}
	if terminal != f.term.Address || f.term.Address == "" {
		return hc.Terminal{}, &hc.Error{Message: "not_found", Kind: "not_found"}
	}
	return f.term, nil
}

func (f *fakeAPI) List(context.Context) ([]hc.Terminal, error) { return []hc.Terminal{f.term}, nil }

func (f *fakeAPI) Send(_ context.Context, _, text, _ string, force bool) (hc.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.term.Status.State == "blocked" && !force {
		return hc.SendResult{}, &hc.Error{Message: "blocked", Kind: "blocked"}
	}
	f.sent = append(f.sent, text)
	started := true
	r := hc.SendResult{Started: &started, Status: f.term.Status, Turn: f.term.Turn}
	if f.onSend != nil {
		f.onSend(f)
	}
	return r, nil
}

func (f *fakeAPI) Wait(_ context.Context, _, _ string, _ time.Duration) (hc.WaitResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.err(); err != nil {
		return hc.WaitResult{}, err
	}
	if f.wait != nil {
		return *f.wait, nil
	}
	return hc.WaitResult{Ended: true, Reason: "status", Status: f.term.Status, Turn: f.term.Turn}, nil
}

func (f *fakeAPI) Keys(_ context.Context, _ string, keys []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, keys)
	if f.onKeys != nil {
		f.onKeys(f, keys)
	}
	return nil
}

func (f *fakeAPI) Read(context.Context, string, int) (hc.ReadResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.screens) == 0 {
		return hc.ReadResult{}, nil
	}
	i := f.reads
	if i >= len(f.screens) {
		i = len(f.screens) - 1
	}
	f.reads++
	return hc.ReadResult{Text: f.screens[i], Complete: true}, nil
}

func (f *fakeAPI) Kill(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = true
	f.term.State = "finished"
	return nil
}

func (f *fakeAPI) Remove(context.Context, string) error { return nil }

const (
	trustScreen   = "Quick safety check\n ❯ No, exit\n   Yes, I trust this folder\n"
	consentScreen = "Code Mode (experimental)\n ❯ No, start without it\n   Yes, turn on Code Mode\n"
	readyScreen   = " ▐▛███▛█   Claude Code v2.1.346\n⚠ Code Mode (experimental) is on\n❯ \n"
	noCodeScreen  = "⚠ Code Mode (experimental) isn't available: it only works with Opus 5.5, Sonnet 5.5 and later models.\n❯ \n"
)

type env struct {
	svc    *Service
	api    *fakeAPI
	store  *registry.Store
	claude string
	proj   string
}

func newEnv(t *testing.T, api *fakeAPI) env {
	t.Helper()
	dir := t.TempDir()
	store, err := registry.Open(filepath.Join(dir, "state", "workers.json"))
	if err != nil {
		t.Fatal(err)
	}
	proj := filepath.Join(dir, "my-proj")
	if err := os.Mkdir(proj, 0o700); err != nil {
		t.Fatal(err)
	}
	proj, _ = filepath.EvalSymlinks(proj)
	cfg := DefaultConfig()
	cfg.ClaudeDir = filepath.Join(dir, "claude")
	cfg.StartupTimeout = 2 * time.Second
	cfg.StallGrace = 100 * time.Millisecond
	cfg.Self = "/opt/delegate/bin/delegate"
	svc := New(api, store, cfg)
	svc.pause = time.Millisecond
	svc.poll = 5 * time.Millisecond
	settleTime = 50 * time.Millisecond
	answerSettle = 20 * time.Millisecond
	answerTries = 1
	return env{svc: svc, api: api, store: store, claude: cfg.ClaudeDir, proj: proj}
}

// startupAPI walks through the trust dialog, the Code Mode consent and the
// ready screen, like a first run of Claude Code.
func startupAPI(final string) *fakeAPI {
	f := &fakeAPI{screens: []string{trustScreen}}
	f.onKeys = func(f *fakeAPI, _ []string) {
		f.reads = 0
		switch f.screens[0] {
		case trustScreen:
			f.screens = []string{consentScreen}
		case consentScreen:
			f.screens = []string{final}
			f.term.Status = hc.Status{App: "claude-code", State: "idle"}
		}
	}
	return f
}

func TestStartAnswersDialogs(t *testing.T) {
	e := newEnv(t, startupAPI(readyScreen))
	wi, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj})
	if err != nil {
		t.Fatal(err)
	}
	if wi.Worker != "my-proj" || wi.CodeMode != "on" || wi.Status != StatusIdle || wi.Model != "claude-opus-5-5" {
		t.Fatalf("worker = %+v", wi)
	}
	if len(e.api.keys) != 2 {
		t.Fatalf("keys = %v, want trust + consent", e.api.keys)
	}
	p := e.api.runParams
	if p.Name != "cd-my-proj" || p.Cwd != e.proj || p.Keep || !p.NoParent || p.Env["CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"] != "1" {
		t.Fatalf("run params = %+v", p)
	}
	argv := strings.Join(p.Argv, " ")
	for _, want := range []string{"--model claude-opus-5-5", "--permission-mode auto", "--session-id " + wi.SessionID, "--settings {"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q lacks %q", argv, want)
		}
	}
	w, err := e.store.Get("my-proj")
	if err != nil || w.CodeMode != "on" || w.Terminal != "t9" {
		t.Fatalf("stored = %+v, %v", w, err)
	}
	// A second start with the same name is refused while the first lives.
	if _, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj}); CodeOf(err) != CodeWorkerExists {
		t.Fatalf("err = %v", err)
	}
}

func TestStartCodeModeUnavailable(t *testing.T) {
	e := newEnv(t, startupAPI(noCodeScreen))
	_, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj, Model: "sonnet"})
	if CodeOf(err) != CodeCodeModeUnavailable {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(err.Error(), "only works with Opus 5.5") {
		t.Errorf("reason missing: %v", err)
	}
	if !e.api.killed {
		t.Error("the worker should be stopped")
	}
	if ws, _ := e.store.List(); len(ws) != 0 {
		t.Errorf("registry = %+v, want empty", ws)
	}
}

func TestStartWithoutRequire(t *testing.T) {
	e := newEnv(t, startupAPI(noCodeScreen))
	e.svc.cfg.RequireCodeMode = false
	wi, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj, Name: "Other Name!"})
	if err != nil {
		t.Fatal(err)
	}
	if wi.Worker != "other-name" || !strings.HasPrefix(wi.CodeMode, "unavailable") || wi.Note == "" {
		t.Fatalf("worker = %+v", wi)
	}
}

func TestStartStuckAndBadArgs(t *testing.T) {
	f := &fakeAPI{screens: []string{"Loading…"}}
	e := newEnv(t, f)
	e.svc.cfg.StartupTimeout = 30 * time.Millisecond
	_, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj})
	var de *Error
	if !errors.As(err, &de) || de.Code != CodeStartupStuck || de.Screen != "Loading…" {
		t.Fatalf("err = %v", err)
	}
	for _, dir := range []string{"", "relative/dir", filepath.Join(e.proj, "nope")} {
		if _, err := e.svc.Start(context.Background(), StartParams{ProjectDir: dir}); CodeOf(err) != CodeInvalidArgs {
			t.Errorf("dir %q: err = %v", dir, err)
		}
	}
	if _, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj, Name: "!!!"}); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("bad name: err = %v", err)
	}
}

func TestMuxUnavailable(t *testing.T) {
	e := newEnv(t, &fakeAPI{unavail: true})
	_, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj})
	var de *Error
	if !errors.As(err, &de) || de.Code != CodeMuxUnavailable || de.Hint == "" {
		t.Fatalf("err = %v", err)
	}
	seed(t, e, "w")
	if _, err := e.svc.List(context.Background()); CodeOf(err) != CodeMuxUnavailable {
		t.Fatalf("list err = %v", err)
	}
	if _, err := e.svc.Wait(context.Background(), "w", time.Second, 0); CodeOf(err) != CodeMuxUnavailable {
		t.Fatalf("wait err = %v", err)
	}
}

// seed registers a ready worker "id" backed by e.api's terminal t9.
func seed(t *testing.T, e env, id string) registry.Worker {
	t.Helper()
	w := registry.Worker{ID: id, Terminal: "t9", ProjectDir: e.proj, SessionID: "11111111-2222-4333-8444-555555555555",
		Model: "claude-opus-5-5", CodeMode: "on"}
	e.api.term = hc.Terminal{Address: "t9", State: "live", Status: hc.Status{State: "idle"}}
	if err := e.store.Update(func(m map[string]registry.Worker) error { m[id] = w; return nil }); err != nil {
		t.Fatal(err)
	}
	return w
}

// writeTranscript writes a transcript with one finished Code Mode turn.
func writeTranscript(t *testing.T, e env, w registry.Worker, prompt, answer string) {
	t.Helper()
	path := filepath.Join(e.claude, "projects", transcript.ProjectSlug(w.ProjectDir), w.SessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	lines := []map[string]any{
		{"type": "user", "message": map[string]any{"role": "user", "content": prompt}},
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_1", "name": "REPL", "input": map[string]any{"code": "1"}}},
			"usage": map[string]any{"output_tokens": 9}}},
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "repl_1", "name": "Grep", "input": map[string]any{}}}}},
		{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": answer}}}},
		{"type": "system", "subtype": "turn_duration", "durationMs": 1234},
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	for _, l := range lines {
		if err := enc.Encode(l); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSendWaitResult(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	w := seed(t, e, "w")
	f.onSend = func(f *fakeAPI) {
		f.term.Turn++
		f.term.Status = hc.Status{State: "done"}
	}
	ctx := context.Background()

	sr, err := e.svc.Send(ctx, "w", "find broken links", false)
	if err != nil || sr.TaskID != 1 || sr.Status != StatusWorking {
		t.Fatalf("send = %+v, %v", sr, err)
	}
	writeTranscript(t, e, w, "find broken links", "a.md -> missing.md")

	wr, err := e.svc.Wait(ctx, "w", 5*time.Second, 0)
	if err != nil {
		t.Fatal(err)
	}
	if wr.Status != StatusDone || wr.TaskID != 1 || wr.Result == nil {
		t.Fatalf("wait = %+v", wr)
	}
	r := wr.Result
	if r.Answer != "a.md -> missing.md" || !r.CodeModeUsed || r.ReplCalls != 1 || r.ToolCalls != 2 || !r.Finished || r.OutputTokens != 9 {
		t.Fatalf("result = %+v", r)
	}

	// A second task with the same prompt maps to the second turn.
	if _, err := e.svc.Send(ctx, "w", "find broken links", false); err != nil {
		t.Fatal(err)
	}
	writeTranscript(t, e, w, "find broken links", "second answer, quite long")
	r2, err := e.svc.Result(ctx, "w", 0, 6)
	if err != nil || r2.TaskID != 2 || !r2.Truncated || !strings.HasPrefix(r2.Answer, "second") {
		t.Fatalf("result 2 = %+v, %v", r2, err)
	}
	r1, err := e.svc.Result(ctx, "w", 1, 0)
	if err != nil || r1.Answer != "a.md -> missing.md" {
		t.Fatalf("result 1 = %+v, %v", r1, err)
	}
	if _, err := e.svc.Result(ctx, "w", 7, 0); CodeOf(err) != CodeTaskNotFound {
		t.Fatalf("err = %v", err)
	}
}

func TestSendRefusals(t *testing.T) {
	f := &fakeAPI{screens: []string{"Allow git push? 1. Yes 2. No"}}
	e := newEnv(t, f)
	seed(t, e, "w")
	ctx := context.Background()
	cases := []struct {
		state string
		live  string
		code  string
	}{
		{"working", "live", CodeWorkerBusy},
		{"blocked", "live", CodeWorkerBlocked},
		{"", "live", CodeWorkerBusy},
		{"idle", "finished", CodeWorkerDead},
	}
	for _, c := range cases {
		f.term.Status.State, f.term.State = c.state, c.live
		if _, err := e.svc.Send(ctx, "w", "x", false); CodeOf(err) != c.code {
			t.Errorf("state %q/%q: err = %v, want %s", c.state, c.live, err, c.code)
		}
	}
	f.term.State, f.term.Status.State = "live", "idle"
	if _, err := e.svc.Send(ctx, "w", "  ", false); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("empty prompt: %v", err)
	}
	if _, err := e.svc.Send(ctx, "nobody", "x", false); CodeOf(err) != CodeWorkerNotFound {
		t.Errorf("unknown worker: %v", err)
	}
}

func TestWaitStates(t *testing.T) {
	f := &fakeAPI{screens: []string{"Bash command\n git push origin main\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n"}}
	e := newEnv(t, f)
	seed(t, e, "w")
	ctx := context.Background()

	f.term.Status = hc.Status{State: "blocked", Kind: "permission", Msg: "Bash: git push"}
	wr, err := e.svc.Wait(ctx, "w", 0, 0)
	if err != nil || wr.Status != StatusBlocked || wr.Question != "permission: Bash: git push" || !strings.Contains(wr.Screen, "git push") {
		t.Fatalf("blocked = %+v, %v", wr, err)
	}

	f.term.Status = hc.Status{State: "working"}
	f.wait = &hc.WaitResult{Ended: false, Reason: "timeout", Status: hc.Status{State: "working"}}
	if wr, _ := e.svc.Wait(ctx, "w", 2*time.Second, 0); wr.Status != StatusTimeout {
		t.Fatalf("timeout = %+v", wr)
	}

	f.term.Status = hc.Status{State: "idle"}
	f.wait = &hc.WaitResult{Ended: true, Reason: "not_started", Status: hc.Status{State: "idle"}}
	if wr, _ := e.svc.Wait(ctx, "w", time.Second, 0); wr.Status != StatusIdle || wr.Hint == "" {
		t.Fatalf("not started = %+v", wr)
	}

	f.term.Status = hc.Status{State: "error", Msg: "API error"}
	f.wait = nil
	if wr, _ := e.svc.Wait(ctx, "w", time.Second, 0); wr.Status != StatusError {
		t.Fatalf("error = %+v", wr)
	}

	f.term.State = "finished"
	f.wait = &hc.WaitResult{Ended: true, Reason: "exit"}
	if wr, _ := e.svc.Wait(ctx, "w", time.Second, 0); wr.Status != StatusDead {
		t.Fatalf("dead = %+v", wr)
	}

	// Settled without an answer in the transcript: looked at again for
	// StallGrace, then stalled with the screen.
	f.term.State, f.term.Status = "live", hc.Status{State: "done"}
	f.wait = nil
	f.screens = []string{"❯ \n"}
	_ = e.store.Update(func(m map[string]registry.Worker) error {
		w := m["w"]
		w.Tasks = []registry.Task{{ID: 1, Prompt: "p"}}
		m["w"] = w
		return nil
	})
	if wr, _ := e.svc.Wait(ctx, "w", time.Second, 0); wr.Status != StatusStalled || wr.Result != nil ||
		!strings.Contains(wr.Hint, "without answering task 1") || wr.Screen != "❯" {
		t.Fatalf("done without transcript = %+v", wr)
	}
	// With less time than the grace, wait says to call again.
	e.svc.cfg.StallGrace = time.Hour
	if wr, _ := e.svc.Wait(ctx, "w", time.Second, 0); wr.Status != StatusTimeout || !strings.Contains(wr.Hint, "not in the transcript yet") {
		t.Fatalf("settling = %+v", wr)
	}
	if _, err := e.svc.Result(ctx, "w", 1, 0); CodeOf(err) != CodeTranscriptNotFound {
		t.Fatalf("err = %v", err)
	}
}

const permissionScreen = "Bash command\n\n  git push origin main\n\nDo you want to proceed?\n" +
	"❯ 1. Yes\n  2. Yes, and don't ask again for git push commands\n  3. No, and tell Claude what to do differently (esc)\n"

func TestRespond(t *testing.T) {
	f := &fakeAPI{screens: []string{permissionScreen}}
	e := newEnv(t, f)
	seed(t, e, "w")
	ctx := context.Background()

	if _, err := e.svc.Respond(ctx, "w", "yes", nil); CodeOf(err) != CodeWorkerNotBlocked {
		t.Fatalf("not blocked: %v", err)
	}
	f.term.Status.State = "blocked"
	// The highlight moves to the option with the arrows; Enter confirms.
	cases := map[string]struct{ keys, option string }{
		"yes": {"enter", "1. Yes"}, "Да": {"enter", "1. Yes"}, "no": {"esc", ""},
		"2": {"down enter", "2. Yes, and don't ask again for git push commands"},
		"3": {"down down enter", "3. No, and tell Claude what to do differently (esc)"},
	}
	for answer, want := range cases {
		f.keys = nil
		r, err := e.svc.Respond(ctx, "w", answer, nil)
		if err != nil || len(f.keys) != 1 || strings.Join(f.keys[0], " ") != want.keys || r.Option != want.option || r.Status != StatusBlocked {
			t.Errorf("%q: keys=%v r=%+v err=%v", answer, f.keys, r, err)
		}
	}
	// Strict: an option must be on screen, and yes only presses a Yes.
	f.keys = nil
	var de *Error
	if _, err := e.svc.Respond(ctx, "w", "4", nil); !errors.As(err, &de) || de.Code != CodeInvalidArgs || !strings.Contains(de.Screen, "git push") {
		t.Errorf("option 4 is not on screen: %v", err)
	}
	f.screens, f.reads = []string{"Which file?\n  1. a.go\n  2. b.go\n❯ 3. c.go\n"}, 0
	if _, err := e.svc.Respond(ctx, "w", "yes", nil); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("yes on a menu without Yes: %v", err)
	}
	if r, err := e.svc.Respond(ctx, "w", "1", nil); err != nil || r.Option != "1. a.go" || r.Sent != "keys: up up enter" {
		t.Errorf("option 1 of the menu, from 3: %+v %v", r, err)
	}
	f.keys = f.keys[:1]
	f.screens, f.reads = []string{"Pick\n  1. Yes\n  2. No\n"}, 0
	if _, err := e.svc.Respond(ctx, "w", "yes", nil); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("a dialog without a highlight: %v", err)
	}
	// An older dialog in the scrollback does not count.
	f.screens, f.reads = []string{permissionScreen + "\n● Done.\n\nPick one\n❯ 1. Retry\n"}, 0
	if _, err := e.svc.Respond(ctx, "w", "yes", nil); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("yes must look at the newest dialog: %v", err)
	}
	if _, err := e.svc.Respond(ctx, "w", "2", nil); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("option 2 is only in an older dialog: %v", err)
	}
	if len(f.keys) != 1 {
		t.Errorf("refused answers must press nothing: %v", f.keys)
	}
	f.screens, f.reads = []string{permissionScreen}, 0
	r, err := e.svc.Respond(ctx, "w", "use the staging branch", nil)
	if err != nil || r.Sent != "text" || f.sent[len(f.sent)-1] != "use the staging branch" {
		t.Fatalf("text answer: %+v %v %v", r, err, f.sent)
	}
	if r, err := e.svc.Respond(ctx, "w", "", []string{"down", "enter"}); err != nil || r.Sent != "keys: down enter" {
		t.Fatalf("raw keys: %+v %v", r, err)
	}
	if _, err := e.svc.Respond(ctx, "w", "", []string{"ctrl+c"}); CodeOf(err) != CodeInvalidArgs {
		t.Fatalf("ctrl+c must be refused: %v", err)
	}
	f.term.Status.Kind = "permission"
	if _, err := e.svc.Respond(ctx, "w", "2, always", nil); CodeOf(err) != CodeInvalidArgs {
		t.Fatalf("free text on a permission prompt must be refused: %v", err)
	}
	f.term.Status.Kind = ""
	f.term.Status.State = "idle"
	if _, err := e.svc.Respond(ctx, "w", "", []string{"enter"}); CodeOf(err) != CodeWorkerNotBlocked {
		t.Fatalf("keys while idle must be refused: %v", err)
	}
	f.term.Status.State = "blocked"
	if _, err := e.svc.Respond(ctx, "w", "", nil); CodeOf(err) != CodeInvalidArgs {
		t.Fatalf("empty answer: %v", err)
	}
}

func TestListAndStop(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	w := seed(t, e, "w")
	_ = e.store.Update(func(m map[string]registry.Worker) error {
		m["gone"] = registry.Worker{ID: "gone", Terminal: "t404"}
		return nil
	})
	ctx := context.Background()
	ws, err := e.svc.List(ctx)
	if err != nil || len(ws) != 2 {
		t.Fatalf("list = %+v, %v", ws, err)
	}
	if ws[0].Worker != "gone" || ws[0].Status != StatusDead || ws[1].Status != StatusIdle {
		t.Fatalf("list = %+v", ws)
	}
	sr, err := e.svc.Stop(ctx, "w")
	if err != nil || !sr.Stopped || sr.SessionID != w.SessionID || !strings.Contains(sr.Resume, "claude --resume") {
		t.Fatalf("stop = %+v, %v", sr, err)
	}
	if _, err := e.svc.Stop(ctx, "w"); CodeOf(err) != CodeWorkerNotFound {
		t.Fatalf("second stop: %v", err)
	}
}

func TestFromHC(t *testing.T) {
	cases := map[string]string{
		"not_found": CodeWorkerDead, "finished": CodeWorkerDead, "blocked": CodeWorkerBlocked,
		"name_taken": CodeWorkerExists, "invalid_params": CodeInvalidArgs, "unavailable": CodeMuxUnavailable, "io": CodeInternal,
	}
	for kind, want := range cases {
		if got := CodeOf(fromHC(&hc.Error{Message: kind, Kind: kind}, "w")); got != want {
			t.Errorf("%s -> %s, want %s", kind, got, want)
		}
	}
	if fromHC(nil, "w") != nil {
		t.Error("nil")
	}
	var e Error
	if err := json.Unmarshal([]byte(errf(CodeInternal, "h", "m %d", 1).Error()), &e); err != nil || e.Message != "m 1" || e.Hint != "h" {
		t.Errorf("error json: %+v %v", e, err)
	}
}

func TestHelpers(t *testing.T) {
	if got := sanitizeName("My Big_Project.v2 — copy (final) extra long"); got != "my-big_project-v2-copy-f" {
		t.Errorf("sanitize = %q", got)
	}
	if got := tail("a\n\nb\nc\n", 2); got != "b\nc" {
		t.Errorf("tail = %q", got)
	}
	rules := "Bash command\n" + strings.Repeat("╌", 200) + "\n git push\n" + strings.Repeat("─", 150) + " delegate: w ─"
	if got := tail(rules, 10); got != "Bash command\n git push\n── delegate: w ─" {
		t.Errorf("tail = %q", got)
	}
	if s, cut := truncate("привет", 3); !cut || !strings.HasPrefix(s, "при") {
		t.Errorf("truncate = %q %v", s, cut)
	}
	if u := newUUID(); len(u) != 36 || u[14] != '4' {
		t.Errorf("uuid = %q", u)
	}
	s, err := WorkerSettingsJSON()
	if err != nil || !strings.Contains(s, `"Bash(git push *)"`) || strings.Contains(s, "\n") ||
		!strings.Contains(s, `"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE":"1"`) {
		t.Errorf("settings = %q %v", s, err)
	}
	def, _ := WorkerSettingsJSON()
	if s, err := withoutCodeMode(def); err != nil || !strings.Contains(s, `"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE":"0"`) {
		t.Errorf("settings without Code Mode = %q %v", s, err)
	}
}
