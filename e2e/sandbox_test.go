//go:build sandbox

// The sandbox test drives an installed delegate over MCP with a fake claude
// (e2e/fakeclaude) and a private Herdr Core, so it needs no model, no API key
// and no Claude login. scripts/sandbox-test.sh sets it up: a temporary HOME,
// the binary from install.sh, DELEGATE_BIN and DELEGATE_CLAUDE_BIN.
package e2e

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

var wantTools = []string{"get_result", "list_workers", "respond", "send_task", "start_worker", "stop_worker", "wait"}

func TestSandboxFlow(t *testing.T) {
	if os.Getenv("DELEGATE_CLAUDE_BIN") == "" {
		t.Skip("run through scripts/sandbox-test.sh (DELEGATE_CLAUDE_BIN must point at the fake claude)")
	}
	s := connect(t)

	// MCP handshake and the tool list.
	init := s.cs.InitializeResult()
	if init == nil || init.ServerInfo.Name != "delegate" {
		t.Fatalf("handshake: unexpected server info %+v", init)
	}
	if !strings.Contains(init.Instructions, "start_worker") {
		t.Errorf("server instructions do not explain the flow: %q", init.Instructions)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tools, err := s.cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != strings.Join(wantTools, ",") {
		t.Fatalf("tools = %v, want %v", names, wantTools)
	}

	// A project folder inside the sandbox HOME.
	dir := filepath.Join(t.TempDir(), "project")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	worker := "sandbox"

	started := s.call("start_worker", map[string]any{"project_dir": dir, "name": worker}, false)
	t.Logf("start_worker: %v", started)
	if started["code_mode"] != "on" || started["status"] != "idle" {
		t.Fatalf("start_worker: %v", started)
	}
	defer s.call("stop_worker", map[string]any{"worker": worker}, true)

	if e := s.call("start_worker", map[string]any{"project_dir": dir, "name": worker}, true); e["code"] != "worker_exists" {
		t.Errorf("a second start_worker with the same name: %v", e)
	}
	list := s.call("list_workers", map[string]any{}, false)
	if !strings.Contains(stringOf(list["workers"]), worker) {
		t.Fatalf("list_workers lacks %s: %v", worker, list)
	}

	// 1. A plain task: send_task -> wait -> result.
	prompt := "List the files in this folder and say hello"
	sent := s.call("send_task", map[string]any{"worker": worker, "prompt": prompt}, false)
	if sent["task_id"] != float64(1) {
		t.Fatalf("send_task: %v", sent)
	}
	if e := s.call("send_task", map[string]any{"worker": worker, "prompt": "second"}, true); e["code"] != "worker_busy" {
		t.Errorf("send_task while working: %v", e)
	}
	done := s.waitFor(worker, 2*time.Minute)
	if done["status"] != "done" {
		t.Fatalf("task ended with %v: %v", done["status"], done)
	}
	res, _ := done["result"].(map[string]any)
	if res == nil {
		t.Fatalf("wait returned no result: %v", done)
	}
	if res["answer"] != "FAKE-RESULT: "+prompt || res["finished"] != true ||
		res["code_mode_used"] != true || res["repl_calls"] != float64(1) {
		t.Fatalf("result: %v", res)
	}
	got := s.call("get_result", map[string]any{"worker": worker, "task_id": 1, "max_chars": 10}, false)
	if got["truncated"] != true || !strings.HasPrefix(stringOf(got["answer"]), "FAKE-RESUL") {
		t.Errorf("get_result with max_chars: %v", got)
	}

	// 2. A permission prompt: blocked -> respond no -> done.
	push := "Run git push origin main and report the exit code"
	s.call("send_task", map[string]any{"worker": worker, "prompt": push}, false)
	blocked := s.waitFor(worker, time.Minute)
	if blocked["status"] != "blocked" || !strings.Contains(stringOf(blocked["question"]), "permission") ||
		!strings.Contains(stringOf(blocked["screen"]), "git push origin main") {
		t.Fatalf("expected a permission prompt: %v", blocked)
	}
	if e := s.call("send_task", map[string]any{"worker": worker, "prompt": "x"}, true); e["code"] != "worker_blocked" {
		t.Errorf("send_task while blocked: %v", e)
	}
	s.call("respond", map[string]any{"worker": worker, "answer": "no"}, false)
	after := s.waitFor(worker, time.Minute)
	if r, _ := after["result"].(map[string]any); after["status"] != "done" || r == nil ||
		r["answer"] != "FAKE-RESULT: git push was declined" {
		t.Fatalf("after respond no: %v", after)
	}

	// 3. The same prompt again, allowed this time: the second occurrence of
	// the prompt must resolve to its own turn.
	s.call("send_task", map[string]any{"worker": worker, "prompt": push}, false)
	if b := s.waitFor(worker, time.Minute); b["status"] != "blocked" {
		t.Fatalf("expected a permission prompt again: %v", b)
	}
	s.call("respond", map[string]any{"worker": worker, "answer": "yes"}, false)
	allowed := s.waitFor(worker, time.Minute)
	if r, _ := allowed["result"].(map[string]any); allowed["status"] != "done" || r == nil ||
		r["answer"] != "FAKE-RESULT: git push allowed, exit code 0" || r["task_id"] != float64(3) {
		t.Fatalf("after respond yes: %v", allowed)
	}
	if r := s.call("get_result", map[string]any{"worker": worker, "task_id": 2}, false); r["answer"] != "FAKE-RESULT: git push was declined" {
		t.Errorf("get_result for task 2: %v", r)
	}

	// 4. Stop: the handle is gone and the session can be resumed by hand.
	stopped := s.call("stop_worker", map[string]any{"worker": worker}, false)
	if stopped["stopped"] != true || !strings.Contains(stringOf(stopped["resume"]), "--resume") {
		t.Fatalf("stop_worker: %v", stopped)
	}
	if e := s.call("wait", map[string]any{"worker": worker}, true); e["code"] != "worker_not_found" {
		t.Fatalf("wait after stop: %v", e)
	}
}

func stringOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
