package mcpserver

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestOverridesAndTrace(t *testing.T) {
	dir := t.TempDir()
	text := filepath.Join(dir, "text.json")
	trace := filepath.Join(dir, "trace.jsonl")
	if err := os.WriteFile(text, []byte(`{"instructions":"X","tools":{"wait":"W"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DELEGATE_TEXT_FILE", text)
	t.Setenv("DELEGATE_TRACE_FILE", trace)
	cs := connect(t)
	ctx := context.Background()
	if got := cs.InitializeResult().Instructions; got != "X" {
		t.Errorf("instructions = %q", got)
	}
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range res.Tools {
		if tool.Name == "wait" && tool.Description != "W" {
			t.Errorf("wait description = %q", tool.Description)
		}
		if tool.Name == "send_task" && tool.Description == "" {
			t.Error("send_task lost its description")
		}
	}
	if _, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_workers", Arguments: map[string]any{}}); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(trace)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		t.Fatal("empty trace")
	}
	var e TraceEntry
	if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	if e.Tool != "list_workers" || e.ResultBytes == 0 {
		t.Errorf("trace entry = %+v", e)
	}
}
