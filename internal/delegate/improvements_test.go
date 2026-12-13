package delegate

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/transcript"
)

// appendRecords appends transcript records to the worker's transcript.
func appendRecords(t *testing.T, e env, w registry.Worker, recs ...map[string]any) {
	t.Helper()
	path := filepath.Join(e.claude, "projects", transcript.ProjectSlug(w.ProjectDir), w.SessionID+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	enc := json.NewEncoder(f)
	for _, r := range recs {
		if err := enc.Encode(r); err != nil {
			t.Fatal(err)
		}
	}
}

func prompt(text string) map[string]any {
	return map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": text}}
}

func reply(id, text string, cacheRead int64) map[string]any {
	return map[string]any{"type": "assistant", "message": map[string]any{"id": id, "role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": text}},
		"usage":   map[string]any{"input_tokens": 10, "cache_read_input_tokens": cacheRead, "output_tokens": 5}}}
}

var turnEnd = map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": 100}

func TestContextTokensAndLimit(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	w := seed(t, e, "w")
	f.onSend = func(f *fakeAPI) { f.term.Status = hc.Status{State: "done"} }
	e.svc.cfg.ContextWarn, e.svc.cfg.ContextLimit = 1000, 5000
	ctx := context.Background()

	// A small context: no note, and list and results report it.
	appendRecords(t, e, w, prompt("first"), reply("m1", "ok", 490), turnEnd)
	sr, err := e.svc.Send(ctx, "w", "second", false)
	if err != nil || sr.ContextTokens != 500 || sr.Note != "" {
		t.Fatalf("send = %+v, %v", sr, err)
	}
	appendRecords(t, e, w, prompt("second"), reply("m2", "done", 1990), turnEnd)
	ws, _ := e.svc.List(ctx)
	if len(ws) != 1 || ws[0].ContextTokens != 2000 {
		t.Fatalf("list = %+v", ws)
	}
	f.term.Status = hc.Status{State: "done"}
	wr, err := e.svc.Wait(ctx, "w", time.Second, 0)
	if err != nil || wr.Result == nil || wr.Result.ContextTokens != 2000 {
		t.Fatalf("wait = %+v, %v", wr, err)
	}

	// Past the warning: sent, with a note.
	f.term.Status = hc.Status{State: "idle"}
	sr, err = e.svc.Send(ctx, "w", "third", false)
	if err != nil || !strings.Contains(sr.Note, "2k tokens") {
		t.Fatalf("send past the warning = %+v, %v", sr, err)
	}

	// Past the limit: refused unless forced.
	appendRecords(t, e, w, prompt("third"), reply("m3", "done", 5990), turnEnd)
	f.term.Status = hc.Status{State: "idle"}
	var de *Error
	_, err = e.svc.Send(ctx, "w", "fourth", false)
	if CodeOf(err) != CodeContextFull || !strings.Contains(err.Error(), "6k") {
		t.Fatalf("send past the limit: %v", err)
	}
	if ok := asError(err, &de); !ok || !strings.Contains(de.Hint, "force") {
		t.Fatalf("hint: %+v", de)
	}
	if sr, err := e.svc.Send(ctx, "w", "fourth", true); err != nil || sr.TaskID != 3 {
		t.Fatalf("forced send = %+v, %v", sr, err)
	}
	// 0 turns the limit off.
	e.svc.cfg.ContextLimit = 0
	f.term.Status = hc.Status{State: "idle"}
	if _, err := e.svc.Send(ctx, "w", "fifth", false); err != nil {
		t.Fatalf("no limit: %v", err)
	}
}

func asError(err error, de **Error) bool { return errors.As(err, de) }

func TestEnvTokens(t *testing.T) {
	t.Setenv("DELEGATE_CONTEXT_WARN", "150k")
	t.Setenv("DELEGATE_CONTEXT_LIMIT", "0")
	t.Setenv("DELEGATE_EFFORT", "high")
	t.Setenv("DELEGATE_WORKER_GUIDANCE", "0")
	c := DefaultConfig()
	if c.ContextWarn != 150_000 || c.ContextLimit != 0 || c.Effort != "high" || c.Guidance {
		t.Fatalf("config = %+v", c)
	}
	t.Setenv("DELEGATE_CONTEXT_WARN", "lots")
	if c := DefaultConfig(); c.ContextWarn != 200_000 {
		t.Fatalf("a bad value keeps the default: %d", c.ContextWarn)
	}
}

