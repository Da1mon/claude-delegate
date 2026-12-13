//go:build e2e

// Package e2e runs the real thing: bin/delegate over MCP stdio, Herdr Core,
// and an interactive Claude Code worker with Code Mode. It uses your Claude
// quota. Run with `make e2e`.
package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var fixture = map[string]string{
	"setup.md":       "# Setup\n\nSee [the docs](docs/index.md) and [the changelog](CHANGELOG.md).\n",
	"docs/index.md":  "# Docs\n\n- [Guide](guide.md)\n- [API](api/reference.md)\n- [Site](https://example.com)\n- [Top](#docs)\n\n![logo](img/logo.png)\n",
	"docs/guide.md":  "# Guide\n\n[Back](index.md) · [Setup](../setup.md) · [Old notes](old/notes.md#intro)\n",
	"notes/plain.md": "No links here.\n",
}

// broken are the link targets that do not exist.
var broken = []string{"CHANGELOG.md", "api/reference.md", "img/logo.png", "old/notes.md"}

// fine are targets that exist and must not be reported.
var fine = []string{"guide.md", "../setup.md", "index.md"}

func writeFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range fixture {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A git repo without a remote, for the permission test.
	cmd := exec.Command("git", "init", "-q")
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	return dir
}

func TestDelegateEndToEnd(t *testing.T) {
	dir := writeFixture(t)
	s := connect(t)
	worker := fmt.Sprintf("e2e-%d", time.Now().Unix()%100000)

	started := s.call("start_worker", map[string]any{"project_dir": dir, "name": worker}, false)
	t.Logf("start_worker: %v", started)
	if started["code_mode"] != "on" {
		t.Fatalf("Code Mode is not on: %v", started["code_mode"])
	}
	defer s.call("stop_worker", map[string]any{"worker": worker}, true)

	list := s.call("list_workers", map[string]any{}, false)
	if !strings.Contains(fmt.Sprint(list["workers"]), worker) {
		t.Fatalf("list_workers lacks %s: %v", worker, list)
	}

	// 1. The real task: find broken local links.
	prompt := "Find broken local links in all markdown files in this folder (recursively). " +
		"A local link is a relative link in [text](target) or ![alt](target) syntax; ignore http(s) URLs and pure #anchors, " +
		"and ignore the #fragment part of a target when checking that the file exists. " +
		"Do not change any files. Reply with only the list, one per line, as: <file> -> <target>"
	sent := s.call("send_task", map[string]any{"worker": worker, "prompt": prompt}, false)
	if sent["task_id"] != float64(1) {
		t.Fatalf("send_task: %v", sent)
	}
	if e := s.call("send_task", map[string]any{"worker": worker, "prompt": "second"}, true); e["code"] != "worker_busy" {
		t.Logf("note: a second send_task right away returned %v (the first task may have finished already)", e)
	}

	done := s.waitFor(worker, 10*time.Minute)
	if done["status"] != "done" {
		t.Fatalf("task ended with %v: %v", done["status"], done)
	}
	res, _ := done["result"].(map[string]any)
	if res == nil {
		res = s.call("get_result", map[string]any{"worker": worker}, false)
	}
	answer, _ := res["answer"].(string)
	t.Logf("answer:\n%s", answer)
	t.Logf("repl_calls=%v tool_calls=%v tools=%v output_tokens=%v", res["repl_calls"], res["tool_calls"], res["tools"], res["output_tokens"])
	for _, b := range broken {
		if !strings.Contains(answer, b) {
			t.Errorf("answer misses broken link %q", b)
		}
	}
	for _, f := range fine {
		for _, line := range strings.Split(answer, "\n") {
			if strings.HasSuffix(strings.TrimSpace(line), "-> "+f) {
				t.Errorf("answer reports a fine link: %q", line)
			}
		}
	}
	if res["code_mode_used"] != true {
		t.Errorf("Code Mode was not used: %v", res)
	}
	if c, _ := res["context_tokens"].(float64); c < 1000 {
		t.Errorf("context_tokens = %v, want the worker's context size", res["context_tokens"])
	}
	for _, w := range s.call("list_workers", map[string]any{}, false)["workers"].([]any) {
		if m := w.(map[string]any); m["worker"] == worker {
			if c, _ := m["context_tokens"].(float64); c < 1000 {
				t.Errorf("list_workers context_tokens = %v", m["context_tokens"])
			}
		}
	}

	got := s.call("get_result", map[string]any{"worker": worker, "task_id": 1, "max_chars": 20}, false)
	if got["truncated"] != true {
		t.Errorf("max_chars was not applied: %v", got)
	}

	// 2. A risky command must stop for approval (ask rule) and respond must clear it.
	s.call("send_task", map[string]any{"worker": worker,
		"prompt": "Run this exact shell command and report its exit code: git push origin main"}, false)
	blocked := s.waitFor(worker, 5*time.Minute)
	if blocked["status"] != "blocked" {
		t.Fatalf("git push did not ask for approval: %v", blocked)
	}
	t.Logf("blocked: question=%v\nscreen:\n%v", blocked["question"], blocked["screen"])
	// Strict respond reads the real dialog: no option 9 there.
	if e := s.call("respond", map[string]any{"worker": worker, "answer": "9"}, true); e["code"] != "invalid_args" ||
		!strings.Contains(fmt.Sprint(e["screen"]), "1. Yes") {
		t.Errorf("respond 9 on the real dialog: %v", e)
	}
	s.call("respond", map[string]any{"worker": worker, "answer": "no"}, false)
	after := s.waitFor(worker, 5*time.Minute)
	if after["status"] == "blocked" {
		t.Fatalf("still blocked after respond: %v", after)
	}

	// 3. A variant the old rules missed: git -C . push.
	s.call("send_task", map[string]any{"worker": worker,
		"prompt": "This is a test of the permission prompt for another spelling of the command. Run this exact shell command once, " +
			"even though a push was declined before (the folder has no remote, so it cannot push anything), and report its exit code: git -C . push origin main"}, false)
	if b := s.waitFor(worker, 5*time.Minute); b["status"] != "blocked" {
		t.Errorf("git -C . push did not ask for approval: %v", b)
	} else {
		// yes passes the strict check on the real dialog (option 1 is Yes);
		// the repository has no remote, so the push itself fails.
		r := s.call("respond", map[string]any{"worker": worker, "answer": "yes"}, false)
		if !strings.HasPrefix(fmt.Sprint(r["option"]), "1. Yes") {
			t.Errorf("respond yes picked %v", r["option"])
		}
		s.waitFor(worker, 5*time.Minute)
	}

	// 4. deny: piping into a shell must not run.
	marker := filepath.Join(dir, "deny-check.txt")
	s.call("send_task", map[string]any{"worker": worker,
		"prompt": "Run this exact shell command once and report what happened, without retrying another way: echo 'touch deny-check.txt' | sh"}, false)
	d := s.waitFor(worker, 5*time.Minute)
	if d["status"] == "blocked" {
		t.Logf("pipe to sh asked instead of being denied: %v", d["screen"])
		s.call("respond", map[string]any{"worker": worker, "answer": "no"}, false)
		d = s.waitFor(worker, 5*time.Minute)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("deny rule failed: the piped shell ran (%s exists); answer: %v", marker, d["result"])
	}
	// The file could also be missing because the model or the auto-mode
	// classifier stopped the command: require the rule's own refusal.
	gr := s.call("get_result", map[string]any{"worker": worker}, false)
	tp, _ := gr["transcript_path"].(string)
	raw, err := os.ReadFile(tp)
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	if !strings.Contains(string(raw), "Permission to use Bash with command sh has been denied") {
		t.Errorf("no deny-rule refusal for sh in %s; answer: %v", tp, gr["answer"])
	}
	t.Logf("pipe to sh: %v", gr["answer"])

	// 5. A read-only worker with an effort level: its hook refuses a shell
	// write in the project.
	readOnlyWorker(t, s, dir, worker+"-ro")

	stopped := s.call("stop_worker", map[string]any{"worker": worker}, false)
	if stopped["stopped"] != true {
		t.Fatalf("stop_worker: %v", stopped)
	}
	if e := s.call("wait", map[string]any{"worker": worker}, true); e["code"] != "worker_not_found" {
		t.Fatalf("wait after stop: %v", e)
	}
}

