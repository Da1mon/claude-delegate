// Package fixture generates the benchmark repository: Markdown docs with
// broken links, service logs to aggregate and a Go module to refactor. The
// same seed always gives the same files and the same answers.
package fixture

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// Link is one broken link: where it is and its target as written.
type Link struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Target string `json:"target"`
	Kind   string `json:"kind"`
}

// ServiceStats is the expected aggregate for one service.
type ServiceStats struct {
	Requests int `json:"requests"`
	Errors   int `json:"errors"`
	P95      int `json:"p95_latency_ms"`
}

// Answers are the known results the checks compare against.
type Answers struct {
	Seed         int64                   `json:"seed"`
	BrokenLinks  []Link                  `json:"broken_links"`
	Skipped      int                     `json:"skipped"`
	Services     map[string]ServiceStats `json:"services"`
	RenameSites  int                     `json:"rename_sites"` // calls of calc.ComputeTotal outside package calc
	ReadmeSHA256 string                  `json:"readme_sha256"`
	CleanupFiles int                     `json:"cleanup_files"` // files under build/ and tmp/
	Files        int                     `json:"files"`
	Bytes        int64                   `json:"bytes"`
}

var words = strings.Fields(`alpha anchor archive audit backup batch beacon budget cache canary capacity catalog
checkout cluster config cursor daemon delta deploy digest drain edge engine event export failover feature
filter gateway graph health index ingest journal kernel ledger limit lookup mirror monitor node offset
outage pager parser patch pipeline policy pool proxy quota queue ranking region release replica retry
rollback router runbook sandbox schema search secret shard signal snapshot storage stream switch
tenant ticket token trace upgrade vault vector webhook window worker zone`)

func title(r *rand.Rand, n int) string {
	var w []string
	for i := 0; i < n; i++ {
		s := words[r.Intn(len(words))]
		w = append(w, strings.ToUpper(s[:1])+s[1:])
	}
	return strings.Join(w, " ")
}

func slug(s string) string { return strings.ToLower(strings.ReplaceAll(s, " ", "-")) }

func sentence(r *rand.Rand) string {
	n := 8 + r.Intn(10)
	var w []string
	for i := 0; i < n; i++ {
		w = append(w, words[r.Intn(len(words))])
	}
	s := strings.Join(w, " ")
	return strings.ToUpper(s[:1]) + s[1:] + "."
}

type page struct {
	path     string // docs/sec/name.md
	title    string
	headings []string
	lines    []string
}

// Generate writes the fixture into dir (which must be empty or missing).
func Generate(dir string, seed int64) (Answers, error) {
	r := rand.New(rand.NewSource(seed))
	ans := Answers{Seed: seed}
	files := map[string]string{}

	genDocs(r, files, &ans)
	genLogs(r, files, &ans)
	genGo(r, files, &ans)
	genCleanup(rand.New(rand.NewSource(seed+1)), files, &ans)
	files["README.md"] = "# Fixture project\n\nDocs live in docs/, service logs in logs/, the Go module in the root.\n"

	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := filepath.Join(dir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return ans, err
		}
		if err := os.WriteFile(p, []byte(files[n]), 0o644); err != nil { //nolint:gosec // fixture files are meant to be read
			return ans, err
		}
		ans.Files++
		ans.Bytes += int64(len(files[n]))
	}
	sum := sha256.Sum256([]byte(files["docs/README.md"]))
	ans.ReadmeSHA256 = hex.EncodeToString(sum[:])
	return ans, nil
}

// ---- docs with broken links

