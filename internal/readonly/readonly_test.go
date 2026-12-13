package readonly

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestJudge(t *testing.T) {
	proj := t.TempDir()
	out := t.TempDir() // a folder outside the project
	deny := []string{
		"echo hi > notes.txt",
		"echo hi >> ./docs/notes.txt",
		"cat a 2> err.log",
		"ls &> all.log",
		"echo x >| f",
		"echo hi > " + filepath.Join(proj, "abs.txt"),
		"echo x > $OUT",
		"rm -rf build",
		"rm  a.txt",
		"/bin/rm a.txt",
		"mv a b",
		"cp " + filepath.Join(out, "a") + " b",
		"touch new.txt",
		"mkdir -p tmp/x",
		"ls | tee list.txt",
		"sed -i 's/a/b/' file.go",
		"sed -i '' 's/a/b/' file.go",
		"perl -pi -e 's/a/b/' x.txt",
		"dd if=/dev/zero of=disk.img",
		"find . -name '*.tmp' -delete",
		"find . -exec rm {} +",
		"git commit -m x",
		"git -C . add -A",
		"git checkout main",
		"git stash",
		"git branch new-branch",
		"git push origin main",
		"git config user.name me",
		"npm install",
		"pnpm add left-pad",
		"go mod tidy",
		"gofmt -w .",
		"FOO=1 sudo rm a",
		"timeout 30 rm a",
		"ls && rm a",
		"ls; echo x > y",
		"bash -c 'echo hi > z'",
		"sh -c \"touch q\"",
		"xargs rm < list",
		"(cd sub && touch x)",
		"echo `touch x`",
	}
	for _, c := range deny {
		if Judge(c, proj, proj) == "" {
			t.Errorf("allowed, want deny: %s", c)
		}
	}
	allow := []string{
		"ls -la",
		"cat a.txt | grep x | wc -l",
		"grep -rn 'foo > bar' .",
		"echo 'rm -rf /' ",
		"echo hi > /dev/null",
		"go test ./... 2>&1 | tail -5",
		"ls >&2",
		"echo hi > " + filepath.Join(out, "x.txt"),
		"cp a.txt " + filepath.Join(out, "a.txt"),
		"mkdir -p " + filepath.Join(out, "scratch"),
		"echo x > $TMPDIR/x",
		"git status",
		"git log --oneline -5",
		"git diff HEAD~1",
		"git branch",
		"git branch -a --list",
		"git config --get user.name",
		"git stash list",
		"sed -n '1,20p' file.go",
		"find . -name '*.go'",
		"npm test",
		"go test ./...",
		"go vet ./...",
		"gofmt -l .",
		"cd sub",
		"",
	}
	for _, c := range allow {
		if why := Judge(c, proj, proj); why != "" {
			t.Errorf("denied, want allow: %s (%s)", c, why)
		}
	}
	// A relative path is judged from cwd: outside the project it passes.
	if why := Judge("touch x", out, proj); why != "" {
		t.Errorf("touch outside the project: %s", why)
	}
}

func TestRun(t *testing.T) {
	proj := t.TempDir()
	var w bytes.Buffer
	in := `{"tool_name":"Bash","cwd":"` + proj + `","tool_input":{"command":"rm -rf src"}}`
	if err := Run(strings.NewReader(in), &w, proj); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.String(), `"permissionDecision":"deny"`) || !strings.Contains(w.String(), "read-only") {
		t.Fatalf("out = %s", w.String())
	}
	for _, in := range []string{
		`{"tool_name":"Bash","cwd":"` + proj + `","tool_input":{"command":"ls"}}`,
		`{"tool_name":"Read","tool_input":{"file_path":"x"}}`,
		`not json`,
	} {
		w.Reset()
		if err := Run(strings.NewReader(in), &w, proj); err != nil || w.Len() != 0 {
			t.Errorf("%s: out = %q, err = %v", in, w.String(), err)
		}
	}
	// No project given: the input's cwd is the project.
	w.Reset()
	_ = Run(strings.NewReader(`{"tool_name":"Bash","cwd":"`+proj+`","tool_input":{"command":"touch a"}}`), &w, "")
	if w.Len() == 0 {
		t.Error("cwd as project: not denied")
	}
}

func TestInsideResolvesSymlinks(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip(err)
	}
	if !inside(filepath.Join(link, "new.txt"), "/", clean(real)) {
		t.Error("a path through a symlink into the project is inside")
	}
	if inside("/etc/hosts", "/", clean(real)) {
		t.Error("/etc/hosts is outside")
	}
}
