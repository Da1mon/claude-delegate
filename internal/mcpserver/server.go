// Package mcpserver exposes the delegate service as MCP tools.
package mcpserver

import (
	"context"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Da1mon/claude-delegate/internal/delegate"
)

// Instructions tell the orchestrating model how to use the tools.
const Instructions = `delegate runs Claude Code workers with Code Mode in persistent Herdr Core terminals, one per project.
Use it for heavy work on local files and code: the worker does the work and returns only the result, so your context stays small.
Flow: start_worker(project_dir) -> send_task(worker, prompt) -> wait(worker) until status is done (the result comes with it) -> optionally get_result.
wait returns within at most 50 s; on "timeout" just call wait again. On "blocked" read question/screen and answer with respond, or ask the user.
Give each task a precise scope and ask for a short report. Workers keep their session between tasks.`

// New builds the MCP server.
func New(svc *delegate.Service, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "delegate", Title: "Claude Code delegate", Version: version},
		&mcp.ServerOptions{Instructions: Instructions})

	f, t := false, true
	readOnly := &mcp.ToolAnnotations{ReadOnlyHint: true}
	acting := &mcp.ToolAnnotations{DestructiveHint: &f, OpenWorldHint: &f}

	mcp.AddTool(s, &mcp.Tool{
		Name:        "list_workers",
		Description: "List workers (one interactive Claude Code session per project) with their status: idle, working, done, blocked, error, dead, starting.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, ListOut, error) {
		ws, err := svc.List(ctx)
		return nil, ListOut{Workers: ws}, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "start_worker",
		Description: "Start an interactive Claude Code worker with Code Mode in project_dir and wait until it is ready " +
			"(up to ~90 s). Returns the worker handle to pass to the other tools. Fails with code_mode_unavailable if Code Mode does not come up.",
		Annotations: acting,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in StartIn) (*mcp.CallToolResult, delegate.WorkerInfo, error) {
		wi, err := svc.Start(ctx, delegate.StartParams{
			ProjectDir: in.ProjectDir, Name: in.Name, Model: in.Model, PermissionMode: in.PermissionMode,
		})
		return nil, wi, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "send_task",
		Description: "Send a task (a prompt) to an idle worker. Returns task_id at once; then call wait.",
		Annotations: acting,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in SendIn) (*mcp.CallToolResult, delegate.SendResult, error) {
		r, err := svc.Send(ctx, in.Worker, in.Prompt)
		return nil, r, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "wait",
		Description: "Wait for the worker's current task, event-driven, for at most timeout_s (1-50, default 45). " +
			"Status: done (result included), blocked (question and screen included; answer with respond), timeout (call wait again), error, dead, idle (task did not start).",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in WaitIn) (*mcp.CallToolResult, delegate.WaitResult, error) {
		r, err := svc.Wait(ctx, in.Worker, time.Duration(in.TimeoutS)*time.Second, in.MaxChars)
		return nil, r, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "get_result",
		Description: "Read a task's result from the worker's transcript: final answer, whether Code Mode was used, tool calls, tokens. task_id defaults to the last task.",
		Annotations: readOnly,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ResultIn) (*mcp.CallToolResult, delegate.Result, error) {
		r, err := svc.Result(ctx, in.Worker, in.TaskID, in.MaxChars)
		return nil, r, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name: "respond",
		Description: "Answer a blocked worker: answer = yes (first option), no (cancel), a digit (that option) or free text; " +
			"or keys = raw key names (enter, esc, up, down, 1...).",
		Annotations: acting,
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in RespondIn) (*mcp.CallToolResult, delegate.RespondResult, error) {
		r, err := svc.Respond(ctx, in.Worker, in.Answer, in.Keys)
		return nil, r, err
	})

	mcp.AddTool(s, &mcp.Tool{
		Name:        "stop_worker",
		Description: "Stop a worker and forget its handle. The conversation stays on disk; the answer says how to resume it by hand.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: &t, OpenWorldHint: &f},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in WorkerIn) (*mcp.CallToolResult, delegate.StopResult, error) {
		r, err := svc.Stop(ctx, in.Worker)
		return nil, r, err
	})

	return s
}

// ListOut is list_workers' answer.
type ListOut struct {
	Workers []delegate.WorkerInfo `json:"workers"`
}

// StartIn is start_worker's input.
type StartIn struct {
	ProjectDir     string `json:"project_dir" jsonschema:"absolute path of the project folder"`
	Name           string `json:"name,omitempty" jsonschema:"worker name (a-z 0-9 - _); default: the folder name"`
	Model          string `json:"model,omitempty" jsonschema:"full model id, default claude-opus-5-5 (Code Mode needs a full 5.5 or Fable 5.2 id)"`
	PermissionMode string `json:"permission_mode,omitempty" jsonschema:"auto (default), acceptEdits, default or plan"`
}

// SendIn is send_task's input.
type SendIn struct {
	Worker string `json:"worker" jsonschema:"worker handle from start_worker"`
	Prompt string `json:"prompt" jsonschema:"the task, with a precise scope and the expected report format"`
}

// WaitIn is wait's input.
type WaitIn struct {
	Worker   string `json:"worker" jsonschema:"worker handle"`
	TimeoutS int    `json:"timeout_s,omitempty" jsonschema:"seconds to wait, 1-50, default 45"`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"cap on the included answer, default 8000"`
}

// ResultIn is get_result's input.
type ResultIn struct {
	Worker   string `json:"worker" jsonschema:"worker handle"`
	TaskID   int    `json:"task_id,omitempty" jsonschema:"task id from send_task; default the last task"`
	MaxChars int    `json:"max_chars,omitempty" jsonschema:"cap on the answer, default 8000"`
}

// RespondIn is respond's input.
type RespondIn struct {
	Worker string   `json:"worker" jsonschema:"worker handle"`
	Answer string   `json:"answer,omitempty" jsonschema:"yes, no, an option number or free text"`
	Keys   []string `json:"keys,omitempty" jsonschema:"raw key names instead of answer, e.g. [\"down\",\"enter\"]"`
}

// WorkerIn names a worker.
type WorkerIn struct {
	Worker string `json:"worker" jsonschema:"worker handle"`
}
