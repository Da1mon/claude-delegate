//go:build e2e

// Package e2e runs the real thing: bin/delegate over MCP stdio, Herdr Core,
// and an interactive Claude Code worker with Code Mode. It uses your Claude
// quota. Run with `make e2e`.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

type session struct {
	t  *testing.T
	cs *mcp.ClientSession
}

func connect(t *testing.T) *session {
	t.Helper()
	bin, err := filepath.Abs("../bin/delegate")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("build first (make build): %v", err)
	}
	cmd := exec.Command(bin)
	// Keep the test's handles out of the real registry.
	cmd.Env = append(os.Environ(), "DELEGATE_STATE_DIR="+t.TempDir())
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil).
		Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &session{t: t, cs: cs}
}

// call runs a tool and decodes its structured result; tool errors fail the test
// unless wantErr is set, in which case the error JSON is returned.
func (s *session) call(name string, args map[string]any, wantErr bool) map[string]any {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	r, err := s.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		s.t.Fatalf("%s: %v", name, err)
	}
	var out map[string]any
	if r.IsError {
		text := r.Content[0].(*mcp.TextContent).Text
		if !wantErr {
			s.t.Fatalf("%s failed: %s", name, text)
		}
		_ = json.Unmarshal([]byte(text), &out)
		return out
	}
	b, _ := json.Marshal(r.StructuredContent)
	_ = json.Unmarshal(b, &out)
	return out
}

// waitFor calls wait until the status is not "timeout".
func (s *session) waitFor(worker string, limit time.Duration) map[string]any {
	s.t.Helper()
	deadline := time.Now().Add(limit)
	for {
		r := s.call("wait", map[string]any{"worker": worker, "timeout_s": 45}, false)
		s.t.Logf("wait: status=%v elapsed=%v", r["status"], r["elapsed"])
		if r["status"] != "timeout" {
			return r
		}
		if time.Now().After(deadline) {
			s.t.Fatalf("worker %s still working after %v", worker, limit)
		}
	}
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

	stopped := s.call("stop_worker", map[string]any{"worker": worker}, false)
	if stopped["stopped"] != true {
		t.Fatalf("stop_worker: %v", stopped)
	}
	if e := s.call("wait", map[string]any{"worker": worker}, true); e["code"] != "worker_not_found" {
		t.Fatalf("wait after stop: %v", e)
	}
}
