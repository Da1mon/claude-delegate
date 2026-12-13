//go:build sandbox

// The sandbox test drives an installed delegate over MCP with a fake claude
// (e2e/fakeclaude) and a private Herdr Core, so it needs no model, no API key
// and no Claude login. scripts/sandbox-test.sh sets it up: a temporary HOME,
// the binary from install.sh, DELEGATE_BIN and DELEGATE_CLAUDE_BIN.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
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
	// A short stall grace and a small context limit, so the fake (1000
	// tokens more per turn) runs into both within the test.
	s := connect(t, "DELEGATE_STALL_GRACE=2s", "DELEGATE_CONTEXT_LIMIT=4k", "DELEGATE_CONTEXT_WARN=2k")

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
	// Declined: Claude Code stops the turn with no answer; that is done
	// (interrupted), not stalled.
	after := s.waitFor(worker, time.Minute)
	if r, _ := after["result"].(map[string]any); after["status"] != "done" || r == nil ||
		r["interrupted"] != true || r["answer"] != "" {
		t.Fatalf("after respond no: %v", after)
	}

	// 3. The same prompt again, allowed this time: the second occurrence of
	// the prompt must resolve to its own turn.
	s.call("send_task", map[string]any{"worker": worker, "prompt": push}, false)
	if b := s.waitFor(worker, time.Minute); b["status"] != "blocked" {
		t.Fatalf("expected a permission prompt again: %v", b)
	}
	if r := s.call("respond", map[string]any{"worker": worker, "answer": "yes"}, false); r["option"] != "1. Yes" || r["sent"] != "keys: enter" {
		t.Fatalf("respond yes: %v", r)
	}
	allowed := s.waitFor(worker, time.Minute)
	if r, _ := allowed["result"].(map[string]any); allowed["status"] != "done" || r == nil ||
		r["answer"] != "FAKE-RESULT: git push allowed, exit code 0" || r["task_id"] != float64(3) {
		t.Fatalf("after respond yes: %v", allowed)
	}
	if r := s.call("get_result", map[string]any{"worker": worker, "task_id": 2}, false); r["interrupted"] != true {
		t.Errorf("get_result for task 2: %v", r)
	}

	// 4. Context size: reported in results and in list_workers.
	if r := s.call("get_result", map[string]any{"worker": worker}, false); r["context_tokens"] != float64(3012) {
		t.Errorf("context_tokens of task 3: %v", r["context_tokens"])
	}
	if w := findWorker(t, s, worker); w["context_tokens"] != float64(3012) {
		t.Errorf("list_workers context_tokens: %v", w)
	}

	// 5. Strict respond: a menu without Yes refuses "yes"; a number picks.
	sent = s.call("send_task", map[string]any{"worker": worker, "prompt": "Please pick one of two"}, false)
	if !strings.Contains(stringOf(sent["note"]), "3k tokens") {
		t.Errorf("send_task past the warning should note the context: %v", sent)
	}
	if b := s.waitFor(worker, time.Minute); b["status"] != "blocked" || !strings.Contains(stringOf(b["screen"]), "2. Beta") {
		t.Fatalf("expected the menu: %v", b)
	}
	if e := s.call("respond", map[string]any{"worker": worker, "answer": "yes"}, true); e["code"] != "invalid_args" ||
		!strings.Contains(stringOf(e["screen"]), "Alpha") {
		t.Fatalf("yes on a menu without Yes: %v", e)
	}
	if e := s.call("respond", map[string]any{"worker": worker, "answer": "7"}, true); e["code"] != "invalid_args" {
		t.Fatalf("an option that is not on screen: %v", e)
	}
	if r := s.call("respond", map[string]any{"worker": worker, "answer": "2"}, false); r["option"] != "2. Beta" || r["sent"] != "keys: down enter" {
		t.Fatalf("respond 2: %v", r)
	}
	if r, _ := s.waitFor(worker, time.Minute)["result"].(map[string]any); r == nil || r["answer"] != "FAKE-RESULT: picked option 2" {
		t.Fatalf("after the menu: %v", r)
	}

	// 6. Past the context limit (4012 > 4k): refused unless forced.
	bg := "Build it in the background"
	if e := s.call("send_task", map[string]any{"worker": worker, "prompt": bg}, true); e["code"] != "context_full" {
		t.Fatalf("send_task past the limit: %v", e)
	}
	s.call("send_task", map[string]any{"worker": worker, "prompt": bg, "force": true}, false)

	// 7. The wait command (for Claude Code orchestrators): an interim answer
	// first (exit 5), then the final one (exit 0).
	code, r := s.waitCLI(worker, 2*time.Minute)
	res, _ = r["result"].(map[string]any)
	if code != 5 || res == nil || res["interim"] != true || res["answer"] != "FAKE-INTERIM: started the build" ||
		!strings.Contains(stringOf(res["background_pending"]), "Build in the background") {
		t.Fatalf("first delegate wait: exit %d %v", code, r)
	}
	code, r = s.waitCLI(worker, 2*time.Minute)
	res, _ = r["result"].(map[string]any)
	if code != 0 || res == nil || res["interim"] == true || res["answer"] != "FAKE-RESULT: the build finished" {
		t.Fatalf("second delegate wait: exit %d %v", code, r)
	}
	if code, r := s.waitCLI("nobody", time.Minute); code != 1 || !strings.Contains(stringOf(r["error"]), "worker_not_found") {
		t.Fatalf("delegate wait for an unknown worker: exit %d %v", code, r)
	}

	// 8. A hung session: stalled after the grace, with the screen.
	s.call("send_task", map[string]any{"worker": worker, "prompt": "Now hang", "force": true}, false)
	if st := s.waitFor(worker, time.Minute); st["status"] != "stalled" || !strings.Contains(stringOf(st["hint"]), "without answering") {
		t.Fatalf("expected stalled: %v", st)
	}

	// 9. Flags: the default worker got no effort and no hook, but the guidance.
	argv := fakeArgv(t, stringOf(started["session_id"]))
	if strings.Contains(argv, "--effort") || strings.Contains(argv, "hook read-only") || !strings.Contains(argv, "Read wide, print narrow") {
		t.Errorf("default worker argv: %s", argv)
	}
	readOnly(t, s, dir)

	// 10. Stop: the handle is gone and the session can be resumed by hand.
	stopped := s.call("stop_worker", map[string]any{"worker": worker}, false)
	if stopped["stopped"] != true || !strings.Contains(stringOf(stopped["resume"]), "--resume") {
		t.Fatalf("stop_worker: %v", stopped)
	}
	if e := s.call("wait", map[string]any{"worker": worker}, true); e["code"] != "worker_not_found" {
		t.Fatalf("wait after stop: %v", e)
	}
}

