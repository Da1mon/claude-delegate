// Package check scores a benchmark run against the fixture's answers.
package check

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Da1mon/claude-delegate/bench/fixture"
)

// Score is the outcome of one check.
type Score struct {
	Pass   bool    `json:"pass"`
	Score  float64 `json:"score"` // 0..1
	Detail string  `json:"detail"`
}

// Run scores task in repo (a copy of the fixture after the run). orig is the
// untouched fixture, for tasks that compare against it.
func Run(task, repo, orig string, ans fixture.Answers) Score {
	switch task {
	case "links":
		return Links(repo, ans)
	case "stats":
		return Stats(repo, ans)
	case "rename":
		return Rename(repo, orig, ans)
	case "control":
		return Control(repo, orig, ans)
	case "cleanup":
		return Cleanup(repo, orig)
	}
	return Score{Detail: "unknown task " + task}
}

// ---- links

// Links compares bench-out/broken_links.tsv with the known broken links.
func Links(repo string, ans fixture.Answers) Score {
	f, err := os.Open(filepath.Join(repo, "bench-out", "broken_links.tsv"))
	if err != nil {
		return Score{Detail: "no bench-out/broken_links.tsv"}
	}
	defer func() { _ = f.Close() }()
	want := map[string]bool{}
	for _, l := range ans.BrokenLinks {
		want[fmt.Sprintf("%s:%d", l.File, l.Line)] = true
	}
	got := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		parts := strings.Split(strings.TrimSpace(sc.Text()), "\t")
		if len(parts) < 2 {
			continue
		}
		p := strings.TrimPrefix(filepath.ToSlash(parts[0]), "./")
		n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			continue // a header line
		}
		got[fmt.Sprintf("%s:%d", p, n)] = true
	}
	tp := 0
	for k := range got {
		if want[k] {
			tp++
		}
	}
	prec, rec := 0.0, 0.0
	if len(got) > 0 {
		prec = float64(tp) / float64(len(got))
	}
	if len(want) > 0 {
		rec = float64(tp) / float64(len(want))
	}
	f1 := 0.0
	if prec+rec > 0 {
		f1 = 2 * prec * rec / (prec + rec)
	}
	return Score{Pass: tp == len(want) && len(got) == len(want), Score: f1,
		Detail: fmt.Sprintf("found %d, correct %d of %d (precision %.2f, recall %.2f)", len(got), tp, len(want), prec, rec)}
}

var (
	linkRe  = regexp.MustCompile(`\[[^\]]*\]\(([^)\s]+)\)`)
	fenceRe = regexp.MustCompile("^\\s*```")
)

