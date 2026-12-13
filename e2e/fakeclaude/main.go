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
//     mentions "git push", and shows a menu without Yes (blocked,
//     kind=question) when it mentions "pick one". As in Claude Code, option
//     1 starts highlighted, the arrows move the highlight, Enter confirms
//     it and Esc declines; a digit alone does nothing, and keys in the
//     first 0.7 s of a dialog are ignored. A declined prompt
//     ends the turn with Claude Code's interrupt note and no answer;
//   - ends its turn with a background command still running when the prompt
//     mentions "in the background" (an interim answer), then goes on when
//     the command "ends" and writes the final answer;
//   - hangs (idle, writes nothing) when the prompt mentions "hang";
//   - reports growing context usage (1000 cached tokens more per turn);
//   - records its command line in $CLAUDE_CONFIG_DIR/fake-argv/<session>.json,
//     so tests can check the flags delegate passed.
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
	if err := recordArgs(sessionID, args); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude:", err)
	}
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

// recordArgs writes the command line delegate started the fake with.
func recordArgs(session string, args []string) error {
	dir := filepath.Join(claudeDir(), "fake-argv")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(args)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, filepath.Base(session)+".json"), b, 0o600) //nolint:gosec // a test helper, its own folder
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
	switch {
	case strings.Contains(prompt, "hang"):
		// A live claude with a blank screen: idle, and no answer anywhere.
		return nil
	case strings.Contains(prompt, "in the background"):
		return f.background(prompt, delay, start)
	case strings.Contains(prompt, "pick one"):
		status("blocked", "kind=question")
		out("\nWhich one?\n❯ 1. Alpha\n  2. Beta\n")
		choice, err := f.choose(2)
		if err != nil {
			return err
		}
		if choice == 0 {
			return f.declined(prompt)
		}
		status("working")
		answer = fmt.Sprintf("FAKE-RESULT: picked option %d", choice)
	case strings.Contains(prompt, "git push"):
		status("blocked", "kind=permission")
		out("\nBash command\n\n  git push origin main\n\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n\nesc to cancel\n")
		choice, err := f.choose(2)
		if err != nil {
			return err
		}
		if choice != 1 {
			return f.declined(prompt)
		}
		status("working")
		answer = "FAKE-RESULT: git push allowed, exit code 0"
	}
	out("\n%s\n", answer)
	return f.writeTurn(prompt, answer, time.Since(start))
}

// inputGuard is how long a new dialog ignores keys, as Claude Code's
// permission dialogs do, so that typing does not answer them by accident.
const inputGuard = 700 * time.Millisecond

// choose runs a menu of n options: option 1 starts highlighted, up and down
// move the highlight, Enter returns it, Esc returns 0. Other keys, digits
// included, do nothing, and so does every key in the first inputGuard.
func (f *fake) choose(n int) (int, error) {
	h := 1
	shown := time.Now()
	for {
		c, err := f.in.ReadByte()
		if err != nil {
			return 0, err
		}
		if time.Since(shown) < inputGuard {
			for f.in.Buffered() > 0 { // the rest of the key, too
				_, _ = f.in.ReadByte()
			}
			continue
		}
		switch c {
		case '\r', '\n':
			return h, nil
		case 0x1b:
			if f.in.Buffered() == 0 {
				return 0, nil // a lone Esc
			}
			next, _ := f.in.ReadByte()
			if next != '[' && next != 'O' {
				return 0, nil
			}
			final, err := f.in.ReadByte()
			if err != nil {
				return 0, err
			}
			switch {
			case final == 'A' && h > 1:
				h--
			case final == 'B' && h < n:
				h++
			}
		}
	}
}

// declined ends the turn the way Claude Code does after Esc on a prompt:
// the rejected call, the interrupt note, no answer and no turn_duration.
func (f *fake) declined(prompt string) error {
	out("\n  ⎿  Interrupted · What should Claude do instead?\n")
	cwd, _ := os.Getwd()
	f.turns++
	tool := fmt.Sprintf("toolu_no_%d", f.turns)
	return f.write([]any{
		map[string]any{"type": "user", "sessionId": f.session, "cwd": cwd,
			"message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_" + tool, "role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": tool, "name": "Bash",
				"input": map[string]any{"command": "git push origin main"}}},
			"usage": f.usage()}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": tool,
				"content": "The user doesn't want to proceed with this tool use. The tool use was rejected."}}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user for tool use]"}}}},
	})
}

// background writes a turn that starts a command in the background and ends
// with an interim answer, waits (idle) while the command "runs", then gets
// the task-notification, works again and writes the final answer.
func (f *fake) background(prompt string, delay time.Duration, start time.Time) error {
	f.turns++
	tool := fmt.Sprintf("toolu_bg_%d", f.turns)
	task := fmt.Sprintf("bgtask%d", f.turns)
	cwd, _ := os.Getwd()
	recs := []any{
		map[string]any{"type": "user", "sessionId": f.session, "cwd": cwd,
			"message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_" + tool, "role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": tool, "name": "Bash",
				"input": map[string]any{"command": "sleep 3; echo built", "description": "Build in the background", "run_in_background": true}}},
			"usage": f.usage()}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": tool,
				"content": "Command running in background with ID: " + task + ". You will be notified when it completes."}}},
			"toolUseResult": map[string]any{"backgroundTaskId": task}},
		map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_i_" + tool, "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": "FAKE-INTERIM: started the build"}},
			"usage":   f.usage()}},
		map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": time.Since(start).Milliseconds()},
	}
	if err := f.write(recs); err != nil {
		return err
	}
	out("\nFAKE-INTERIM: started the build\n\n> ")
	status("idle")
	time.Sleep(3 * delay) // the background command runs; the session is idle
	status("working")
	out("\n● Background command completed\n")
	time.Sleep(delay)
	final := "FAKE-RESULT: the build finished"
	recs = []any{
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": "<task-notification>\n<task-id>" + task + "</task-id>\n<tool-use-id>" + tool +
				"</tool-use-id>\n<status>completed</status>\n</task-notification>"}},
		map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_f_" + tool, "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": final}},
			"usage":   f.usage()}},
		map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": delay.Milliseconds()},
	}
	out("\n%s\n", final)
	return f.write(recs)
}

// usage is a response's usage: the context grows by 1000 tokens a turn.
func (f *fake) usage() map[string]any {
	return map[string]any{"input_tokens": 12, "cache_read_input_tokens": 1000 * f.turns, "output_tokens": 30}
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
	cwd, _ := os.Getwd()
	f.turns++
	tool := fmt.Sprintf("toolu_fake_%d", f.turns)
	return f.write([]any{
		map[string]any{"type": "user", "sessionId": f.session, "cwd": cwd,
			"message": map[string]any{"role": "user", "content": prompt}},
		map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_" + tool, "role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": tool, "name": "REPL",
				"input": map[string]any{"code": "await $`ls`.text()"}}},
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 20}}},
		map[string]any{"type": "user", "message": map[string]any{"role": "user",
			"content": []any{map[string]any{"type": "tool_result", "tool_use_id": tool, "content": "ok"}}}},
		map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_a_" + tool, "role": "assistant",
			"content": []any{map[string]any{"type": "text", "text": answer}},
			"usage":   f.usage()}},
		map[string]any{"type": "system", "subtype": "turn_duration", "durationMs": took.Milliseconds()},
	})
}

// write appends records to the session's transcript.
func (f *fake) write(records []any) error {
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
	enc := json.NewEncoder(file)
	for _, r := range records {
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	return nil
}
