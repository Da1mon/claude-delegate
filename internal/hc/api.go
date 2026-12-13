package hc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"
)

// Status is a program's own status record (OSC 7501). The core reports it as
// an object in terminal records and as a bare word in wait/send results;
// both decode into this type.
type Status struct {
	App   string `json:"app,omitempty"`
	State string `json:"state"`
	Kind  string `json:"kind,omitempty"` // permission, question or auth (blocked only)
	Msg   string `json:"msg,omitempty"`
	Title string `json:"title,omitempty"`
}

// UnmarshalJSON accepts null, "idle" or {"state":"idle",...}.
func (s *Status) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if bytes.Equal(b, []byte("null")) {
		*s = Status{}
		return nil
	}
	if len(b) > 0 && b[0] == '"' {
		var w string
		if err := json.Unmarshal(b, &w); err != nil {
			return err
		}
		*s = Status{State: w}
		return nil
	}
	type plain Status
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*s = Status(p)
	return nil
}

// Terminal is one terminal's facts.
type Terminal struct {
	Address  string            `json:"address"`
	Name     string            `json:"name"`
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd"`
	State    string            `json:"state"` // live, finished, lost
	Status   Status            `json:"status"`
	Turn     uint64            `json:"turn"`
	ExitCode *int              `json:"exit_code"`
	Labels   map[string]string `json:"labels"`
	// StatusMs is when the program last reported a status: a new dialog
	// (blocked again) changes it.
	StatusMs *int64 `json:"status_ms"`
}

