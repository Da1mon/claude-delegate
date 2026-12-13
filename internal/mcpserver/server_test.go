package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Da1mon/claude-delegate/internal/delegate"
	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/registry"
)

func connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	store, err := registry.Open(filepath.Join(t.TempDir(), "w.json"))
	if err != nil {
		t.Fatal(err)
	}
	// A core that cannot be reached: every tool that needs it must say so.
	api := hc.NewClient(func(context.Context) (io.ReadWriteCloser, error) { return nil, io.ErrClosedPipe })
	srv := New(delegate.New(api, store, delegate.DefaultConfig()), "test")
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

func TestTools(t *testing.T) {
	cs := connect(t)
	ctx := context.Background()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	want := "get_result list_workers respond send_task start_worker stop_worker wait"
	got := strings.Join(sorted(names), " ")
	if got != want {
		t.Fatalf("tools = %s", got)
	}
	for _, tool := range res.Tools {
		b, _ := json.Marshal(tool.InputSchema)
		switch tool.Name {
		case "start_worker":
			for _, want := range []string{`"required":["project_dir"]`, `"effort"`, `"profile"`} {
				if !strings.Contains(string(b), want) {
					t.Errorf("start_worker schema lacks %s: %s", want, b)
				}
			}
		case "send_task":
			if !strings.Contains(string(b), `"force"`) {
				t.Errorf("send_task schema = %s", b)
			}
		case "wait":
			if !strings.Contains(tool.Description, " wait --worker <name>") || !strings.Contains(tool.Description, "stalled") {
				t.Errorf("wait description = %s", tool.Description)
			}
		}
	}
	init := cs.InitializeResult()
	for _, want := range []string{"read_only", "context_tokens", "interim", "stalled", "delegate wait"} {
		if !strings.Contains(init.Instructions, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
}

func TestQuote(t *testing.T) {
	if q := quote("/Users/me/My Apps/delegate"); q != `'/Users/me/My Apps/delegate'` {
		t.Errorf("quote = %s", q)
	}
	if q := quote("/Apps (1)/delegate"); q != `'/Apps (1)/delegate'` {
		t.Errorf("quote = %s", q)
	}
	if q := quote("/usr/local/bin/delegate"); q != "/usr/local/bin/delegate" {
		t.Errorf("quote = %s", q)
	}
	if !strings.Contains(waitCommand(""), "`delegate wait --worker <name>`") {
		t.Error(waitCommand(""))
	}
}

func TestToolErrors(t *testing.T) {
	cs := connect(t)
	ctx := context.Background()

	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !r.IsError {
			t.Fatalf("%s: want an error result", name)
		}
		text := r.Content[0].(*mcp.TextContent).Text
		var e map[string]any
		if err := json.Unmarshal([]byte(text), &e); err != nil {
			t.Fatalf("%s: error is not JSON: %q", name, text)
		}
		return e
	}

	if e := call("send_task", map[string]any{"worker": "nobody", "prompt": "x"}); e["code"] != delegate.CodeWorkerNotFound {
		t.Errorf("send_task: %v", e)
	}
	if e := call("start_worker", map[string]any{"project_dir": "relative"}); e["code"] != delegate.CodeInvalidArgs {
		t.Errorf("start_worker: %v", e)
	}
	if e := call("start_worker", map[string]any{"project_dir": t.TempDir()}); e["code"] != delegate.CodeMuxUnavailable || e["hint"] == "" {
		t.Errorf("start_worker without the core: %v", e)
	}

	r, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_workers", Arguments: map[string]any{}})
	if err != nil || r.IsError {
		t.Fatalf("list_workers: %+v %v", r, err)
	}
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