func TestWaitInterimThenFinal(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	w := seed(t, e, "w")
	f.onSend = func(f *fakeAPI) { f.term.Status = hc.Status{State: "done"} }
	ctx := context.Background()
	if _, err := e.svc.Send(ctx, "w", "build it", false); err != nil {
		t.Fatal(err)
	}
	appendRecords(t, e, w, prompt("build it"),
		map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "toolu_b", "name": "Bash",
				"input": map[string]any{"command": "make all", "description": "Build everything", "run_in_background": true}}}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "toolu_b", "content": "Command running in background with ID: b1"}}},
			"toolUseResult": map[string]any{"backgroundTaskId": "b1"}},
		reply("m2", "Started the build; I will report when it ends.", 100), turnEnd)

	// First wait: done, but interim, with what still runs.
	wr, err := e.svc.Wait(ctx, "w", time.Second, 0)
	if err != nil || wr.Status != StatusDone || wr.Result == nil || !wr.Result.Interim ||
		strings.Join(wr.Result.BackgroundPending, ",") != "Bash: Build everything" || !strings.Contains(wr.Hint, "Interim") {
		t.Fatalf("first wait = %+v, %v", wr, err)
	}
	if got, _ := e.store.Get("w"); got.Tasks[0].InterimSeen == "" {
		t.Fatal("the interim answer is not recorded as seen")
	}
	// A new task is refused while the build runs, unless forced.
	f.term.Status = hc.Status{State: "idle"}
	if _, err := e.svc.Send(ctx, "w", "something else", false); CodeOf(err) != CodeWorkerBusy || !strings.Contains(err.Error(), "Build everything") {
		t.Fatalf("send during background work: %v", err)
	}
	// Second wait: the worker is idle while the build runs: hold, then
	// timeout with a hint.
	wr, err = e.svc.Wait(ctx, "w", 50*time.Millisecond, 0)
	if err != nil || wr.Status != StatusTimeout || !strings.Contains(wr.Hint, "background work") {
		t.Fatalf("holding wait = %+v, %v", wr, err)
	}
	// The build ends: the notification, then the final report.
	appendRecords(t, e, w,
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": "<task-notification>\n<task-id>b1</task-id>\n<status>completed</status>\n</task-notification>"}},
		reply("m3", "Build passed: 0 errors.", 150), turnEnd)
	wr, err = e.svc.Wait(ctx, "w", time.Second, 0)
	if err != nil || wr.Status != StatusDone || wr.Result == nil || wr.Result.Interim || wr.Result.Answer != "Build passed: 0 errors." {
		t.Fatalf("final wait = %+v, %v", wr, err)
	}
	// Wait stays within its timeout even while the answer settles.
	e.svc.cfg.StallGrace = time.Hour
	settleTime = 5 * time.Second
	defer func() { settleTime = 50 * time.Millisecond }()
	if _, err := e.svc.Send(ctx, "w", "never answered", true); err != nil {
		t.Fatal(err)
	}
	f.term.Status = hc.Status{State: "done"}
	start := time.Now()
	if wr, _ := e.svc.Wait(ctx, "w", 300*time.Millisecond, 0); wr.Status != StatusTimeout || time.Since(start) > time.Second {
		t.Fatalf("wait overran its timeout: %v after %v", wr.Status, time.Since(start))
	}
}