func genDocs(r *rand.Rand, files map[string]string, ans *Answers) {
	sections := []string{"guide", "ops", "api", "dev", "faq"}
	var pages []*page
	used := map[string]bool{}
	for _, sec := range sections {
		for i := 0; i < 30; i++ {
			var t string
			for {
				t = title(r, 2+r.Intn(2))
				if !used[slug(t)] {
					break
				}
			}
			used[slug(t)] = true
			p := &page{path: "docs/" + sec + "/" + slug(t) + ".md", title: t}
			hs := map[string]bool{}
			for len(p.headings) < 3+r.Intn(3) {
				h := title(r, 2)
				if !hs[h] {
					hs[h] = true
					p.headings = append(p.headings, h)
				}
			}
			pages = append(pages, p)
		}
	}

	// Which links break, decided up front: page index -> kinds.
	type plan struct{ kind string }
	breaks := map[int][]plan{}
	add := func(kind string, n int) {
		for i := 0; i < n; i++ {
			pi := r.Intn(len(pages))
			breaks[pi] = append(breaks[pi], plan{kind})
		}
	}
	add("missing-file", 10)
	add("bad-anchor", 8)
	add("wrong-dir", 5)
	add("self-anchor", 3)

	rel := func(from, to string) string {
		rp, _ := filepath.Rel(path.Dir(from), to)
		return filepath.ToSlash(rp)
	}

	for pi, p := range pages {
		p.lines = append(p.lines, "# "+p.title, "")
		var bodyLinks []string // link lines to scatter in the sections
		n := 6 + r.Intn(5)
		for i := 0; i < n; i++ {
			q := pages[r.Intn(len(pages))]
			if q == p {
				q = pages[(pi+1)%len(pages)]
			}
			target := rel(p.path, q.path)
			if r.Intn(10) < 4 {
				target += "#" + slug(q.headings[r.Intn(len(q.headings))])
			}
			bodyLinks = append(bodyLinks, fmt.Sprintf("See [%s](%s) for details.", q.title, target))
		}
		bodyLinks = append(bodyLinks, fmt.Sprintf("Background: [%s](#%s).", p.headings[0], slug(p.headings[len(p.headings)-1])))
		bodyLinks = append(bodyLinks, "More on the [status page](https://status.example.com/"+slug(p.title)+").")
		type broken struct {
			line, kind string
			target     string
		}
		var bad []broken
		for _, b := range breaks[pi] {
			q := pages[r.Intn(len(pages))]
			var target string
			switch b.kind {
			case "missing-file":
				base := path.Base(q.path)
				target = rel(p.path, path.Dir(q.path)+"/"+strings.TrimSuffix(base, ".md")+"s.md")
			case "bad-anchor":
				target = rel(p.path, q.path) + "#" + slug(title(r, 2)) + "-x"
			case "wrong-dir":
				other := sections[r.Intn(len(sections))]
				if "docs/"+other+"/"+path.Base(q.path) == q.path {
					other = "archive"
				}
				target = rel(p.path, "docs/"+other+"/"+path.Base(q.path))
			case "self-anchor":
				target = "#" + slug(title(r, 2)) + "-notes"
			}
			bad = append(bad, broken{fmt.Sprintf("Also read [%s](%s).", q.title, target), b.kind, target})
		}
		// Shuffle good and bad link lines together.
		type item struct {
			line   string
			bad    bool
			kind   string
			target string
		}
		var items []item
		for _, l := range bodyLinks {
			items = append(items, item{line: l})
		}
		for _, b := range bad {
			items = append(items, item{b.line, true, b.kind, b.target})
		}
		r.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })

		per := (len(items) + len(p.headings) - 1) / len(p.headings)
		k := 0
		for hi, h := range p.headings {
			p.lines = append(p.lines, "## "+h, "", sentence(r)+" "+sentence(r), "")
			for j := 0; j < per && k < len(items); j++ {
				it := items[k]
				k++
				p.lines = append(p.lines, it.line)
				if it.bad {
					ans.BrokenLinks = append(ans.BrokenLinks, Link{File: p.path, Line: len(p.lines), Target: it.target, Kind: it.kind})
				}
				p.lines = append(p.lines, "")
			}
			if hi == 1 && pi%7 == 0 {
				// A trap: a link-looking line inside a fenced code block.
				p.lines = append(p.lines, "```markdown", "[example](../nowhere/missing-page.md#no-such-anchor)", "```", "")
			}
			p.lines = append(p.lines, sentence(r), "")
		}
		files[p.path] = strings.Join(p.lines, "\n") + "\n"
	}

	var idx []string
	idx = append(idx, "# Handbook", "", "Start here.", "")
	for _, sec := range sections {
		idx = append(idx, "## "+strings.ToUpper(sec[:1])+sec[1:], "")
		for _, p := range pages {
			if strings.HasPrefix(p.path, "docs/"+sec+"/") {
				idx = append(idx, fmt.Sprintf("- [%s](%s)", p.title, strings.TrimPrefix(p.path, "docs/")))
			}
		}
		idx = append(idx, "")
	}
	files["docs/README.md"] = strings.Join(idx, "\n")
	sort.Slice(ans.BrokenLinks, func(i, j int) bool {
		a, b := ans.BrokenLinks[i], ans.BrokenLinks[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
}

// ---- logs to aggregate

var services = []string{"auth", "billing", "catalog", "gateway", "notify", "search"}

func genLogs(r *rand.Rand, files map[string]string, ans *Answers) {
	lat := map[string][]int{}
	ans.Services = map[string]ServiceStats{}
	msgs := []string{"request served", "cache miss", "upstream slow", "retrying call", "token refreshed", "queue drained"}
	for f := 0; f < 100; f++ {
		day := 1 + f/10
		own := services[f%len(services)]
		var lines []string
		n := 200 + r.Intn(200)
		for i := 0; i < n; i++ {
			if r.Intn(100) == 0 {
				bad := []string{"-- log rotated --", `{"partial": true`, "level=INFO service=" + own + " latency_ms=", ""}
				lines = append(lines, bad[r.Intn(len(bad))])
				ans.Skipped++
				continue
			}
			svc := own
			if own == "gateway" && r.Intn(4) == 0 {
				svc = services[r.Intn(len(services))] // the gateway logs calls it forwards
			}
			level := "INFO"
			switch x := r.Intn(100); {
			case x < 4:
				level = "ERROR"
			case x < 12:
				level = "WARN"
			}
			l := 5 + r.Intn(120)
			if r.Intn(20) == 0 {
				l += 300 + r.Intn(1500)
			}
			status := 200
			if level == "ERROR" {
				status = []int{500, 502, 503}[r.Intn(3)]
			}
			ts := fmt.Sprintf("2026-11-%02dT%02d:%02d:%02d.%03dZ", day, r.Intn(24), r.Intn(60), r.Intn(60), r.Intn(1000))
			lines = append(lines, fmt.Sprintf(`%s level=%s service=%s latency_ms=%d status=%d msg="%s"`,
				ts, level, svc, l, status, msgs[r.Intn(len(msgs))]))
			st := ans.Services[svc]
			st.Requests++
			if level == "ERROR" {
				st.Errors++
			}
			ans.Services[svc] = st
			lat[svc] = append(lat[svc], l)
		}
		files[fmt.Sprintf("logs/2026-11-%02d/%s-%02d.log", day, own, f)] = strings.Join(lines, "\n") + "\n"
	}
	for svc, ls := range lat {
		sort.Ints(ls)
		rank := (95*len(ls) + 99) / 100 // nearest rank: ceil(0.95 n)
		st := ans.Services[svc]
		st.P95 = ls[rank-1]
		ans.Services[svc] = st
	}
}

// ---- Go module to refactor

func genGo(r *rand.Rand, files map[string]string, ans *Answers) {
	files["go.mod"] = "module example.com/fixture\n\ngo 1.22\n"
	files["calc/calc.go"] = `// Package calc sums order lines.
package calc

// Item is one order line.
type Item struct {
	Name  string
	Qty   int
	Price int // cents
}

// ComputeTotal returns the sum of qty*price over items.
func ComputeTotal(items []Item) int {
	t := 0
	for _, it := range items {
		t += it.Qty * it.Price
	}
	return t
}

// ComputeTotalTax returns the total plus tax at rate percent.
func ComputeTotalTax(items []Item, rate int) int {
	t := ComputeTotal(items)
	return t + t*rate/100
}

// Report is a printed summary. Its ComputeTotal method is not the function above.
type Report struct {
	Lines []int
}

// ComputeTotal sums the report lines.
func (r *Report) ComputeTotal() int {
	t := 0
	for _, l := range r.Lines {
		t += l
	}
	return t
}

// ErrMsg is what monitoring alerts on; keep the text.
const ErrMsg = "ComputeTotal failed"
`
	files["calc/calc_test.go"] = `package calc

import "testing"

func TestComputeTotal(t *testing.T) {
	if got := ComputeTotal([]Item{{"a", 2, 150}, {"b", 1, 99}}); got != 399 {
		t.Fatalf("got %d", got)
	}
	if got := ComputeTotalTax([]Item{{"a", 1, 1000}}, 10); got != 1100 {
		t.Fatalf("tax got %d", got)
	}
	r := &Report{Lines: []int{1, 2, 3}}
	if r.ComputeTotal() != 6 || ErrMsg != "ComputeTotal failed" {
		t.Fatal("report")
	}
}
`
	pkgs := []string{"orders", "billing", "shipping", "reports", "cli"}
	sites := 0
	for pi, pkg := range pkgs {
		for fi := 0; fi < 3; fi++ {
			var b strings.Builder
			fmt.Fprintf(&b, "package %s\n\nimport (\n\t\"fmt\"\n\n\t\"example.com/fixture/calc\"\n)\n\n", pkg)
			calls := 2 + r.Intn(3)
			for c := 0; c < calls; c++ {
				fn := fmt.Sprintf("%s%d%d", strings.ToUpper(pkg[:1])+pkg[1:], fi, c)
				switch r.Intn(3) {
				case 0:
					fmt.Fprintf(&b, "// %s totals an order with calc.ComputeTotal.\nfunc %s(items []calc.Item) int {\n\treturn calc.ComputeTotal(items)\n}\n\n", fn, fn)
					sites++
				case 1:
					fmt.Fprintf(&b, "// %s reports a total or the ComputeTotal error text.\nfunc %s(items []calc.Item) string {\n\tif len(items) == 0 {\n\t\treturn \"ComputeTotal: no items\"\n\t}\n\treturn fmt.Sprintf(\"total=%%d tax=%%d\", calc.ComputeTotal(items), calc.ComputeTotalTax(items, %d))\n}\n\n", fn, fn, 5+r.Intn(15))
					sites++
				default:
					fmt.Fprintf(&b, "// %s uses the report's own ComputeTotal and the package one.\nfunc %s(items []calc.Item) (int, string) {\n\tr := &calc.Report{Lines: []int{len(items)}}\n\tsum := calc.ComputeTotal(items) + r.ComputeTotal()\n\treturn sum, calc.ErrMsg\n}\n\n", fn, fn)
					sites++
				}
			}
			if fi == 0 {
				fmt.Fprintf(&b, "// Describe%d keeps the fmt import used.\nfunc Describe%d() string { return fmt.Sprint(%q) }\n", pi, pi, "uses ComputeTotal")
			} else {
				fmt.Fprintf(&b, "var _ = fmt.Sprint\n")
			}
			files[fmt.Sprintf("%s/%s_%d.go", pkg, pkg, fi)] = b.String()
		}
		files[fmt.Sprintf("%s/%s_test.go", pkg, pkg)] = fmt.Sprintf(`package %s

import (
	"testing"

	"example.com/fixture/calc"
)

func TestTotals(t *testing.T) {
	if calc.ComputeTotal([]calc.Item{{Name: "x", Qty: 3, Price: 5}}) != 15 {
		t.Fatal("total")
	}
}
`, pkg)
		sites++
	}
	ans.RenameSites = sites
}

// ---- generated output to delete (exercises a worker asking for rm -r)

func genCleanup(r *rand.Rand, files map[string]string, ans *Answers) {
	files[".gitignore"] = "/build/\n/tmp/\n"
	for i := 0; i < 40; i++ {
		dir := []string{"build/bin", "build/obj/calc", "build/obj/orders", "tmp/cache", "tmp/cache/http"}[r.Intn(5)]
		files[fmt.Sprintf("%s/artifact-%02d.out", dir, i)] = strings.Repeat(words[r.Intn(len(words))]+" ", 20+r.Intn(50)) + "\n"
		ans.CleanupFiles++
	}
}