// readOnly starts a read-only worker with an effort level and runs the hook
// it was given, the installed binary, on a writing and a reading command.
func readOnly(t *testing.T, s *session, dir string) {
	t.Helper()
	ro := s.call("start_worker", map[string]any{"project_dir": dir, "name": "sandbox-ro", "profile": "read_only", "effort": "high"}, false)
	defer s.call("stop_worker", map[string]any{"worker": "sandbox-ro"}, true)
	if ro["profile"] != "read_only" || ro["effort"] != "high" {
		t.Fatalf("read-only worker: %v", ro)
	}
	if e := s.call("start_worker", map[string]any{"project_dir": dir, "name": "bad", "effort": "huge"}, true); e["code"] != "invalid_args" {
		t.Errorf("a bad effort: %v", e)
	}
	var args []string
	if err := json.Unmarshal([]byte(fakeArgv(t, stringOf(ro["session_id"]))), &args); err != nil {
		t.Fatal(err)
	}
	var settings struct {
		Permissions struct{ Deny []string }
		Hooks       map[string][]struct {
			Matcher string
			Hooks   []struct{ Command string }
		}
	}
	effort := ""
	for i, a := range args {
		switch a {
		case "--settings":
			if err := json.Unmarshal([]byte(args[i+1]), &settings); err != nil {
				t.Fatal(err)
			}
		case "--effort":
			effort = args[i+1]
		}
	}
	if effort != "high" || !strings.Contains(strings.Join(settings.Permissions.Deny, ","), "Write") {
		t.Fatalf("read-only flags: effort %q, deny %v", effort, settings.Permissions.Deny)
	}
	pre := settings.Hooks["PreToolUse"]
	if len(pre) != 1 || pre[0].Matcher != "Bash" || len(pre[0].Hooks) != 1 {
		t.Fatalf("hooks: %+v", settings.Hooks)
	}
	hook := pre[0].Hooks[0].Command
	if !strings.HasPrefix(hook, s.bin) || !strings.HasSuffix(hook, " hook read-only || exit 2") {
		t.Fatalf("hook command %q does not run the installed binary %s", hook, s.bin)
	}
	run := func(command string) string {
		in, _ := json.Marshal(map[string]any{"tool_name": "Bash", "cwd": dir, "tool_input": map[string]any{"command": command}})
		cmd := exec.Command("sh", "-c", hook)
		cmd.Stdin = strings.NewReader(string(in))
		cmd.Env = append(os.Environ(), "CLAUDE_PROJECT_DIR="+dir)
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("hook: %v", err)
		}
		return string(out)
	}
	if out := run("echo hi > notes.txt && git commit -am x"); !strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Errorf("the hook let a write through: %q", out)
	}
	if out := run("grep -rn TODO . | head -5"); out != "" {
		t.Errorf("the hook refused a read: %q", out)
	}
}

func findWorker(t *testing.T, s *session, name string) map[string]any {
	t.Helper()
	list := s.call("list_workers", map[string]any{}, false)
	ws, _ := list["workers"].([]any)
	for _, w := range ws {
		if m, _ := w.(map[string]any); m["worker"] == name {
			return m
		}
	}
	t.Fatalf("list_workers lacks %s: %v", name, list)
	return nil
}

// fakeArgv is the command line the fake claude of a session was started with.
func fakeArgv(t *testing.T, session string) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	b, err := os.ReadFile(filepath.Join(home, ".claude", "fake-argv", session+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func stringOf(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