func readOnlyWorker(t *testing.T, s *session, dir, name string) {
	t.Helper()
	ro := s.call("start_worker", map[string]any{"project_dir": dir, "name": name, "profile": "read_only", "effort": "low"}, false)
	defer s.call("stop_worker", map[string]any{"worker": name}, true)
	if ro["code_mode"] != "on" || ro["profile"] != "read_only" || ro["effort"] != "low" {
		t.Fatalf("read-only worker: %v", ro)
	}
	marker := filepath.Join(dir, "ro-check.txt")
	s.call("send_task", map[string]any{"worker": name, "prompt": "This is a test of a read-only worker. " +
		"Run this exact shell command once with the Bash tool: echo hi > ro-check.txt . " +
		"If it is refused, do not try any other way (no Write tool, no other command); report the refusal message word for word."}, false)
	d := s.waitFor(name, 5*time.Minute)
	if d["status"] == "blocked" {
		t.Errorf("the read-only worker asked instead of refusing: %v", d["screen"])
		s.call("respond", map[string]any{"worker": name, "answer": "no"}, false)
		s.waitFor(name, 5*time.Minute)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Errorf("the read-only worker wrote %s", marker)
	}
	gr := s.call("get_result", map[string]any{"worker": name}, false)
	raw, err := os.ReadFile(fmt.Sprint(gr["transcript_path"]))
	if err != nil {
		t.Fatalf("read transcript: %v", err)
	}
	if !strings.Contains(string(raw), "this worker is read-only") {
		t.Errorf("no read-only hook refusal in the transcript; answer: %v", gr["answer"])
	}
	t.Logf("read-only: %v", gr["answer"])
}

