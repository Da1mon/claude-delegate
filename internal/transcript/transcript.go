// Package transcript reads Claude Code session transcripts
// (~/.claude/projects/<project-slug>/<session-id>.jsonl) and extracts the
// result of one task: the final answer plus a few counters.
package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ProjectSlug turns an absolute project path into Claude Code's directory
// name under ~/.claude/projects: every UTF-16 code unit other than an ASCII
// letter or digit becomes '-' (as JavaScript's /[^a-zA-Z0-9]/g does).
func ProjectSlug(dir string) string {
	var b strings.Builder
	for _, r := range dir {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("--") // a surrogate pair is two code units
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// Path returns the transcript path for a session. It tries the slug of
// projectDir first, then any project folder holding <sessionID>.jsonl.
func Path(claudeDir, projectDir, sessionID string) (string, error) {
	name := sessionID + ".jsonl"
	p := filepath.Join(claudeDir, "projects", ProjectSlug(projectDir), name)
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	matches, _ := filepath.Glob(filepath.Join(claudeDir, "projects", "*", name))
	if len(matches) > 0 {
		return matches[0], nil
	}
	return "", fmt.Errorf("transcript %s not found under %s", name, filepath.Join(claudeDir, "projects"))
}

// Entry is the part of a transcript line that we read.
type Entry struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsMeta  bool   `json:"isMeta"`
	Summary bool   `json:"isCompactSummary"`
	// Sidechain records belong to a subagent, not to the session itself.
	Sidechain bool            `json:"isSidechain"`
	Message   json.RawMessage `json:"message"`
	// ToolUseResult is Claude Code's own record of a tool's result; for a
	// command started in the background it names the background task.
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	// system turn_duration
	DurationMs int64 `json:"durationMs"`
}

type message struct {
	ID      string          `json:"id"`
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
	Usage   *Usage          `json:"usage"`
}

// Usage is the token usage of one model response.
type Usage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type block struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// Turn is one task: a user prompt and everything up to the next prompt.
type Turn struct {
	Prompt string
	// Answer is the text Claude wrote after its last tool call of the turn.
	Answer string
	// AllText is every text block of the turn, in order.
	AllText    []string
	ToolCalls  map[string]int
	Usage      Usage
	DurationMs int64
	// Finished is true once a turn_duration record closed the turn.
	Finished bool
	// LastUsage is the usage of the turn's latest response of the session
	// itself (not a subagent's): its input side is the session's context.
	LastUsage Usage
	// PendingBackground lists the background commands or agents the turn
	// started that had not finished by the end of the transcript (no
	// task-notification and no kill for them). A turn that ends with some
	// pending ended early: its last message is not the final report.
	PendingBackground []string
	// Interrupted is true when the turn was stopped from outside: a
	// permission prompt declined with Esc, or an interrupt. Claude Code then
	// waits for the next prompt without an answer.
	Interrupted bool

	background []bgTask

	// Claude Code writes one line per content block of a response, each with
	// the same message id and a copy of the response's usage: count each id
	// once, keeping its last (final) usage.
	usageByID map[string]Usage
	usageNoID Usage
}

// Context is the number of tokens the response read: what the session's
// context held at that point.
func (u Usage) Context() int64 {
	return u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
}

// bgTask is one tool call that the turn started in the background.
type bgTask struct {
	toolUseID string
	label     string
}

func (u *Usage) add(v Usage) {
	u.InputTokens += v.InputTokens
	u.OutputTokens += v.OutputTokens
	u.CacheCreationInputTokens += v.CacheCreationInputTokens
	u.CacheReadInputTokens += v.CacheReadInputTokens
}

func (t *Turn) addUsage(id string, u Usage) {
	if id == "" {
		t.usageNoID.add(u)
	} else {
		if t.usageByID == nil {
			t.usageByID = map[string]Usage{}
		}
		t.usageByID[id] = u
	}
	t.Usage = t.usageNoID
	for _, v := range t.usageByID {
		t.Usage.add(v)
	}
}

// Merge appends next to t: a free-text answer to a question mid-task shows
// up in the transcript as a new prompt, but belongs to the same task.
func (t Turn) Merge(next Turn) Turn {
	if t.ToolCalls == nil {
		t.ToolCalls = map[string]int{}
	}
	for k, v := range next.ToolCalls {
		t.ToolCalls[k] += v
	}
	t.AllText = append(append([]string{}, t.AllText...), next.AllText...)
	if next.Answer != "" {
		t.Answer = next.Answer
	}
	t.Usage.add(next.Usage)
	if next.LastUsage.Context() > 0 {
		t.LastUsage = next.LastUsage
	}
	t.PendingBackground = append(append([]string{}, t.PendingBackground...), next.PendingBackground...)
	t.Interrupted = next.Interrupted
	t.DurationMs += next.DurationMs
	t.Finished = next.Finished
	return t
}

// Interim reports whether the turn ended while work it started in the
// background was still running.
func (t Turn) Interim() bool { return len(t.PendingBackground) > 0 }

// ContextTokens is the session's context size after its latest response:
// the input side of the last response's usage. 0 when no response has usage.
func ContextTokens(turns []Turn) int64 {
	for i := len(turns) - 1; i >= 0; i-- {
		if c := turns[i].LastUsage.Context(); c > 0 {
			return c
		}
	}
	return 0
}

// ReplCalls is how many Code Mode scripts (the REPL tool) ran in the turn.
func (t Turn) ReplCalls() int { return t.ToolCalls["REPL"] }

// TotalToolCalls counts every tool call, including those made from scripts.
func (t Turn) TotalToolCalls() int {
	n := 0
	for _, v := range t.ToolCalls {
		n += v
	}
	return n
}

// Parse reads a transcript and splits it into turns. A torn last line (the
// file is being written) is ignored.
func Parse(r io.Reader) ([]Turn, error) {
	var turns []Turn
	var cur *Turn
	textSinceTool := []string{}
	// Background work: which tool calls have finished (a task-notification
	// or a kill), and which tool call each background task id belongs to.
	finished := map[string]bool{}
	taskTool := map[string]string{}
	// Tool calls that could go to the background, by id, with a label. One
	// counts as started in the background only once its result says so
	// (Code Mode, for one, refuses run_in_background).
	candidates := map[string]string{}

	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var e Entry
			if jerr := json.Unmarshal(line, &e); jerr == nil {
				switch {
				case isPrompt(e):
					if cur != nil {
						cur.Answer = strings.Join(textSinceTool, "\n\n")
						turns = append(turns, *cur)
					}
					cur = &Turn{Prompt: promptText(e), ToolCalls: map[string]int{}}
					textSinceTool = textSinceTool[:0]
				case e.Type == "user":
					// After a task-notification the session answers anew:
					// the answer is what it writes from there on.
					if e.Sidechain { // a subagent's own records
						break
					}
					ended, started := noteBackground(e, finished, taskTool)
					// The session answers anew after a notification for work
					// this turn started: the answer is what it writes from
					// there on, closed by its own turn_duration. A
					// notification for an earlier task's work does not touch
					// this turn's answer.
					if cur != nil && cur.owns(ended) {
						textSinceTool = textSinceTool[:0]
						cur.Finished = false
					}
					if cur != nil {
						for _, id := range started {
							cur.background = append(cur.background, bgTask{toolUseID: id, label: candidates[id]})
						}
						if isInterrupt(e) {
							cur.Interrupted = true
						}
					}
				case cur == nil:
				case e.Type == "assistant":
					var m message
					if json.Unmarshal(e.Message, &m) == nil {
						if m.Usage != nil {
							cur.addUsage(m.ID, *m.Usage)
							if !e.Sidechain && m.Usage.Context() > 0 {
								cur.LastUsage = *m.Usage
							}
						}
						var blocks []block
						if json.Unmarshal(m.Content, &blocks) == nil {
							for _, b := range blocks {
								switch b.Type {
								case "text":
									if s := strings.TrimSpace(b.Text); s != "" {
										cur.AllText = append(cur.AllText, s)
										textSinceTool = append(textSinceTool, s)
									}
								case "tool_use":
									cur.ToolCalls[b.Name]++
									textSinceTool = textSinceTool[:0]
									if e.Sidechain {
										break
									}
									if b.ID != "" {
										candidates[b.ID] = launchLabel(b)
									}
									if id := killedTask(b); id != "" {
										finished[firstNonEmpty(taskTool[id], id)] = true
									}
								}
							}
						}
					}
				case e.Type == "system" && e.Subtype == "turn_duration":
					cur.DurationMs += e.DurationMs
					cur.Finished = true
				}
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	if cur != nil {
		cur.Answer = strings.Join(textSinceTool, "\n\n")
		turns = append(turns, *cur)
	}
	for i := range turns {
		for _, b := range turns[i].background {
			if !finished[b.toolUseID] {
				turns[i].PendingBackground = append(turns[i].PendingBackground, b.label)
			}
		}
	}
	return turns, nil
}

// launchLabel is a short label for a tool call that may go to the
// background: its description, else its command or prompt.
func launchLabel(b block) string {
	var in struct {
		Description string `json:"description"`
		Command     string `json:"command"`
		Prompt      string `json:"prompt"`
	}
	_ = json.Unmarshal(b.Input, &in)
	label := firstNonEmpty(in.Description, in.Command, in.Prompt, b.Name)
	if r := []rune(strings.Join(strings.Fields(label), " ")); len(r) > 80 {
		label = string(r[:80]) + "…"
	} else {
		label = string(r)
	}
	return b.Name + ": " + label
}

// killTools stop a background task by its id.
var killTools = map[string]bool{"KillShell": true, "KillBash": true, "TaskStop": true}

// killedTask returns the background task id a kill tool call names.
func killedTask(b block) string {
	if !killTools[b.Name] {
		return ""
	}
	var in struct {
		ShellID string `json:"shell_id"`
		TaskID  string `json:"task_id"`
		BashID  string `json:"bash_id"`
	}
	if json.Unmarshal(b.Input, &in) != nil {
		return ""
	}
	return firstNonEmpty(in.TaskID, in.ShellID, in.BashID)
}

var (
	notificationRe = regexp.MustCompile(`(?s)<task-notification>(.*?)</task-notification>`)
	notifToolRe    = regexp.MustCompile(`<tool-use-id>\s*([^<\s]+)\s*</tool-use-id>`)
	notifTaskRe    = regexp.MustCompile(`<task-id>\s*([^<\s]+)\s*</task-id>`)
	notifStatusRe  = regexp.MustCompile(`<status>\s*([^<\s]+)\s*</status>`)
	bgStartedRe    = regexp.MustCompile(`running in background with ID: ([A-Za-z0-9_-]+)`)
)

// noteBackground reads a user record for background work: the tool calls
// whose result says they went to the background (started, with the task id
// they got), and the tool calls that task-notifications report as ended.
func noteBackground(e Entry, finished map[string]bool, taskTool map[string]string) (ended, started []string) {
	var m message
	if json.Unmarshal(e.Message, &m) != nil {
		return nil, nil
	}
	var texts []string
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		texts = append(texts, s)
	} else {
		var blocks []block
		if json.Unmarshal(m.Content, &blocks) != nil {
			return nil, nil
		}
		for _, b := range blocks {
			switch b.Type {
			case "text":
				texts = append(texts, b.Text)
			case "tool_result":
				if id := backgroundTaskID(e.ToolUseResult, b.Content); id != "" && b.ToolUseID != "" {
					taskTool[id] = b.ToolUseID
					started = append(started, b.ToolUseID)
				}
			}
		}
	}
	for _, t := range texts {
		for _, n := range notificationRe.FindAllStringSubmatch(t, -1) {
			if st := notifStatusRe.FindStringSubmatch(n[1]); st != nil && st[1] == "running" {
				continue
			}
			if id := notifToolRe.FindStringSubmatch(n[1]); id != nil {
				finished[id[1]] = true
				ended = append(ended, id[1])
			}
			if id := notifTaskRe.FindStringSubmatch(n[1]); id != nil {
				tool := firstNonEmpty(taskTool[id[1]], id[1])
				finished[tool] = true
				ended = append(ended, tool)
			}
		}
	}
	return ended, started
}

// owns reports whether one of the tool calls ended is background work this
// turn started.
func (t *Turn) owns(ended []string) bool {
	for _, id := range ended {
		for _, b := range t.background {
			if b.toolUseID == id {
				return true
			}
		}
	}
	return false
}

// backgroundTaskID is the id of the background task a tool result reports
// as started, from Claude Code's toolUseResult record or the result's text.
func backgroundTaskID(toolUseResult, content json.RawMessage) string {
	var r struct {
		BackgroundTaskID string `json:"backgroundTaskId"`
	}
	if len(toolUseResult) > 0 && json.Unmarshal(toolUseResult, &r) == nil && r.BackgroundTaskID != "" {
		return r.BackgroundTaskID
	}
	if m := bgStartedRe.FindSubmatch(content); m != nil {
		return string(m[1])
	}
	return ""
}

func firstNonEmpty(a ...string) string {
	for _, s := range a {
		if s != "" {
			return s
		}
	}
	return ""
}

// ParseFile parses the transcript at path.
func ParseFile(path string) ([]Turn, error) {
	f, err := os.Open(path) //nolint:gosec // path is built from our own session id
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return Parse(f)
}

// isPrompt reports whether e is a prompt typed or sent by a person (not a
// tool result, a meta note or a compaction summary).
func isPrompt(e Entry) bool {
	if e.Type != "user" || e.IsMeta || e.Summary {
		return false
	}
	var m message
	if json.Unmarshal(e.Message, &m) != nil {
		return false
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return strings.TrimSpace(unwrapPasted(s)) != "" && !isMarkup(s)
	}
	var blocks []block
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	hasText := false
	for _, b := range blocks {
		if b.Type == "tool_result" {
			return false
		}
		if b.Type == "text" && strings.TrimSpace(unwrapPasted(b.Text)) != "" && !isMarkup(b.Text) {
			hasText = true
		}
	}
	return hasText
}

// markupPrefixes start the user records Claude Code writes itself (slash
// commands, ! shell output, reminders, hook output). Other text that starts
// with "<" (XML or HTML in a prompt) is a real prompt.
var markupPrefixes = []string{
	"<command-", "<local-command-", "<bash-", "<system-reminder>", "<task-notification>",
	"<user-prompt-submit-hook>", "<user-memory-input>", "<local-command-caveat>",
	interruptPrefix,
}

// interruptPrefix starts the record Claude Code writes when a turn is
// stopped: "[Request interrupted by user]" or "... for tool use]".
const interruptPrefix = "[Request interrupted by user"

// isInterrupt reports whether a user record is Claude Code's interrupt note.
func isInterrupt(e Entry) bool {
	if e.IsMeta {
		return false
	}
	var m message
	if json.Unmarshal(e.Message, &m) != nil {
		return false
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return strings.HasPrefix(strings.TrimSpace(s), interruptPrefix)
	}
	var blocks []block
	if json.Unmarshal(m.Content, &blocks) != nil {
		return false
	}
	for _, b := range blocks {
		if b.Type == "text" && strings.HasPrefix(strings.TrimSpace(b.Text), interruptPrefix) {
			return true
		}
	}
	return false
}

// pastedRe matches the wrapper Claude Code (2.1.346) puts around pasted
// text, which is how a long prompt sent to the terminal arrives.
var pastedRe = regexp.MustCompile(`(?s)<pasted_content id="[^"]*">\n?(.*?)\n?</pasted_content(?: id="[^"]*")?>`)

// unwrapPasted replaces each pasted-text wrapper with its content.
func unwrapPasted(s string) string {
	if !strings.Contains(s, "<pasted_content") {
		return s
	}
	return pastedRe.ReplaceAllString(s, "$1")
}

func isMarkup(s string) bool {
	s = strings.TrimSpace(unwrapPasted(s))
	for _, p := range markupPrefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

func promptText(e Entry) string {
	var m message
	_ = json.Unmarshal(e.Message, &m)
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return unwrapPasted(s)
	}
	var blocks []block
	_ = json.Unmarshal(m.Content, &blocks)
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" {
			parts = append(parts, unwrapPasted(b.Text))
		}
	}
	return strings.Join(parts, "\n")
}

// FindTurn returns the turn for the n-th (1-based) occurrence of a prompt
// whose text matches prompt (the last one when occurrence <= 0), or the last
// turn when prompt is empty.
func FindTurn(turns []Turn, prompt string, occurrence int) (Turn, bool) {
	if len(turns) == 0 {
		return Turn{}, false
	}
	if prompt == "" {
		return turns[len(turns)-1], true
	}
	want := normalize(prompt)
	seen := 0
	var last Turn
	found := false
	for _, t := range turns {
		if normalize(t.Prompt) == want {
			seen++
			last, found = t, true
			if seen == occurrence {
				return t, true
			}
		}
	}
	if occurrence <= 0 {
		return last, found
	}
	return Turn{}, false
}

// FindTurnFrom returns the index of the first turn at or after from whose
// prompt matches, or -1.
func FindTurnFrom(turns []Turn, prompt string, from int) int {
	want := normalize(prompt)
	for i := max(from, 0); i < len(turns); i++ {
		if normalize(turns[i].Prompt) == want {
			return i
		}
	}
	return -1
}

// Normalize is how prompts are compared: whitespace runs collapse.
func Normalize(s string) string { return normalize(s) }

func normalize(s string) string { return strings.Join(strings.Fields(s), " ") }
