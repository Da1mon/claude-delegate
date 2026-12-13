package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Da1mon/claude-delegate/internal/delegate"
	"github.com/Da1mon/claude-delegate/internal/readonly"
)

// Exit codes of `delegate wait`.
const (
	exitDone    = 0
	exitFailed  = 1 // error, dead, a tool error, or the task did not start
	exitUsage   = 2
	exitBlocked = 3
	exitTimeout = 4
	exitInterim = 5
	exitStalled = 6
)

// waiter is what cmdWait needs from the service.
type waiter interface {
	Wait(ctx context.Context, id string, timeout time.Duration, maxChars int) (delegate.WaitResult, error)
}

// cmdWait waits for a worker's task outside MCP. An MCP call must return
// within a minute, so the wait tool answers "timeout" every 50 s and the
// orchestrator calls it again, paying tokens for each round. A Claude Code
// session can instead run this command in the background: it holds the
// same event-driven wait in a loop and prints the final answer once.
func cmdWait(args []string) int {
	fs := flag.NewFlagSet("wait", flag.ContinueOnError)
	worker := fs.String("worker", "", "the worker's name (list_workers)")
	timeout := fs.Duration("timeout", 2*time.Hour, "give up after this long (e.g. 30m, 2h)")
	maxChars := fs.Int("max-chars", 0, "cap on the answer included (default 8000)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if *worker == "" && fs.NArg() == 1 {
		*worker = fs.Arg(0)
	}
	if *worker == "" || *timeout <= 0 {
		fmt.Fprintln(os.Stderr, "usage: delegate wait --worker NAME [--timeout 2h] [--max-chars N]")
		return exitUsage
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	svc, closeSvc, err := newService()
	if err != nil {
		return fail(err)
	}
	defer closeSvc()
	return waitLoop(ctx, svc, *worker, *timeout, *maxChars, os.Stdout)
}

// waitLoop calls Wait until the status is not timeout or the time is up,
// prints the last answer as JSON and returns the exit code for it.
func waitLoop(ctx context.Context, svc waiter, worker string, timeout time.Duration, maxChars int, out io.Writer) int {
	deadline := time.Now().Add(timeout)
	for {
		step := min(delegate.MaxWait, time.Until(deadline))
		r, err := svc.Wait(ctx, worker, max(step, time.Second), maxChars)
		if err != nil {
			if ctx.Err() == nil {
				printJSON(out, errorJSON(err))
			}
			return exitFailed
		}
		if r.Status == delegate.StatusTimeout && time.Now().Before(deadline) {
			continue
		}
		printJSON(out, r)
		return exitCode(r)
	}
}

func printJSON(out io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	_, _ = fmt.Fprintln(out, string(b))
}

// errorJSON is a tool error as the MCP tools report it: {code, message, hint}.
func errorJSON(err error) any {
	var de *delegate.Error
	if errors.As(err, &de) {
		return map[string]any{"error": de}
	}
	return map[string]any{"error": map[string]string{"code": delegate.CodeInternal, "message": err.Error()}}
}

func exitCode(r delegate.WaitResult) int {
	switch r.Status {
	case delegate.StatusDone:
		if r.Result != nil && r.Result.Interim {
			return exitInterim
		}
		return exitDone
	case delegate.StatusBlocked:
		return exitBlocked
	case delegate.StatusTimeout:
		return exitTimeout
	case delegate.StatusStalled:
		return exitStalled
	case delegate.StatusIdle:
		if r.TaskID == 0 {
			return exitDone // ready: startup finished or nothing to wait for
		}
		return exitFailed // the task did not start
	}
	return exitFailed
}

// cmdHook runs a hook for workers. Claude Code passes the hook input on
// stdin; the decision goes to stdout.
func cmdHook(args []string) int {
	if len(args) != 1 || args[0] != "read-only" {
		fmt.Fprintln(os.Stderr, "usage: delegate hook read-only  (reads a PreToolUse hook input on stdin)")
		return exitUsage
	}
	if err := readonly.Run(os.Stdin, os.Stdout, os.Getenv("CLAUDE_PROJECT_DIR")); err != nil {
		// Exit 2 makes Claude Code block the call: the hook fails closed.
		fmt.Fprintln(os.Stderr, "delegate hook read-only failed, so the call is refused:", err)
		return exitUsage
	}
	return 0
}
