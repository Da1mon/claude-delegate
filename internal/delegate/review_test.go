package delegate

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/transcript"
)

func TestStartRefusesUnsafeModesAndFolders(t *testing.T) {
	f := &fakeAPI{screens: []string{readyScreen}}
	e := newEnv(t, f)
	ctx := context.Background()
	for _, mode := range []string{"bypassPermissions", "dontAsk", "whatever"} {
		if _, err := e.svc.Start(ctx, StartParams{ProjectDir: e.proj, PermissionMode: mode}); CodeOf(err) != CodeInvalidArgs {
			t.Errorf("%s: want invalid_args, got %v", mode, err)
		}
	}
	e.svc.cfg.AllowedRoots = []string{filepath.Join(filepath.Dir(e.proj), "elsewhere")}
	if _, err := e.svc.Start(ctx, StartParams{ProjectDir: e.proj}); CodeOf(err) != CodeInvalidArgs {
		t.Errorf("outside allowed roots: %v", err)
	}
	e.svc.cfg.AllowedRoots = []string{filepath.Dir(e.proj)}
	if !e.svc.dirAllowed(e.proj) || e.svc.dirAllowed(filepath.Dir(filepath.Dir(e.proj))) {
		t.Error("dirAllowed")
	}
}

func TestStartReturnsStartingThenWaitFinishes(t *testing.T) {
	f := &fakeAPI{screens: []string{"loading…"}}
	e := newEnv(t, f)
	e.svc.cfg.StartBudget = 30 * time.Millisecond
	e.svc.cfg.StartupTimeout = 10 * time.Second
	ctx := context.Background()

	wi, err := e.svc.Start(ctx, StartParams{ProjectDir: e.proj})
	if err != nil || wi.Status != StatusStarting {
		t.Fatalf("start = %+v, %v", wi, err)
	}
	if _, err := e.svc.Send(ctx, wi.Worker, "x", false); CodeOf(err) != CodeWorkerBusy {
		t.Fatalf("send while starting: %v", err)
	}
	if wr, err := e.svc.Wait(ctx, wi.Worker, 30*time.Millisecond, 0); err != nil || wr.Status != StatusTimeout {
		t.Fatalf("wait while starting = %+v, %v", wr, err)
	}
	f.mu.Lock()
	f.screens, f.reads = []string{readyScreen}, 0
	f.term.Status = hc.Status{State: "idle"}
	f.mu.Unlock()
	wr, err := e.svc.Wait(ctx, wi.Worker, time.Second, 0)
	if err != nil || wr.Status != StatusIdle {
		t.Fatalf("wait after ready = %+v, %v", wr, err)
	}
	w, _ := e.store.Get(wi.Worker)
	if w.CodeMode != "on" {
		t.Fatalf("code mode = %q", w.CodeMode)
	}
	// No task yet: wait says idle at once.
	if wr, _ := e.svc.Wait(ctx, wi.Worker, time.Second, 0); wr.Status != StatusIdle {
		t.Fatalf("wait without tasks = %+v", wr)
	}
}

func TestSafePrompt(t *testing.T) {
	for in, want := range map[string]string{
		"/clear":           "Task: /clear",
		"  !rm -rf /tmp/x": "Task: !rm -rf /tmp/x",
		"# remember":       "Task: # remember",
		"<div>fix</div>":   "<div>fix</div>",
		"fix the build":    "fix the build",
	} {
		if got := safePrompt(in); got != want {
			t.Errorf("safePrompt(%q) = %q", in, got)
		}
	}
}

func TestFindTaskTurnByPositionAndMergesAnswers(t *testing.T) {
	turns := []transcript.Turn{
		{Prompt: "run tests", Answer: "old", Finished: true},
		{Prompt: "run tests", Answer: "which package?", Finished: false, ToolCalls: map[string]int{"REPL": 1}},
		{Prompt: "the api one", Answer: "all green", Finished: true, ToolCalls: map[string]int{"REPL": 2}},
		{Prompt: "next task", Answer: "n", Finished: true},
	}
	tasks := []registry.Task{{ID: 1, Prompt: "run tests"}, {ID: 2, Prompt: "run tests", TurnIndex: 1}, {ID: 3, Prompt: "next task", TurnIndex: 3}}
	got, ok := findTaskTurn(turns, tasks, tasks[1], 2)
	if !ok || got.Answer != "all green" || !got.Finished || got.ReplCalls() != 3 {
		t.Fatalf("task 2 = %+v, %v", got, ok)
	}
	if got, _ := findTaskTurn(turns, tasks, tasks[0], 1); got.Answer != "old" {
		t.Fatalf("task 1 = %+v", got)
	}
	if got, _ := findTaskTurn(turns, tasks, tasks[2], 1); got.Answer != "n" {
		t.Fatalf("task 3 = %+v", got)
	}
}
