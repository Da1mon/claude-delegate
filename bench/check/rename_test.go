package check

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/Da1mon/claude-delegate/bench/fixture"
)

func TestRenamePerfect(t *testing.T) {
	orig, repo := t.TempDir(), t.TempDir()
	ans, err := fixture.Generate(orig, 42)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.Generate(repo, 42); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) {
		cmd := exec.Command("gofmt", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("gofmt %v: %v %s", args, err, out)
		}
	}
	run("-w", "-r", "calc.ComputeTotal -> calc.SumLineItems", ".")
	run("-w", "-r", "ComputeTotal(a) -> SumLineItems(a)", "calc")
	p := filepath.Join(repo, "calc", "calc.go")
	b, _ := os.ReadFile(p)
	b = []byte(replaceOnce(string(b), "func ComputeTotal(items []Item) int", "func SumLineItems(items []Item) int"))
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if s := Rename(repo, orig, ans); !s.Pass {
		t.Errorf("rename: %+v", s)
	}
}

func replaceOnce(s, old, repl string) string {
	for i := 0; i+len(old) <= len(s); i++ {
		if s[i:i+len(old)] == old {
			return s[:i] + repl + s[i+len(old):]
		}
	}
	return s
}
