package hc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

// fakeCore answers JSON-RPC requests on one end of a pipe.
type fakeCore struct {
	t       *testing.T
	handler func(method string, params map[string]any) (any, *struct{ kind, msg string })
	mu      sync.Mutex
	calls   []string
}

func (f *fakeCore) serve(conn net.Conn) {
	sc := bufio.NewScanner(conn)
	enc := json.NewEncoder(conn)
	var wmu sync.Mutex
	for sc.Scan() {
		var req struct {
			ID     string         `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			f.t.Errorf("bad request: %v", err)
			return
		}
		f.mu.Lock()
		f.calls = append(f.calls, req.Method)
		f.mu.Unlock()
		go func() {
			// A notification first, to check the client ignores it.
			wmu.Lock()
			_ = enc.Encode(map[string]any{"jsonrpc": "2.0", "method": "event", "params": map[string]any{}})
			wmu.Unlock()
			res, e := f.handler(req.Method, req.Params)
			out := map[string]any{"jsonrpc": "2.0", "id": req.ID}
			if e != nil {
				out["error"] = map[string]any{"code": -32000, "message": e.msg, "data": map[string]any{"kind": e.kind}}
			} else {
				out["result"] = res
			}
			wmu.Lock()
			_ = enc.Encode(out)
			wmu.Unlock()
		}()
	}
}

func newPair(t *testing.T, h func(string, map[string]any) (any, *struct{ kind, msg string })) (*Client, *fakeCore) {
	t.Helper()
	f := &fakeCore{t: t, handler: h}
	c := NewClient(func(context.Context) (io.ReadWriteCloser, error) {
		a, b := net.Pipe()
		go f.serve(b)
		return a, nil
	})
	t.Cleanup(func() { _ = c.Close() })
	return c, f
}

func TestClientCalls(t *testing.T) {
	release := make(chan struct{})
	c, f := newPair(t, func(m string, p map[string]any) (any, *struct{ kind, msg string }) {
		switch m {
		case "hello":
			return map[string]any{"generation": 1}, nil
		case "terminal.get":
			if p["terminal"] == "gone" {
				return nil, &struct{ kind, msg string }{"not_found", "not_found"}
			}
			return map[string]any{"address": "t1", "state": "live", "turn": 2,
				"status": map[string]any{"app": "claude-code", "state": "blocked", "kind": "permission"}}, nil
		case "terminal.wait":
			<-release
			return map[string]any{"ended": true, "reason": "status", "status": "done", "turn": 3}, nil
		case "terminal.send":
			return map[string]any{"started": true, "status": "idle", "turn": 2}, nil
		}
		return map[string]any{}, nil
	})
	ctx := context.Background()

	// A long wait must not hold up other calls on the same connection.
	waitDone := make(chan WaitResult, 1)
	go func() {
		r, err := c.Wait(ctx, "t1", "me", 30*time.Second)
		if err != nil {
			t.Error(err)
		}
		waitDone <- r
	}()
	time.Sleep(50 * time.Millisecond)

	tm, err := c.Get(ctx, "t1")
	if err != nil {
		t.Fatal(err)
	}
	if tm.Status.State != "blocked" || tm.Status.Kind != "permission" || tm.Turn != 2 {
		t.Fatalf("terminal = %+v", tm)
	}
	sr, err := c.Send(ctx, "t1", "hi", "me", false)
	if err != nil || sr.Started == nil || !*sr.Started || sr.Status.State != "idle" {
		t.Fatalf("send = %+v, %v", sr, err)
	}
	_, err = c.Get(ctx, "gone")
	if KindOf(err) != "not_found" {
		t.Fatalf("err = %v, kind %q", err, KindOf(err))
	}

	close(release)
	wr := <-waitDone
	if !wr.Ended || wr.Status.State != "done" || wr.Turn != 3 {
		t.Fatalf("wait = %+v", wr)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls[0] != "hello" {
		t.Errorf("first call = %q, want hello", f.calls[0])
	}
}

func TestClientUnavailable(t *testing.T) {
	c := NewClient(func(context.Context) (io.ReadWriteCloser, error) {
		return nil, errors.New("no socket")
	})
	_, err := c.Get(context.Background(), "t1")
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}

func TestClientReconnects(t *testing.T) {
	dials := 0
	var first net.Conn
	c := NewClient(func(context.Context) (io.ReadWriteCloser, error) {
		dials++
		a, b := net.Pipe()
		f := &fakeCore{t: t, handler: func(string, map[string]any) (any, *struct{ kind, msg string }) {
			return map[string]any{"address": "t1", "state": "live"}, nil
		}}
		go f.serve(b)
		if first == nil {
			first = b
		}
		return a, nil
	})
	defer func() { _ = c.Close() }()
	ctx := context.Background()
	if _, err := c.Get(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	_ = first.Close() // the core goes away
	// The broken connection fails once, then the client dials again.
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, err := c.Get(ctx, "t1")
		if err == nil {
			break
		}
		if !errors.Is(err, ErrUnavailable) {
			t.Fatalf("err = %v", err)
		}
		if time.Now().After(deadline) {
			t.Fatal("never reconnected")
		}
	}
	if dials != 2 {
		t.Fatalf("dials = %d, want 2", dials)
	}
}

func TestStatusUnmarshal(t *testing.T) {
	var s struct {
		A Status `json:"a"`
		B Status `json:"b"`
		C Status `json:"c"`
	}
	err := json.Unmarshal([]byte(`{"a":null,"b":"working","c":{"app":"claude-code","state":"idle"}}`), &s)
	if err != nil {
		t.Fatal(err)
	}
	if s.A.State != "" || s.B.State != "working" || s.C.State != "idle" || s.C.App != "claude-code" {
		t.Fatalf("%+v", s)
	}
}

func TestErrorString(t *testing.T) {
	e := &Error{Message: "gone", Kind: "not_found"}
	if e.Error() != "hc: gone (not_found)" {
		t.Fatal(e.Error())
	}
	if (&Error{Message: "x"}).Error() != "hc: x" {
		t.Fatal("plain")
	}
}

func TestFindBinaryEnv(t *testing.T) {
	t.Setenv("DELEGATE_HC_BIN", "/opt/hc")
	if p, err := FindBinary(); err != nil || p != "/opt/hc" {
		t.Fatalf("%q %v", p, err)
	}
}
