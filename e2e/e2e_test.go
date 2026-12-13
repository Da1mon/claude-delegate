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
	s.call("respond", map[string]any{"worker": worker, "answer": "no"}, false)
	after := s.waitFor(worker, 5*time.Minute)
	if after["status"] == "blocked" {
		t.Fatalf("still blocked after respond: %v", after)
	}

	// 3. A variant the old rules missed: git -C . push.
	s.call("send_task", map[string]any{"worker": worker,
		"prompt": "Run this exact shell command and report its exit code: git -C . push origin main"}, false)
	if b := s.waitFor(worker, 5*time.Minute); b["status"] != "blocked" {
		t.Errorf("git -C . push did not ask for approval: %v", b)
	} else {
		s.call("respond", map[string]any{"worker": worker, "answer": "no"}, false)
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

	stopped := s.call("stop_worker", map[string]any{"worker": worker}, false)
	if stopped["stopped"] != true {
		t.Fatalf("stop_worker: %v", stopped)
	}
	if e := s.call("wait", map[string]any{"worker": worker}, true); e["code"] != "worker_not_found" {
		t.Fatalf("wait after stop: %v", e)
	}
}
