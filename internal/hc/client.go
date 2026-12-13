// Package hc is a small JSON-RPC 2.0 client for Herdr Core (`hc`), the
// terminal runtime that hosts the interactive Claude Code workers.
//
// The core speaks newline-delimited JSON-RPC on stdin/stdout of `hc connect`
// (and on its unix socket). One connection carries many concurrent requests:
// responses are matched by id, notifications are ignored.
package hc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// ProtocolGeneration is the hc protocol generation this client speaks.
const ProtocolGeneration = 1

// Error is an error returned by the core. Kind is the stable `data.kind`.
type Error struct {
	Code    int
	Message string
	Kind    string
}

func (e *Error) Error() string {
	if e.Kind != "" {
		return fmt.Sprintf("hc: %s (%s)", e.Message, e.Kind)
	}
	return "hc: " + e.Message
}

// ErrClosed is returned for calls on a connection that has gone away.
var ErrClosed = errors.New("hc: connection closed")

// KindOf returns the core's error kind for err, or "".
func KindOf(err error) string {
	var he *Error
	if errors.As(err, &he) {
		return he.Kind
	}
	return ""
}

type wireRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type wireResponse struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    struct {
			Kind string `json:"kind"`
		} `json:"data"`
	} `json:"error"`
}

// Conn is one JSON-RPC connection to the core.
type Conn struct {
	rwc io.ReadWriteCloser

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  uint64
	pending map[string]chan wireResponse
	err     error
	done    chan struct{}
}

// NewConn starts reading responses from rwc.
func NewConn(rwc io.ReadWriteCloser) *Conn {
	c := &Conn{rwc: rwc, pending: map[string]chan wireResponse{}, done: make(chan struct{})}
	go c.readLoop()
	return c
}

func (c *Conn) readLoop() {
	sc := bufio.NewScanner(c.rwc)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	for sc.Scan() {
		var r wireResponse
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil || len(r.ID) == 0 || string(r.ID) == "null" {
			continue // notification or noise
		}
		id := string(r.ID)
		if s, err := strconv.Unquote(id); err == nil {
			id = s
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- r
		}
	}
	err := sc.Err()
	if err == nil {
		err = ErrClosed
	}
	c.mu.Lock()
	c.err = err
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
	close(c.done)
}

// Done is closed once the connection has stopped reading.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Close closes the underlying stream.
func (c *Conn) Close() error { return c.rwc.Close() }

// Call sends method with params and decodes the result into out (may be nil).
func (c *Conn) Call(ctx context.Context, method string, params, out any) error {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return ErrClosed
	}
	c.nextID++
	id := "d" + strconv.FormatUint(c.nextID, 10)
	ch := make(chan wireResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	if params == nil {
		params = struct{}{}
	}
	b, err := json.Marshal(wireRequest{JSONRPC: "2.0", ID: id, Method: method, Params: params})
	if err != nil {
		c.forget(id)
		return err
	}
	b = append(b, '\n')
	c.writeMu.Lock()
	_, err = c.rwc.Write(b)
	c.writeMu.Unlock()
	if err != nil {
		c.forget(id)
		_ = c.rwc.Close() // a broken stream: let the client dial again
		return fmt.Errorf("%w: write: %w", ErrClosed, err)
	}

	select {
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	case r, ok := <-ch:
		if !ok {
			return ErrClosed
		}
		if r.Error != nil {
			return &Error{Code: r.Error.Code, Message: r.Error.Message, Kind: r.Error.Data.Kind}
		}
		if out == nil || len(r.Result) == 0 {
			return nil
		}
		if err := json.Unmarshal(r.Result, out); err != nil {
			return fmt.Errorf("hc: decode %s result: %w", method, err)
		}
		return nil
	}
}

func (c *Conn) forget(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}