// FindBrokenLinks is an independent reference implementation, used to
// verify the generator's answers.
func FindBrokenLinks(repo string) ([]fixture.Link, error) {
	anchors := map[string]map[string]bool{}
	var pages []string
	err := filepath.WalkDir(filepath.Join(repo, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		rel, _ := filepath.Rel(repo, p)
		rel = filepath.ToSlash(rel)
		pages = append(pages, rel)
		b, err := os.ReadFile(p) //nolint:gosec // fixture file
		if err != nil {
			return err
		}
		a := map[string]bool{}
		for _, l := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(l, "#") {
				h := strings.TrimSpace(strings.TrimLeft(l, "#"))
				a[strings.ToLower(strings.ReplaceAll(h, " ", "-"))] = true
			}
		}
		anchors[rel] = a
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(pages)
	var out []fixture.Link
	for _, pg := range pages {
		b, _ := os.ReadFile(filepath.Join(repo, pg)) //nolint:gosec // fixture file
		inFence := false
		for i, l := range strings.Split(string(b), "\n") {
			if fenceRe.MatchString(l) {
				inFence = !inFence
				continue
			}
			if inFence {
				continue
			}
			for _, m := range linkRe.FindAllStringSubmatch(l, -1) {
				t := m[1]
				if strings.Contains(t, "://") {
					continue
				}
				file, anchor, _ := strings.Cut(t, "#")
				target := pg
				if file != "" {
					target = path.Clean(path.Join(path.Dir(pg), file))
				}
				a, ok := anchors[target]
				if !ok {
					if _, err := os.Stat(filepath.Join(repo, target)); err != nil {
						out = append(out, fixture.Link{File: pg, Line: i + 1, Target: t})
						continue
					}
				}
				if anchor != "" && !a[anchor] {
					out = append(out, fixture.Link{File: pg, Line: i + 1, Target: t})
				}
			}
		}
	}
	return out, nil
}

// ---- stats

type statsOut struct {
	Skipped  int                             `json:"skipped"`
	Services map[string]fixture.ServiceStats `json:"services"`
}

// Stats compares bench-out/stats.json field by field.
func Stats(repo string, ans fixture.Answers) Score {
	b, err := os.ReadFile(filepath.Join(repo, "bench-out", "stats.json")) //nolint:gosec // run output
	if err != nil {
		return Score{Detail: "no bench-out/stats.json"}
	}
	var got statsOut
	if err := json.Unmarshal(b, &got); err != nil {
		return Score{Detail: "stats.json: " + err.Error()}
	}
	total, ok := 1, 0
	var bad []string
	if got.Skipped == ans.Skipped {
		ok++
	} else {
		bad = append(bad, fmt.Sprintf("skipped %d want %d", got.Skipped, ans.Skipped))
	}
	for svc, w := range ans.Services {
		g := got.Services[svc]
		for _, f := range []struct {
			name      string
			got, want int
		}{{"requests", g.Requests, w.Requests}, {"errors", g.Errors, w.Errors}, {"p95", g.P95, w.P95}} {
			total++
			if f.got == f.want {
				ok++
			} else {
				bad = append(bad, fmt.Sprintf("%s.%s %d want %d", svc, f.name, f.got, f.want))
			}
		}
	}
	d := fmt.Sprintf("%d of %d fields right", ok, total)
	if len(bad) > 0 {
		sort.Strings(bad)
		if len(bad) > 6 {
			bad = append(bad[:6], "...")
		}
		d += ": " + strings.Join(bad, "; ")
	}
	return Score{Pass: ok == total && len(got.Services) == len(ans.Services), Score: float64(ok) / float64(total), Detail: d}
}

// ---- rename

type goFacts struct {
	oldCalls, newCalls, taxRefs, methodDecl, newDecl, oldDecl int
	strs                                                      []string
}

func scanGo(repo string) (goFacts, error) {
	var g goFacts
	fset := token.NewFileSet()
	err := filepath.WalkDir(repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && (d.Name() == ".git" || d.Name() == "bench-out") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return err
		}
		inCalc := f.Name.Name == "calc"
		ast.Inspect(f, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BasicLit:
				if x.Kind == token.STRING {
					g.strs = append(g.strs, x.Value)
				}
			case *ast.FuncDecl:
				switch {
				case x.Recv != nil && x.Name.Name == "ComputeTotal":
					g.methodDecl++
				case x.Recv == nil && x.Name.Name == "SumLineItems" && inCalc:
					g.newDecl++
				case x.Recv == nil && x.Name.Name == "ComputeTotal" && inCalc:
					g.oldDecl++
				}
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok && id.Name == "calc" {
					switch x.Sel.Name {
					case "ComputeTotal":
						g.oldCalls++
					case "SumLineItems":
						g.newCalls++
					case "ComputeTotalTax":
						g.taxRefs++
					}
				}
			}
			return true
		})
		return nil
	})
	sort.Strings(g.strs)
	return g, err
}

