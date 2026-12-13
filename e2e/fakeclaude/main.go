// Command fakeclaude stands in for an interactive Claude Code session in the
// sandbox tests, so the whole delegate flow runs without a model or an API
// key. It does what delegate relies on and nothing more:
//
//   - prints the folder-trust dialog and the Code Mode line on startup;
//   - reports its state to Herdr Core with OSC 7501 (idle, working, blocked);
//   - reads each pasted prompt from a raw terminal, up to Enter;
//   - writes a canned turn to ~/.claude/projects/<slug>/<session-id>.jsonl,
//     with one REPL tool call, so the result reads as Code Mode;
//   - asks for permission (blocked, kind=permission) when the prompt
//     mentions "git push": "1" allows it, Esc declines.
//
// Environment: CLAUDE_CONFIG_DIR (default ~/.claude), FAKE_CLAUDE_DELAY
// (how long a task "works", default 1s), FAKE_CLAUDE_TRUST=0 skips the trust
// dialog.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Version is above delegate's minimum, so `delegate doctor` passes.
const Version = "2.1.999"

func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "--version" || args[0] == "-v") {
		fmt.Println(Version + " (Claude Code, fake)")
		return
	}
	sessionID := flagValue(args, "--session-id")
	if sessionID == "" {
		sessionID = "fake-session"
	}
	f := &fake{in: bufio.NewReader(os.Stdin), session: sessionID}
	restore := rawTTY()
	err := f.run()
	restore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
		os.Exit(1)
	}
}

func flagValue(args []string, name string) string {
	for i, a := range args {
		if a == name && i+1 < len(args) {
			return args[i+1]
		}
		if strings.HasPrefix(a, name+"=") {
			return strings.TrimPrefix(a, name+"=")
		}
	}
	return ""
}

// rawTTY turns off line buffering and echo, as Claude Code's TUI does, so a
// single key such as "1" arrives without Enter.
func rawTTY() func() {
	run := func(arg ...string) error {
		cmd := exec.Command("stty", arg...)
		cmd.Stdin = os.Stdin
		return cmd.Run()
	}
	if err := run("raw", "-echo"); err != nil {
		return func() {}
	}
	return func() { _ = run("sane") }
}

type fake struct {
	in      *bufio.Reader
	session string
	turns   int
}

// out writes to the terminal; in raw mode a newline needs a carriage return.
func out(format string, a ...any) {
	s := fmt.Sprintf(format, a...)
	fmt.Print(strings.ReplaceAll(s, "\n", "\r\n"))
}

// status reports a state to Herdr Core (OSC 7501).
func status(state string, extra ...string) {
	fields := append([]string{"state=" + state, "app=claude"}, extra...)
	fmt.Printf("\x1b]7501;%s\x1b\\", strings.Join(fields, ":"))
}

func (f *fake) run() error {
	out("Claude Code %s (fake)\n", Version)
	if os.Getenv("FAKE_CLAUDE_TRUST") != "0" {
		out("Do you trust the files in this folder?\n\n  1. No, exit\n  2. Yes, I trust this folder\n\nEnter to confirm\n")
		if err := f.until('\r'); err != nil {
			return err
		}
	}
	out("\n✻ Code Mode (experimental) is on\n\n> ")
	status("idle")
	for {
		prompt, err := f.readLine()
		if err != nil {
			return nil // the terminal closed: exit like claude does
		}
		prompt = strings.TrimSpace(prompt)
		if prompt == "" {
			continue
		}
		if err := f.task(prompt); err != nil {
			return err
		}
		out("\n> ")
		status("idle")
	}
}

// until reads keys up to the given byte, skipping escape sequences.
func (f *fake) until(stop byte) error {
	for {
		b, err := f.in.ReadByte()
		if err != nil {
			return err
		}
		if b == 0x1b {
			f.skipEscape()
			continue
		}
		if b == stop || (stop == '\r' && b == '\n') {
			return nil
		}
	}
}

// skipEscape consumes the rest of a CSI/SS3 sequence after ESC.
func (f *fake) skipEscape() {
	b, err := f.in.ReadByte()
	if err != nil || (b != '[' && b != 'O') {
		return
	}
	for {
		b, err := f.in.ReadByte()
		if err != nil || (b >= 0x40 && b <= 0x7e) {
			return
		}
	}
}

// readLine reads a pasted prompt up to Enter, dropping bracketed-paste
// markers and other escape sequences.
func (f *fake) readLine() (string, error) {
	var b strings.Builder
	for {
		c, err := f.in.ReadByte()
		if err != nil {
			return "", err
		}
		switch c {
		case 0x1b:
			f.skipEscape()
		case '\r', '\n':
			return b.String(), nil
		case 0x7f, 0x08:
			s := []rune(b.String())
			if len(s) > 0 {
				b.Reset()
				b.WriteString(string(s[:len(s)-1]))
			}
		default:
			b.WriteByte(c)
		}
	}
}

func (f *fake) task(prompt string) error {
	start := time.Now()
	status("working")
	out("\n● Working on it…\n")
	delay := time.Second
	if d, err := time.ParseDuration(os.Getenv("FAKE_CLAUDE_DELAY")); err == nil {
		delay = d
	}
	time.Sleep(delay)

	answer := "FAKE-RESULT: " + prompt
	if strings.Contains(prompt, "git push") {
		status("blocked", "kind=permission")
		out("\nBash command\n\n  git push origin main\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No, and tell Claude what to do differently (esc)\n")
		allowed, err := f.permission()
		if err != nil {
			return err
		}
		status("working")
		if allowed {
			answer = "FAKE-RESULT: git push allowed, exit code 0"
		} else {
			answer = "FAKE-RESULT: git push was declined"
		}
	}
	out("\n%s\n", answer)
	return f.writeTurn(prompt, answer, time.Since(start))
}

// permission waits for "1" (allow) or Esc / "2" (decline).
func (f *fake) permission() (bool, error) {
	for {
		c, err := f.in.ReadByte()
		if err != nil {
			return false, err
		}
		switch c {
		case '1', 'y':
			return true, nil
		case '2', 'n':
			return false, nil
		case 0x1b:
			// A lone Esc declines; an arrow key is a sequence and is skipped.
			if f.in.Buffered() > 0 {
				if next, _ := f.in.Peek(1); len(next) == 1 && (next[0] == '[' || next[0] == 'O') {
					f.skipEscape()
					continue
				}
			}
			return false, nil
		}
	}
}

func claudeDir() string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude")
}

// slug is Claude Code's project folder name: every character other than an
// ASCII letter or digit becomes '-'.
func slug(dir string) string {
	var b strings.Builder
	for _, r := range dir {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// writeTurn appends one finished turn in Claude Code's transcript format.
func (f *fake) writeTurn(prompt, answer string, took time.Duration) error {
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	dir := filepath.Join(claudeDir(), "projects", slug(cwd))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dir, filepath.Base(f.session)+".jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // a test helper writing its own transcript
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	f.turns++
	tool := fmt.Sprintf("toolu_fake_%d", f.turns)
	records := []any{
		map[string]any{"type": "user", "sessionId": f.session, "cwd": cwd,
			"message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": tool, "name": "REPL",
				"input": map[string]any{"code": "await $`ls`.text()"}}},
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 20}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": tool, "content": "ok"}}}},
		map[string]any{"type": "assistant", "message": map[string]any{"role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": answer}},
			"usage":   map[string]any{"input_tokens": 12, "output_tokens": 30}}},
		map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": took.Milliseconds()},
	}
	enc := json.NewEncoder(file)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}
