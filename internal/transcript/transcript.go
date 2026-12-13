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
	AllText   []string
	ToolCalls map[string]int
	Usage     Usage
	// Responses is the number of model responses (API calls) in the turn.
	Responses  int
	DurationMs int64
	// Finished is true once a turn_duration record closed the turn.
	Finished bool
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
	// Claude Code writes one line per content block and repeats the
	// response's usage on each, so usage is counted once per message id.
	seen := map[string]bool{}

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
						first := m.ID == "" || !seen[m.ID]
						if m.ID != "" {
							seen[m.ID] = true
						}
						if m.Usage != nil && first {
							cur.Responses++
							cur.Usage.InputTokens += m.Usage.InputTokens
							cur.Usage.OutputTokens += m.Usage.OutputTokens
							cur.Usage.CacheCreationInputTokens += m.Usage.CacheCreationInputTokens
							cur.Usage.CacheReadInputTokens += m.Usage.CacheReadInputTokens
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
// pastedRe matches the wrapper Claude Code puts around pasted text, which is
// how a long prompt sent to the terminal arrives.
var pastedRe = regexp.MustCompile(`(?s)<pasted_content id="[^"]*">\n?(.*?)\n?</pasted_content(?: id="[^"]*")?>`)

// unwrapPasted replaces each pasted-text wrapper with its content.
func unwrapPasted(s string) string {
	if !strings.Contains(s, "<pasted_content") {
		return s
	}
	return pastedRe.ReplaceAllString(s, "$1")
}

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
		s = strings.TrimSpace(unwrapPasted(s))
		return s != "" && !strings.HasPrefix(s, "<")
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
		if t := strings.TrimSpace(unwrapPasted(b.Text)); b.Type == "text" && t != "" && !strings.HasPrefix(t, "<") {
			hasText = true
		}
	}
	return hasText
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

func normalize(s string) string { return strings.Join(strings.Fields(s), " ") }