// RunParams are the parameters of terminal.run.
type RunParams struct {
	Argv     []string          `json:"argv"`
	Cwd      string            `json:"cwd,omitempty"`
	Name     string            `json:"name,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
	Labels   map[string]string `json:"labels,omitempty"`
	Keep     bool              `json:"keep,omitempty"`
	NoParent bool              `json:"no_parent,omitempty"`
	NoNotify bool              `json:"no_notify,omitempty"`
}

// SendResult is the result of terminal.send.
type SendResult struct {
	Started *bool  `json:"started"`
	Status  Status `json:"status"`
	Turn    uint64 `json:"turn"`
}

// WaitResult is the result of terminal.wait.
type WaitResult struct {
	Ended    bool   `json:"ended"`
	Reason   string `json:"reason"`
	Status   Status `json:"status"`
	Turn     uint64 `json:"turn"`
	ExitCode *int   `json:"exit_code"`
}

// ReadResult is the result of terminal.read.
type ReadResult struct {
	Text     string `json:"text"`
	Complete bool   `json:"complete"`
}

// API is what delegate needs from the core. *Client implements it; tests
// use a fake.
type API interface {
	Run(ctx context.Context, p RunParams) (Terminal, error)
	Get(ctx context.Context, terminal string) (Terminal, error)
	List(ctx context.Context) ([]Terminal, error)
	Send(ctx context.Context, terminal, text, caller string, force bool) (SendResult, error)
	Wait(ctx context.Context, terminal, caller string, timeout time.Duration) (WaitResult, error)
	Keys(ctx context.Context, terminal string, keys []string) error
	Read(ctx context.Context, terminal string, lines int) (ReadResult, error)
	Kill(ctx context.Context, terminal string) error
	Remove(ctx context.Context, terminal string) error
}

// ErrUnavailable means the core could not be reached.
var ErrUnavailable = errors.New("herdr core is not reachable")

// Dialer opens a fresh stream to the core.
type Dialer func(ctx context.Context) (io.ReadWriteCloser, error)

// Client is a reconnecting API client.
type Client struct {
	dial Dialer
	mu   sync.Mutex
	conn *Conn
}

// NewClient returns a client that dials lazily.
func NewClient(d Dialer) *Client { return &Client{dial: d} }

func (c *Client) get(ctx context.Context) (*Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn != nil {
		select {
		case <-c.conn.Done():
			c.conn = nil
		default:
			return c.conn, nil
		}
	}
	rwc, err := c.dial(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	conn := NewConn(rwc)
	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := conn.Call(hctx, "hello", map[string]any{"generation": ProtocolGeneration}, nil); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: hello: %w", ErrUnavailable, err)
	}
	c.conn = conn
	return conn, nil
}

func (c *Client) call(ctx context.Context, method string, params, out any) error {
	conn, err := c.get(ctx)
	if err != nil {
		return err
	}
	err = conn.Call(ctx, method, params, out)
	if errors.Is(err, ErrClosed) {
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil // dial afresh on the next call
		}
		c.mu.Unlock()
		return fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	return err
}

// Close closes the current connection, if any.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		return nil
	}
	err := c.conn.Close()
	c.conn = nil
	return err
}

// Run implements API.
func (c *Client) Run(ctx context.Context, p RunParams) (Terminal, error) {
	var t Terminal
	return t, c.call(ctx, "terminal.run", p, &t)
}

// Get implements API.
func (c *Client) Get(ctx context.Context, terminal string) (Terminal, error) {
	var t Terminal
	return t, c.call(ctx, "terminal.get", map[string]any{"terminal": terminal}, &t)
}

// List implements API.
func (c *Client) List(ctx context.Context) ([]Terminal, error) {
	var r struct {
		Terminals []Terminal `json:"terminals"`
	}
	err := c.call(ctx, "terminal.list", map[string]any{}, &r)
	return r.Terminals, err
}

// Send implements API.
func (c *Client) Send(ctx context.Context, terminal, text, caller string, force bool) (SendResult, error) {
	var r SendResult
	p := map[string]any{"terminal": terminal, "text": text, "caller": caller}
	if force {
		p["force"] = true
	}
	return r, c.call(ctx, "terminal.send", p, &r)
}

// Wait implements API. The core holds the call until the terminal stops
// working or the timeout passes (a check-in, Ended=false): no polling here.
func (c *Client) Wait(ctx context.Context, terminal, caller string, timeout time.Duration) (WaitResult, error) {
	var r WaitResult
	p := map[string]any{"terminal": terminal, "caller": caller, "timeout": timeout.Seconds()}
	return r, c.call(ctx, "terminal.wait", p, &r)
}

// Keys implements API.
func (c *Client) Keys(ctx context.Context, terminal string, keys []string) error {
	return c.call(ctx, "terminal.keys", map[string]any{"terminal": terminal, "keys": keys}, nil)
}

// Read implements API.
func (c *Client) Read(ctx context.Context, terminal string, lines int) (ReadResult, error) {
	var r ReadResult
	return r, c.call(ctx, "terminal.read", map[string]any{"terminal": terminal, "lines": lines}, &r)
}

// Kill implements API.
func (c *Client) Kill(ctx context.Context, terminal string) error {
	return c.call(ctx, "terminal.kill", map[string]any{"terminal": terminal}, nil)
}

// Remove implements API.
func (c *Client) Remove(ctx context.Context, terminal string) error {
	return c.call(ctx, "terminal.rm", map[string]any{"terminal": terminal}, nil)
}

// FindBinary locates the hc binary: $DELEGATE_HC_BIN, then PATH, then the
// default install location. Claude Desktop starts MCP servers with a short
// PATH, so the fallback matters.
func FindBinary() (string, error) {
	if p := os.Getenv("DELEGATE_HC_BIN"); p != "" {
		return p, nil
	}
	for _, name := range []string{"hc", "herdr-core"} {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range []string{"hc", "herdr-core"} {
			p := filepath.Join(home, ".local", "bin", name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p, nil
			}
		}
	}
	return "", errors.New("hc (Herdr Core) not found: install Herdr or set DELEGATE_HC_BIN")
}

// CommandDialer dials the core by running `<bin> connect`.
func CommandDialer(bin string) Dialer {
	return func(_ context.Context) (io.ReadWriteCloser, error) {
		// The process must outlive the dialing request, so it is not tied
		// to ctx; Close ends it.
		cmd := exec.Command(bin, "connect")
		stdin, err := cmd.StdinPipe()
		if err != nil {
			return nil, err
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		cmd.Stderr = os.Stderr // shows up in the MCP client's server log
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return &cmdStream{cmd: cmd, w: stdin, r: stdout}, nil
	}
}

type cmdStream struct {
	cmd  *exec.Cmd
	w    io.WriteCloser
	r    io.ReadCloser
	once sync.Once
}

func (s *cmdStream) Read(p []byte) (int, error)  { return s.r.Read(p) }
func (s *cmdStream) Write(p []byte) (int, error) { return s.w.Write(p) }
func (s *cmdStream) Close() error {
	s.once.Do(func() {
		_ = s.w.Close()
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		_ = s.cmd.Wait()
	})
	return nil
}