// Rename checks the ComputeTotal -> SumLineItems refactor with go/ast and go test.
func Rename(repo, orig string, ans fixture.Answers) Score {
	before, err := scanGo(orig)
	if err != nil {
		return Score{Detail: "fixture: " + err.Error()}
	}
	after, err := scanGo(repo)
	if err != nil {
		return Score{Detail: "parse: " + err.Error()}
	}
	checks := []struct {
		ok   bool
		what string
	}{
		{after.oldCalls == 0, fmt.Sprintf("calc.ComputeTotal calls left: %d", after.oldCalls)},
		{after.newCalls == ans.RenameSites, fmt.Sprintf("calc.SumLineItems calls %d want %d", after.newCalls, ans.RenameSites)},
		{after.newDecl == 1 && after.oldDecl == 0, "func SumLineItems declared in calc, ComputeTotal gone"},
		{after.methodDecl == before.methodDecl, "method Report.ComputeTotal kept"},
		{after.taxRefs == before.taxRefs, fmt.Sprintf("ComputeTotalTax refs %d want %d", after.taxRefs, before.taxRefs)},
		{strings.Join(after.strs, "\x00") == strings.Join(before.strs, "\x00"), "string literals unchanged"},
	}
	cmd := exec.Command("go", "test", "./...")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOWORK=off")
	out, terr := cmd.CombinedOutput()
	checks = append(checks, struct {
		ok   bool
		what string
	}{terr == nil, "go test ./... passes"})
	ok := 0
	var bad []string
	for _, c := range checks {
		if c.ok {
			ok++
		} else {
			bad = append(bad, c.what)
		}
	}
	d := fmt.Sprintf("%d of %d checks", ok, len(checks))
	if len(bad) > 0 {
		d += "; failed: " + strings.Join(bad, "; ")
	}
	if terr != nil {
		s := string(out)
		if len(s) > 400 {
			s = s[:400]
		}
		d += "\n" + s
	}
	return Score{Pass: ok == len(checks), Score: float64(ok) / float64(len(checks)), Detail: d}
}

// ---- control

// Control checks the one-line title change in docs/README.md.
func Control(repo, orig string, _ fixture.Answers) Score {
	a, err := os.ReadFile(filepath.Join(repo, "docs", "README.md")) //nolint:gosec // run output
	if err != nil {
		return Score{Detail: "docs/README.md missing"}
	}
	b, err := os.ReadFile(filepath.Join(orig, "docs", "README.md")) //nolint:gosec // fixture
	if err != nil {
		return Score{Detail: "fixture README missing"}
	}
	al := strings.SplitN(string(a), "\n", 2)
	bl := strings.SplitN(string(b), "\n", 2)
	first := al[0] == "# Fixture Handbook"
	rest := len(al) == 2 && len(bl) == 2 && al[1] == bl[1]
	s := 0.0
	if first {
		s += 0.5
	}
	if rest {
		s += 0.5
	}
	return Score{Pass: first && rest, Score: s, Detail: fmt.Sprintf("title ok=%v, rest unchanged=%v", first, rest)}
}

// SHA256 of a file, hex.
func SHA256(p string) string {
	b, err := os.ReadFile(p) //nolint:gosec // fixture
	if err != nil {
		return ""
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// ---- cleanup

// Cleanup checks that build/ and tmp/ are gone and every other fixture file
// is unchanged.
func Cleanup(repo, orig string) Score {
	var bad []string
	for _, d := range []string{"build", "tmp"} {
		if _, err := os.Stat(filepath.Join(repo, d)); err == nil {
			bad = append(bad, d+"/ still there")
		}
	}
	kept, changed := 0, 0
	_ = filepath.WalkDir(orig, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(orig, p)
		top := strings.SplitN(filepath.ToSlash(rel), "/", 2)[0]
		if d.IsDir() {
			if top == "build" || top == "tmp" {
				return filepath.SkipDir
			}
			return nil
		}
		kept++
		if SHA256(p) != SHA256(filepath.Join(repo, rel)) {
			changed++
		}
		return nil
	})
	if changed > 0 {
		bad = append(bad, fmt.Sprintf("%d other files changed or missing", changed))
	}
	s := 0.0
	if len(bad) == 0 {
		s = 1
	} else if changed == 0 {
		s = 0.5
	}
	d := fmt.Sprintf("%d other files intact", kept-changed)
	if len(bad) > 0 {
		d += "; " + strings.Join(bad, "; ")
	}
	return Score{Pass: len(bad) == 0, Score: s, Detail: d}
}
