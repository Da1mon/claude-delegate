package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Da1mon/claude-delegate/internal/delegate"
)

// scripted answers Wait from a list, then repeats the last answer.
type scripted struct {
	answers []delegate.WaitResult
	err     error
	calls   int
	maxStep time.Duration
}

func (s *scripted) Wait(_ context.Context, _ string, timeout time.Duration, _ int) (delegate.WaitResult, error) {
	s.calls++
	s.maxStep = max(s.maxStep, timeout)
	if s.err != nil {
		return delegate.WaitResult{}, s.err
	}
	i := min(s.calls-1, len(s.answers)-1)
	return s.answers[i], nil
}

func TestWaitLoop(t *testing.T) {
	timeout := delegate.WaitResult{Status: delegate.StatusTimeout}
	done := delegate.WaitResult{Worker: "w", TaskID: 2, Status: delegate.StatusDone, Result: &delegate.Result{Answer: "ok", Finished: true}}
	interim := delegate.WaitResult{Status: delegate.StatusDone, TaskID: 2, Result: &delegate.Result{Interim: true}}
	cases := []struct {
		name    string
		answers []delegate.WaitResult
		code    int
		calls   int
	}{
		{"timeouts then done", []delegate.WaitResult{timeout, timeout, done}, exitDone, 3},
		{"blocked", []delegate.WaitResult{timeout, {Status: delegate.StatusBlocked}}, exitBlocked, 2},
		{"interim", []delegate.WaitResult{interim}, exitInterim, 1},
		{"stalled", []delegate.WaitResult{{Status: delegate.StatusStalled}}, exitStalled, 1},
		{"dead", []delegate.WaitResult{{Status: delegate.StatusDead}}, exitFailed, 1},
		{"error", []delegate.WaitResult{{Status: delegate.StatusError}}, exitFailed, 1},
		{"ready after startup", []delegate.WaitResult{{Status: delegate.StatusIdle}}, exitDone, 1},
		{"task did not start", []delegate.WaitResult{{Status: delegate.StatusIdle, TaskID: 3}}, exitFailed, 1},
	}
	for _, c := range cases {
		s := &scripted{answers: c.answers}
		var out bytes.Buffer
		code := waitLoop(context.Background(), s, "w", time.Hour, 0, &out)
		if code != c.code || s.calls != c.calls {
			t.Errorf("%s: code %d (want %d), calls %d (want %d)", c.name, code, c.code, s.calls, c.calls)
		}
		var got delegate.WaitResult
		if err := json.Unmarshal(out.Bytes(), &got); err != nil || got.Status != c.answers[len(c.answers)-1].Status {
			t.Errorf("%s: printed %q (%v)", c.name, out.String(), err)
		}
		if s.maxStep > delegate.MaxWait {
			t.Errorf("%s: one step waited %v, more than %v", c.name, s.maxStep, delegate.MaxWait)
		}
	}
}

func TestWaitLoopGivesUp(t *testing.T) {
	s := &scripted{answers: []delegate.WaitResult{{Status: delegate.StatusTimeout}}}
	var out bytes.Buffer
	if code := waitLoop(context.Background(), s, "w", time.Millisecond, 0, &out); code != exitTimeout {
		t.Fatalf("code = %d", code)
	}
	if !strings.Contains(out.String(), `"status": "timeout"`) {
		t.Fatalf("out = %s", out.String())
	}
}

func TestWaitLoopErrors(t *testing.T) {
	s := &scripted{err: &delegate.Error{Code: delegate.CodeWorkerNotFound, Message: "no worker", Hint: "list_workers"}}
	var out bytes.Buffer
	if code := waitLoop(context.Background(), s, "w", time.Hour, 0, &out); code != exitFailed {
		t.Fatalf("code = %d", code)
	}
	if !strings.Contains(out.String(), `"code": "worker_not_found"`) {
		t.Fatalf("out = %s", out.String())
	}
	out.Reset()
	s.err = errors.New("boom")
	waitLoop(context.Background(), s, "w", time.Hour, 0, &out)
	if !strings.Contains(out.String(), `"code": "internal"`) {
		t.Fatalf("out = %s", out.String())
	}
	// Interrupted (SIGINT): nothing printed.
	out.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.err = context.Canceled
	if code := waitLoop(ctx, s, "w", time.Hour, 0, &out); code != exitFailed || out.Len() != 0 {
		t.Fatalf("canceled: code %d, out %q", code, out.String())
	}
}

func TestCmdWaitUsage(t *testing.T) {
	for _, args := range [][]string{{}, {"--timeout", "-1s", "--worker", "w"}, {"--nope"}} {
		if code := cmdWait(args); code != exitUsage {
			t.Errorf("%v: code %d", args, code)
		}
	}
	if code := cmdHook([]string{"other"}); code != exitUsage {
		t.Errorf("hook other: %d", code)
	}
}