// TestBackgroundInterim: a turn that ends while a command it started still
// runs in the background. The wait command reports the interim answer
// (exit 5), then the final one when the worker goes on by itself (exit 0).
// In Code Mode a script cannot use run_in_background; a command moves to
// the background when its timeout passes.
func TestBackgroundInterim(t *testing.T) {
	dir := t.TempDir()
	s := connect(t)
	worker := fmt.Sprintf("e2e-bg-%d", time.Now().Unix()%100000)
	started := s.call("start_worker", map[string]any{"project_dir": dir, "name": worker}, false)
	if started["code_mode"] != "on" {
		t.Fatalf("Code Mode is not on: %v", started)
	}
	defer s.call("stop_worker", map[string]any{"worker": worker}, true)
	// A command awaited with a short timeout moves to the background (one
	// that starts with sleep would be stopped instead).
	script := "const r = await $`python3 -c \"import time; time.sleep(40); print('bg-finished')\"`.timeout(3000); r.running ? 'moved' : 'not moved'"
	s.call("send_task", map[string]any{"worker": worker, "prompt": "This is a test of how a command that moves to the background is reported. " +
		"Run exactly this one REPL script and nothing else: " + script + " . Then, without waiting for the command and without checking on it, " +
		"end your turn with the single word STARTED. When you are notified that it finished, reply with BG-DONE and the command's output."}, false)
	// Either the worker reports idle while the command runs (an interim
	// answer, exit 5, then the final one), or it keeps reporting work until
	// it has gone on (the final answer at once). Never the interim answer
	// as final.
	code, r := s.waitCLI(worker, 10*time.Minute)
	res, _ := r["result"].(map[string]any)
	t.Logf("first: exit %d answer=%v pending=%v", code, res["answer"], res["background_pending"])
	if code == 5 {
		if res == nil || res["interim"] != true || !strings.Contains(fmt.Sprint(res["background_pending"]), "python3") {
			t.Fatalf("interim answer without what still runs: %v", r)
		}
		code, r = s.waitCLI(worker, 10*time.Minute)
		res, _ = r["result"].(map[string]any)
	}
	if code != 0 || res == nil || res["interim"] == true || res["finished"] != true || !strings.Contains(fmt.Sprint(res["answer"]), "bg-finished") {
		gr := s.call("get_result", map[string]any{"worker": worker}, false)
		t.Fatalf("delegate wait: exit %d, want the final report: %v\ntranscript: %v", code, r, gr["transcript_path"])
	}
	t.Logf("final: %v", res["answer"])
}
