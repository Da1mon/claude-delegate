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
	Type    string          `json:"type"`
	Subtype string          `json:"subtype"`
	IsMeta  bool            `json:"isMeta"`
	Summary bool            `json:"isCompactSummary"`
	Message json.RawMessage `json:"message"`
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
	Type  string          `json:"type"`
	Text  string          `json:"text"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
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

	// Claude Code writes one line per content block of a response, each with
	// the same message id and a copy of the response's usage: count each id
	// once, keeping its last (final) usage.
	usageByID map[string]Usage
	usageNoID Usage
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
	t.DurationMs += next.DurationMs
	t.Finished = next.Finished
	return t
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
				case cur == nil:
				case e.Type == "assistant":
					var m message
					if json.Unmarshal(e.Message, &m) == nil {
						if m.Usage != nil {
							cur.addUsage(m.ID, *m.Usage)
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
	return turns, nil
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
