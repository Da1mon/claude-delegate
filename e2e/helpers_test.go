//go:build e2e || sandbox

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type session struct {
	t  *testing.T
	cs *mcp.ClientSession
	// bin is the delegate binary; state is its registry folder, which the
	// wait command must share.
	bin, state string
}

// connect starts bin/delegate (or $DELEGATE_BIN) over MCP with a registry of
// its own; env adds variables for the server.
func connect(t *testing.T, env ...string) *session {
	t.Helper()
	bin, err := filepath.Abs(firstNonEmpty(os.Getenv("DELEGATE_BIN"), "../bin/delegate"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bin); err != nil {
		t.Fatalf("build first (make build): %v", err)
	}
	cmd := exec.Command(bin)
	// Keep the test's handles out of the real registry.
	state := t.TempDir()
	cmd.Env = append(append(os.Environ(), "DELEGATE_STATE_DIR="+state), env...)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e", Version: "1"}, nil).
		Connect(context.Background(), &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return &session{t: t, cs: cs, bin: bin, state: state}
}

// waitCLI runs `delegate wait --worker w` as an orchestrator in a Claude
// Code session would in the background, and returns its exit code and the
// JSON it printed.
func (s *session) waitCLI(worker string, timeout time.Duration) (int, map[string]any) {
	s.t.Helper()
	cmd := exec.Command(s.bin, "wait", "--worker", worker, "--timeout", timeout.String())
	cmd.Env = append(os.Environ(), "DELEGATE_STATE_DIR="+s.state)
	out, err := cmd.Output()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		s.t.Fatalf("delegate wait: %v", err)
	}
	var r map[string]any
	if jerr := json.Unmarshal(out, &r); jerr != nil {
		s.t.Fatalf("delegate wait printed no JSON (exit %d): %q", code, out)
	}
	s.t.Logf("delegate wait: exit %d status=%v", code, r["status"])
	return code, r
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

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}
