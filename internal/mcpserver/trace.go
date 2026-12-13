package mcpserver

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Overrides replace the server instructions and tool descriptions, so a
// benchmark can compare wordings without a rebuild. Loaded from the JSON file
// named by $DELEGATE_TEXT_FILE: {"instructions": "...", "tools": {"wait": "..."}}.
type Overrides struct {
	Instructions string            `json:"instructions,omitempty"`
	Tools        map[string]string `json:"tools,omitempty"`
}

// LoadOverrides reads $DELEGATE_TEXT_FILE, if set.
func LoadOverrides() (Overrides, error) {
	var o Overrides
	p := os.Getenv("DELEGATE_TEXT_FILE")
	if p == "" {
		return o, nil
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return o, err
	}
	return o, json.Unmarshal(b, &o)
}

func (o Overrides) tool(name, def string) string {
	if v := o.Tools[name]; v != "" {
		return v
	}
	return def
}

// TraceEntry is one line of the $DELEGATE_TRACE_FILE log: what a tool call
// cost the orchestrator's context.
type TraceEntry struct {
	Time        time.Time `json:"time"`
	Tool        string    `json:"tool"`
	ArgsBytes   int       `json:"args_bytes"`
	ResultBytes int       `json:"result_bytes"` // the whole JSON result
	TextBytes   int       `json:"text_bytes"`   // text content blocks only
	IsError     bool      `json:"is_error,omitempty"`
	DurationMS  int64     `json:"duration_ms"`
	Status      string    `json:"status,omitempty"` // status field of the result, if any
}

// traceMiddleware appends a TraceEntry per tools/call to path.
func traceMiddleware(path string) mcp.Middleware {
	var mu sync.Mutex
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			start := time.Now()
			res, err := next(ctx, method, req)
			if method != "tools/call" {
				return res, err
			}
			e := TraceEntry{Time: start.UTC(), DurationMS: time.Since(start).Milliseconds()}
			if r, ok := req.(*mcp.CallToolRequest); ok && r.Params != nil {
				e.Tool = r.Params.Name
				e.ArgsBytes = len(r.Params.Arguments)
			}
			if r, ok := res.(*mcp.CallToolResult); ok && r != nil {
				if b, merr := json.Marshal(r); merr == nil {
					e.ResultBytes = len(b)
				}
				for _, c := range r.Content {
					if t, ok := c.(*mcp.TextContent); ok {
						e.TextBytes += len(t.Text)
					}
				}
				e.IsError = r.IsError
				if m, ok := r.StructuredContent.(map[string]any); ok {
					e.Status, _ = m["status"].(string)
				} else if b, merr := json.Marshal(r.StructuredContent); merr == nil {
					var m map[string]any
					if json.Unmarshal(b, &m) == nil {
						e.Status, _ = m["status"].(string)
					}
				}
			}
			if err != nil {
				e.IsError = true
			}
			mu.Lock()
			defer mu.Unlock()
			f, ferr := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
			if ferr != nil {
				log.Printf("trace: %v", ferr)
				return res, err
			}
			defer func() { _ = f.Close() }()
			_ = json.NewEncoder(f).Encode(e)
			return res, err
		}
	}
}
