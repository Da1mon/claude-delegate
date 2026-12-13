package check

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Da1mon/claude-delegate/bench/fixture"
)

// The generator's answers must match an independent reading of the files.
func TestFixtureAnswers(t *testing.T) {
	dir := t.TempDir()
	ans, err := fixture.Generate(dir, 42)
	if err != nil {
		t.Fatal(err)
	}
	ref, err := FindBrokenLinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ref) != len(ans.BrokenLinks) {
		t.Fatalf("reference finds %d broken links, generator says %d\nref=%v\ngen=%v", len(ref), len(ans.BrokenLinks), ref, ans.BrokenLinks)
	}
	for i := range ref {
		if ref[i].File != ans.BrokenLinks[i].File || ref[i].Line != ans.BrokenLinks[i].Line || ref[i].Target != ans.BrokenLinks[i].Target {
			t.Fatalf("link %d: ref %+v gen %+v", i, ref[i], ans.BrokenLinks[i])
		}
	}
	if len(ans.BrokenLinks) < 20 {
		t.Errorf("only %d broken links", len(ans.BrokenLinks))
	}

	// A perfect answer scores 1 on every task.
	out := filepath.Join(dir, "bench-out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	var tsv string
	for _, l := range ref {
		tsv += fmt.Sprintf("%s\t%d\t%s\n", l.File, l.Line, l.Target)
	}
	if err := os.WriteFile(filepath.Join(out, "broken_links.tsv"), []byte(tsv), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := Links(dir, ans); !s.Pass || s.Score != 1 {
		t.Errorf("links: %+v", s)
	}
	b, _ := json.Marshal(map[string]any{"skipped": ans.Skipped, "services": ans.Services})
	if err := os.WriteFile(filepath.Join(out, "stats.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := Stats(dir, ans); !s.Pass {
		t.Errorf("stats: %+v", s)
	}
	// Untouched fixture: rename must fail, but go test must pass.
	if s := Rename(dir, dir, ans); s.Pass || s.Score < 0.5 {
		t.Errorf("rename on untouched fixture: %+v", s)
	}
	if s := Control(dir, dir, ans); s.Pass {
		t.Errorf("control on untouched fixture: %+v", s)
	}
	t.Logf("files=%d bytes=%d broken=%d skipped=%d sites=%d", ans.Files, ans.Bytes, len(ans.BrokenLinks), ans.Skipped, ans.RenameSites)
}

func TestDeterministic(t *testing.T) {
	a, _ := fixture.Generate(t.TempDir(), 7)
	b, _ := fixture.Generate(t.TempDir(), 7)
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Error("same seed, different answers")
	}
}

func TestCleanup(t *testing.T) {
	orig, repo := t.TempDir(), t.TempDir()
	ans, _ := fixture.Generate(orig, 42)
	_, _ = fixture.Generate(repo, 42)
	if ans.CleanupFiles == 0 {
		t.Fatal("no cleanup files")
	}
	if s := Cleanup(repo, orig); s.Pass {
		t.Errorf("untouched: %+v", s)
	}
	_ = os.RemoveAll(filepath.Join(repo, "build"))
	_ = os.RemoveAll(filepath.Join(repo, "tmp"))
	if s := Cleanup(repo, orig); !s.Pass {
		t.Errorf("cleaned: %+v", s)
	}
	_ = os.Remove(filepath.Join(repo, "go.mod"))
	if s := Cleanup(repo, orig); s.Pass {
		t.Errorf("deleted too much: %+v", s)
	}
}
