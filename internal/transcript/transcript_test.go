package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProjectSlug(t *testing.T) {
	cases := map[string]string{
		"/Users/me/repos/code-mode-for-claude-desktop": "-Users-me-repos-code-mode-for-claude-desktop",
		"/private/tmp/claude-501/s/926/scratchpad":     "-private-tmp-claude-501-s-926-scratchpad",
		"/Users/me/My Project.v2":                      "-Users-me-My-Project-v2",
		"/tmp/проект":                                  "-tmp-" + "------",
	}
	for in, want := range cases {
		if got := ProjectSlug(in); got != want {
			t.Errorf("ProjectSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseCodeMode(t *testing.T) {
	turns, err := ParseFile("testdata/codemode.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 3 {
		t.Fatalf("got %d turns, want 3", len(turns))
	}
	first := turns[0]
	if first.Answer != "- `a.md`: `missing.md` does not exist." {
		t.Errorf("answer = %q", first.Answer)
	}
	if first.ReplCalls() != 1 {
		t.Errorf("repl calls = %d, want 1", first.ReplCalls())
	}
	if first.TotalToolCalls() != 3 {
		t.Errorf("tool calls = %d, want 3 (REPL + Bash + Read from the script)", first.TotalToolCalls())
	}
	if !first.Finished || first.DurationMs != 7398 {
		t.Errorf("finished=%v duration=%d", first.Finished, first.DurationMs)
	}
	if first.Usage.OutputTokens != 75 || first.Usage.CacheReadInputTokens != 100 {
		t.Errorf("usage = %+v", first.Usage)
	}
	if len(first.AllText) != 2 {
		t.Errorf("all text = %q", first.AllText)
	}
	if turns[1].Prompt != "Now count them." || turns[1].Answer != "There are 2 files." || turns[1].ReplCalls() != 0 {
		t.Errorf("second turn = %+v", turns[1])
	}
	// The third turn's torn last line is ignored; it is not finished yet.
	if turns[2].Finished || turns[2].Answer != "Still only missing.md." {
		t.Errorf("third turn = %+v", turns[2])
	}
}

func TestParseSkipsGarbage(t *testing.T) {
	turns, err := ParseFile("testdata/plain.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].Answer != "One file: a.md." || turns[0].ToolCalls["Bash"] != 1 {
		t.Fatalf("turns = %+v", turns)
	}
}

func TestParseEmpty(t *testing.T) {
	turns, err := Parse(strings.NewReader(""))
	if err != nil || len(turns) != 0 {
		t.Fatalf("turns=%v err=%v", turns, err)
	}
}

func TestFindTurn(t *testing.T) {
	turns, _ := ParseFile("testdata/codemode.jsonl")
	p := "Find broken local links  in markdown files."
	if got, ok := FindTurn(turns, p, 1); !ok || got.Answer != turns[0].Answer {
		t.Errorf("occurrence 1 = %+v %v", got, ok)
	}
	if got, ok := FindTurn(turns, p, 2); !ok || got.Answer != "Still only missing.md." {
		t.Errorf("occurrence 2 = %+v %v", got, ok)
	}
	if got, ok := FindTurn(turns, p, 0); !ok || got.Answer != "Still only missing.md." {
		t.Errorf("last occurrence = %+v %v", got, ok)
	}
	if _, ok := FindTurn(turns, p, 3); ok {
		t.Error("occurrence 3 should not exist")
	}
	if got, ok := FindTurn(turns, "", 0); !ok || got.Prompt != turns[2].Prompt {
		t.Error("empty prompt should give the last turn")
	}
	if _, ok := FindTurn(nil, "x", 1); ok {
		t.Error("no turns")
	}
}

func TestPath(t *testing.T) {
	dir := t.TempDir()
	proj := "/work/app"
	sid := "11111111-2222-4333-8444-555555555555"
	if _, err := Path(dir, proj, sid); err == nil {
		t.Fatal("want error for a missing transcript")
	}
	want := filepath.Join(dir, "projects", ProjectSlug(proj), sid+".jsonl")
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(want, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := Path(dir, proj, sid); err != nil || got != want {
		t.Fatalf("Path = %q, %v", got, err)
	}
	// Falls back to any project folder holding the session.
	if got, err := Path(dir, "/elsewhere", sid); err != nil || got != want {
		t.Fatalf("fallback Path = %q, %v", got, err)
	}
}

func TestParseCountsUsageOncePerMessage(t *testing.T) {
	in := `{"type":"user","message":{"role":"user","content":"go"}}
{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"a"}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100}}}
{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"tool_use","name":"Bash","input":{}}],"usage":{"input_tokens":10,"output_tokens":5,"cache_read_input_tokens":100}}}
{"type":"assistant","message":{"id":"m2","role":"assistant","content":[{"type":"text","text":"done"}],"usage":{"input_tokens":1,"output_tokens":2,"cache_read_input_tokens":200}}}
`
	turns, err := Parse(strings.NewReader(in))
	if err != nil || len(turns) != 1 {
		t.Fatalf("turns = %d, %v", len(turns), err)
	}
	u := turns[0].Usage
	if u.InputTokens != 11 || u.OutputTokens != 7 || u.CacheReadInputTokens != 300 || turns[0].Responses != 2 {
		t.Errorf("usage = %+v, responses = %d", u, turns[0].Responses)
	}
}

// A long prompt sent to the terminal arrives as pasted text.
func TestParsePastedPrompt(t *testing.T) {
	in := `{"type":"user","message":{"role":"user","content":"\n\n<pasted_content id=\"8906\">\nTask: find links.\nEnd with a short report.\n</pasted_content id=\"8906\">\n"},"origin":{"kind":"human"}}
{"type":"assistant","message":{"id":"m1","role":"assistant","content":[{"type":"text","text":"26 links"}],"usage":{"input_tokens":1,"output_tokens":1}}}
{"type":"system","subtype":"turn_duration","durationMs":5}
`
	turns, err := Parse(strings.NewReader(in))
	if err != nil || len(turns) != 1 {
		t.Fatalf("turns = %d, %v", len(turns), err)
	}
	if _, ok := FindTurn(turns, "Task: find links.\nEnd with a short report.", 1); !ok {
		t.Errorf("prompt not matched: %q", turns[0].Prompt)
	}
}