func TestWaitStalledRecoversWhenTheAnswerArrives(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	w := seed(t, e, "w")
	e.svc.cfg.StallGrace = 2 * time.Second
	f.onSend = func(f *fakeAPI) { f.term.Status = hc.Status{State: "done"} }
	ctx := context.Background()
	if _, err := e.svc.Send(ctx, "w", "slow flush", false); err != nil {
		t.Fatal(err)
	}
	// The turn reaches the transcript a little after the core says done.
	go func() {
		time.Sleep(150 * time.Millisecond)
		appendRecords(t, e, w, prompt("slow flush"), reply("m1", "flushed", 10), turnEnd)
	}()
	wr, err := e.svc.Wait(ctx, "w", 5*time.Second, 0)
	if err != nil || wr.Status != StatusDone || wr.Result == nil || wr.Result.Answer != "flushed" {
		t.Fatalf("wait = %+v, %v", wr, err)
	}
}

func TestStartEffortProfileAndGuidance(t *testing.T) {
	e := newEnv(t, startupAPI(readyScreen))
	ctx := context.Background()
	// The read-only profile needs its hook binary to exist.
	if _, err := e.svc.Start(ctx, StartParams{ProjectDir: e.proj, Name: "nobin", Profile: ProfileReadOnly}); CodeOf(err) != CodeInternal {
		t.Fatalf("missing hook binary: %v", err)
	}
	e.svc.cfg.Self = filepath.Join(t.TempDir(), "delegate")
	if err := os.WriteFile(e.svc.cfg.Self, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	wi, err := e.svc.Start(ctx, StartParams{ProjectDir: e.proj, Effort: "high", Profile: ProfileReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	if wi.Effort != "high" || wi.Profile != ProfileReadOnly {
		t.Fatalf("worker = %+v", wi)
	}
	argv := e.api.runParams.Argv
	joined := strings.Join(argv, " ")
	if !strings.Contains(joined, "--effort high") {
		t.Errorf("argv lacks --effort: %q", joined)
	}
	var settings map[string]any
	var appended string
	for i, a := range argv {
		if a == "--settings" {
			if err := json.Unmarshal([]byte(argv[i+1]), &settings); err != nil {
				t.Fatal(err)
			}
		}
		if a == "--append-system-prompt" {
			appended = argv[i+1]
		}
	}
	b, _ := json.Marshal(settings)
	hook, _ := json.Marshal(shellQuote(e.svc.cfg.Self) + " hook read-only || exit 2")
	for _, want := range []string{`"Edit"`, `"Write"`, string(hook), `"PreToolUse"`, `"Bash(git push *)"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("read-only settings lack %s: %s", want, b)
		}
	}
	if !strings.Contains(appended, "Read wide, print narrow") || !strings.Contains(appended, "read-only") {
		t.Errorf("appended prompt = %q", appended)
	}
	w, _ := e.store.Get(wi.Worker)
	if w.Effort != "high" || w.Profile != ProfileReadOnly || !w.AnsweredTrust || !w.AnsweredConsent {
		t.Errorf("stored = %+v", w)
	}
	for _, p := range []StartParams{
		{ProjectDir: e.proj, Name: "x1", Effort: "extreme"},
		{ProjectDir: e.proj, Name: "x2", Profile: "admin"},
	} {
		if _, err := e.svc.Start(ctx, p); CodeOf(err) != CodeInvalidArgs {
			t.Errorf("%+v: err = %v", p, err)
		}
	}
}

func TestDefaultProfileHasNoHookAndGuidanceCanBeOff(t *testing.T) {
	e := newEnv(t, startupAPI(readyScreen))
	e.svc.cfg.Guidance = false
	if _, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj}); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(e.api.runParams.Argv, " ")
	if strings.Contains(joined, "--append-system-prompt") || strings.Contains(joined, "--effort") || strings.Contains(joined, "hook read-only") {
		t.Errorf("argv = %q", joined)
	}
	if _, err := ProfileSettingsJSON(ProfileReadOnly, ""); err == nil {
		t.Error("read-only settings need the binary path")
	}
	if q := shellQuote("/Users/me/My Apps/delegate"); q != `'/Users/me/My Apps/delegate'` {
		t.Errorf("quote = %s", q)
	}
}

// A second delegate process (the wait command, a restarted server) must not
// answer a startup dialog the first one already answered, even though the
// dialog is still in the scrollback.
func TestStartupDialogsAreAnsweredOnce(t *testing.T) {
	f := &fakeAPI{screens: []string{trustScreen}}
	f.onKeys = func(f *fakeAPI, _ []string) {
		// The answered dialog stays in the scrollback; the session keeps loading.
		f.screens, f.reads = []string{trustScreen + "\nLoading…\n"}, 0
	}
	e := newEnv(t, f)
	e.svc.cfg.StartBudget = 30 * time.Millisecond
	e.svc.cfg.StartupTimeout = time.Minute
	wi, err := e.svc.Start(context.Background(), StartParams{ProjectDir: e.proj})
	if err != nil || wi.Status != StatusStarting {
		t.Fatalf("start = %+v, %v", wi, err)
	}
	if len(f.keys) != 1 {
		t.Fatalf("keys = %v, want one answer", f.keys)
	}
	other := New(f, e.store, e.svc.cfg)
	other.pause = time.Millisecond
	if wr, err := other.Wait(context.Background(), wi.Worker, 30*time.Millisecond, 0); err != nil || wr.Status != StatusTimeout {
		t.Fatalf("wait = %+v, %v", wr, err)
	}
	if len(f.keys) != 1 {
		t.Fatalf("the second process answered again: %v", f.keys)
	}
}

func TestDialogOptions(t *testing.T) {
	d := dialogOptions("Old\n❯ 1. Yes\n  2. No\nNew question\n  1. Alpha\n› 2. Beta  \n  3. Gamma\n4.5 is not an option\n")
	if len(d.options) != 3 || d.options[1] != "Alpha" || d.options[2] != "Beta" || d.options[3] != "Gamma" || d.highlighted != 2 {
		t.Fatalf("dialog = %+v", d)
	}
	if d := dialogOptions("Pick\n  1. A\n  2. B\n"); d.highlighted != 0 {
		t.Fatalf("no highlight = %+v", d)
	}
	if kilo(1499) != "1k" || kilo(1500) != "2k" || kilo(0) != "0k" {
		t.Error("kilo")
	}
}

// A permission prompt answered no: Claude Code stops the turn without an
// answer. That is done (declined), not stalled.
func TestWaitAfterDeclinedPrompt(t *testing.T) {
	f := &fakeAPI{}
	e := newEnv(t, f)
	w := seed(t, e, "w")
	e.svc.cfg.StallGrace = time.Hour
	f.onSend = func(f *fakeAPI) { f.term.Status = hc.Status{State: "done"} }
	ctx := context.Background()
	if _, err := e.svc.Send(ctx, "w", "push it", false); err != nil {
		t.Fatal(err)
	}
	appendRecords(t, e, w, prompt("push it"),
		map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "t1", "name": "Bash", "input": map[string]any{"command": "git push"}}}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "content": "The user doesn't want to proceed with this tool use."}}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}}})
	wr, err := e.svc.Wait(ctx, "w", 2*time.Second, 0)
	if err != nil || wr.Status != StatusDone || wr.Result == nil || !wr.Result.Interrupted || !strings.Contains(wr.Hint, "stopped") {
		t.Fatalf("wait = %+v, %v", wr, err)
	}
	// The interrupt note is not a task of its own: the next task maps to
	// its own turn.
	f.term.Status = hc.Status{State: "idle"}
	if _, err := e.svc.Send(ctx, "w", "then commit", false); err != nil {
		t.Fatal(err)
	}
	appendRecords(t, e, w, prompt("then commit"), reply("m9", "committed", 10), turnEnd)
	if r, err := e.svc.Result(ctx, "w", 0, 0); err != nil || r.Answer != "committed" || r.Interrupted {
		t.Fatalf("next result = %+v, %v", r, err)
	}
}

// Claude Code ignores keys that arrive right after a permission dialog
// appears: an answer that leaves the dialog as it was is pressed again.
func TestRespondRepeatsALostPress(t *testing.T) {
	f := &fakeAPI{screens: []string{permissionScreen}}
	presses := 0
	f.onKeys = func(f *fakeAPI, _ []string) {
		presses++
		if presses == 2 { // the first press was lost
			f.term.Status = hc.Status{State: "working"}
		}
	}
	e := newEnv(t, f)
	seed(t, e, "w")
	f.term.Status = hc.Status{State: "blocked", Kind: "permission"}
	ms := int64(1000)
	f.term.StatusMs = &ms
	answerTries = 4
	defer func() { answerTries = 1 }()
	r, err := e.svc.Respond(context.Background(), "w", "yes", nil)
	if err != nil || presses != 2 || r.Status != StatusWorking || r.Sent != "keys: enter" {
		t.Fatalf("respond = %+v, %v, presses %d", r, err, presses)
	}
	// A press that never takes stops after answerTries.
	f.term.Status = hc.Status{State: "blocked", Kind: "permission"}
	presses = 10
	if r, err := e.svc.Respond(context.Background(), "w", "no", nil); err != nil || presses != 14 || r.Status != StatusBlocked {
		t.Fatalf("respond = %+v, %v, presses %d", r, err, presses)
	}
}

func TestDialogSignatureIgnoresAnimation(t *testing.T) {
	rule := strings.Repeat("─", 60) + "\n"
	a := "✻ Running… (3s)\n" + rule + permissionScreen
	b := "✻ Running… (4s)\n" + rule + strings.Replace(permissionScreen, "❯ 1. Yes\n  2.", "  1. Yes\n❯ 2.", 1)
	if dialogSignature(a) != dialogSignature(b) {
		t.Errorf("same dialog, other spinner and highlight:\n%q\n%q", dialogSignature(a), dialogSignature(b))
	}
	if dialogSignature(a) == dialogSignature("● Done.\n❯ ") {
		t.Error("a closed dialog must differ")
	}
	// The command is part of the dialog: a prompt for another command differs.
	c := "✻ Running… (5s)\n" + rule + strings.Replace(permissionScreen, "git push origin main", "rm -rf build", 1)
	if dialogSignature(a) == dialogSignature(c) {
		t.Error("a dialog for another command must differ")
	}
}

// A second prompt that looks the same (the same command again) comes with a
// new status time from Herdr: it is never answered by a repeated press.
func TestRespondDoesNotRepeatOnANewPrompt(t *testing.T) {
	f := &fakeAPI{screens: []string{permissionScreen}}
	ms := int64(1000)
	f.term.StatusMs = &ms
	presses := 0
	f.onKeys = func(f *fakeAPI, _ []string) {
		presses++
		next := int64(2000) // the first prompt was answered; an identical one follows
		f.term.StatusMs = &next
	}
	e := newEnv(t, f)
	seed(t, e, "w")
	f.term.Status = hc.Status{State: "blocked", Kind: "permission"}
	f.term.StatusMs = &ms
	answerTries = 4
	defer func() { answerTries = 1 }()
	r, err := e.svc.Respond(context.Background(), "w", "yes", nil)
	if err != nil || presses != 1 || r.Status != StatusBlocked {
		t.Fatalf("respond = %+v, %v, presses %d", r, err, presses)
	}
}

// Two processes finishing the same startup at once press a dialog once.
func TestConcurrentStartupAnswersOnce(t *testing.T) {
	f := &fakeAPI{screens: []string{trustScreen}}
	e := newEnv(t, f)
	e.svc.cfg.StartupTimeout = time.Minute
	w := seed(t, e, "w")
	w.CodeMode, w.CreatedAt = "unknown", time.Now()
	f.term.Status = hc.Status{}
	if err := e.store.Update(func(m map[string]registry.Worker) error { m["w"] = w; return nil }); err != nil {
		t.Fatal(err)
	}
	other := New(f, e.store, e.svc.cfg)
	other.pause = time.Millisecond
	done := make(chan struct{})
	for _, svc := range []*Service{e.svc, other} {
		go func(svc *Service) {
			_, _ = svc.Wait(context.Background(), "w", 100*time.Millisecond, 0)
			done <- struct{}{}
		}(svc)
	}
	<-done
	<-done
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.keys) != 1 {
		t.Fatalf("keys = %v, want one answer", f.keys)
	}
}
