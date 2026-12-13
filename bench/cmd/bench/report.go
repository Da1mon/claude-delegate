package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Da1mon/claude-delegate/bench"
)

func cmdReport(args []string) error {
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	in := fs.String("in", "", "results dir")
	_ = fs.Parse(args)
	if *in == "" {
		return fmt.Errorf("-in is required")
	}
	if err := writeReport(*in); err != nil {
		return err
	}
	b, _ := os.ReadFile(filepath.Join(*in, "report.md")) //nolint:gosec // our output
	fmt.Print(string(b))
	return nil
}

func loadResults(dir string) ([]Result, error) {
	f, err := os.Open(filepath.Join(dir, "results.jsonl")) //nolint:gosec // our output
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	last := map[string]Result{} // a resumed run may repeat an id: keep the last
	var order []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4<<20), 4<<20)
	for sc.Scan() {
		var r Result
		if json.Unmarshal(sc.Bytes(), &r) == nil {
			if _, ok := last[r.ID]; !ok {
				order = append(order, r.ID)
			}
			last[r.ID] = r
		}
	}
	var out []Result
	for _, id := range order {
		out = append(out, last[id])
	}
	return out, sc.Err()
}

type stat struct{ med, lo, hi float64 }

func stats(v []float64) stat {
	if len(v) == 0 {
		return stat{}
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	m := s[len(s)/2]
	if len(s)%2 == 0 {
		m = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	return stat{m, s[0], s[len(s)-1]}
}

func k(v float64) string {
	switch {
	case v >= 1e6:
		return fmt.Sprintf("%.2fM", v/1e6)
	case v >= 1e3:
		return fmt.Sprintf("%.0fk", v/1e3)
	}
	return fmt.Sprintf("%.0f", v)
}

func (s stat) tok() string {
	if s.lo == s.hi {
		return k(s.med)
	}
	return fmt.Sprintf("%s (%s–%s)", k(s.med), k(s.lo), k(s.hi))
}

func (s stat) num() string {
	if s.lo == s.hi {
		return fmt.Sprintf("%.0f", s.med)
	}
	return fmt.Sprintf("%.0f (%.0f–%.0f)", s.med, s.lo, s.hi)
}

func (s stat) dur() string {
	f := func(ms float64) string { return (time.Duration(ms) * time.Millisecond).Round(time.Second).String() }
	if s.lo == s.hi {
		return f(s.med)
	}
	return fmt.Sprintf("%s (%s–%s)", f(s.med), f(s.lo), f(s.hi))
}

func writeReport(dir string) error {
	rs, err := loadResults(dir)
	if err != nil {
		return err
	}
	var meta map[string]any
	if b, err := os.ReadFile(filepath.Join(dir, "meta.json")); err == nil { //nolint:gosec // our output
		_ = json.Unmarshal(b, &meta)
	}
	type key struct{ task, arm string }
	groups := map[key][]Result{}
	var tasks, arms []string
	seenT, seenA := map[string]bool{}, map[string]bool{}
	for _, r := range rs {
		groups[key{r.Task, r.Arm}] = append(groups[key{r.Task, r.Arm}], r)
		if !seenT[r.Task] {
			seenT[r.Task] = true
			tasks = append(tasks, r.Task)
		}
		if !seenA[r.Arm] {
			seenA[r.Arm] = true
			arms = append(arms, r.Arm)
		}
	}
	sort.Strings(arms)
	var b strings.Builder
	fmt.Fprintf(&b, "# delegate benchmark\n\n")
	if meta != nil {
		fmt.Fprintf(&b, "Model %v, workers %v, Claude Code %v, commit %v, seed %v, orchestrator prompt %v.\n\n",
			meta["model"], meta["worker_model"], meta["claude_version"], meta["commit"], meta["seed"], meta["orch_system"])
	}
	builds := map[string]int{}
	for _, r := range rs {
		builds[r.Build]++
	}
	fmt.Fprintf(&b, "Builds (runs): %v.\n\n", builds)
	fmt.Fprintf(&b, "Arms:\n")
	for _, a := range arms {
		fmt.Fprintf(&b, "- **%s**: %s\n", a, bench.Arms[a].Desc)
	}
	fmt.Fprintf(&b, "\nTokens are input-token equivalents (input + 1.25×cache write + 0.1×cache read + 5×output), "+
		"a stand-in for subscription usage. Main = the Claude the user talks to (Desktop orchestrator, or the CLI agent in A/E). "+
		"Peak context = the largest prompt the main agent sent in one call. Median (min–max).\n\n")

	armTotal := map[string]float64{}
	armMain := map[string]float64{}
	// The summary only adds up tasks that every arm ran.
	full := map[string]bool{}
	for _, t := range tasks {
		full[t] = true
		for _, a := range arms {
			if len(groups[key{t, a}]) == 0 {
				full[t] = false
			}
		}
	}
	for _, t := range tasks {
		fmt.Fprintf(&b, "## %s\n\n", t)
		fmt.Fprintf(&b, "| arm | pass | score | total tokens | main tokens | worker tokens | main peak context | model calls | tool calls (REPL) | MCP bytes to main | wall |\n")
		fmt.Fprintf(&b, "|---|---|---|---|---|---|---|---|---|---|---|\n")
		for _, a := range arms {
			g := groups[key{t, a}]
			if len(g) == 0 {
				continue
			}
			var score, total, main, worker, peak, calls, calls2, repl, mcpb, wall []float64
			pass := 0
			for _, r := range g {
				if r.Score.Pass {
					pass++
				}
				score = append(score, r.Score.Score)
				total = append(total, r.Total.Weighted)
				main = append(main, r.Main.Weighted)
				worker = append(worker, r.Worker.Weighted)
				peak = append(peak, float64(r.Main.PeakContext))
				calls = append(calls, float64(r.Main.Responses+r.Worker.Responses))
				repl = append(repl, float64(r.ReplCalls))
				calls2 = append(calls2, float64(sumTools(r.Main.Tools)+sumTools(r.Worker.Tools)))
				mcpb = append(mcpb, float64(r.MCPBytes))
				wall = append(wall, float64(r.WallMS))
			}
			if full[t] {
				armTotal[a] += stats(total).med
				armMain[a] += stats(main).med
			}
			fmt.Fprintf(&b, "| %s | %d/%d | %.2f | %s | %s | %s | %s | %s | %s | %s | %s |\n", a, pass, len(g), stats(score).med,
				stats(total).tok(), stats(main).tok(), stats(worker).tok(), stats(peak).tok(), stats(calls).num(),
				stats(calls2).num()+" ("+stats(repl).num()+")", stats(mcpb).tok(), stats(wall).dur())
		}
		fmt.Fprintln(&b)
	}

	if base := armTotal["A"]; base > 0 {
		fmt.Fprintf(&b, "## Summary (sum of medians over the tasks every arm ran)\n\n| arm | total tokens | vs A | main tokens | vs A |\n|---|---|---|---|---|\n")
		for _, a := range arms {
			fmt.Fprintf(&b, "| %s | %s | %.0f%% | %s | %.0f%% |\n", a, k(armTotal[a]), 100*armTotal[a]/base, k(armMain[a]), 100*armMain[a]/armMain["A"])
		}
		fmt.Fprintln(&b)
	}

	var raw Usage
	for _, r := range rs {
		raw.add(r.Total)
	}
	fmt.Fprintf(&b, "## Usage of the whole run\n\n%d runs; input %s, output %s, cache write %s, cache read %s; %s input-token equivalents.\n\n",
		len(rs), k(float64(raw.Input)), k(float64(raw.Output)), k(float64(raw.CacheWrite)), k(float64(raw.CacheRead)), k(raw.Weighted))

	var probs []string
	for _, r := range rs {
		var p []string
		for st, n := range r.Statuses {
			if strings.HasSuffix(st, ":stalled") || strings.HasSuffix(st, ":error") || strings.HasSuffix(st, ":dead") {
				p = append(p, fmt.Sprintf("%s x%d", st, n))
			}
		}
		if r.ToolErrors > 0 {
			p = append(p, fmt.Sprintf("%d delegate tool errors", r.ToolErrors))
		}
		if r.Blocked > 0 {
			p = append(p, fmt.Sprintf("worker blocked %d times (respond calls: %d)", r.Blocked, r.MCPCalls["respond"]))
		}
		if r.Error != "" {
			p = append(p, r.Error)
		}
		if !r.Score.Pass {
			p = append(p, "check: "+strings.ReplaceAll(r.Score.Detail, "\n", " "))
		}
		if bench.Arms[r.Arm].Delegate && len(r.Workers) == 0 {
			p = append(p, "no worker started")
		}
		if bench.Arms[r.Arm].CodeMode && r.ReplCalls == 0 {
			p = append(p, "Code Mode on but no REPL calls")
		}
		if bench.Arms[r.Arm].Delegate && r.CodeModeOn != "" && (r.CodeModeOn == "on") != bench.Arms[r.Arm].CodeMode {
			p = append(p, "worker code_mode="+r.CodeModeOn)
		}
		if len(p) > 0 {
			probs = append(probs, fmt.Sprintf("- %s: %s", r.ID, trunc(strings.Join(p, "; "), 400)))
		}
	}
	if len(probs) > 0 {
		fmt.Fprintf(&b, "## Problems\n\n%s\n", strings.Join(probs, "\n"))
	}
	return os.WriteFile(filepath.Join(dir, "report.md"), []byte(b.String()), 0o600)
}

func sumTools(m map[string]int) int {
	n := 0
	for _, v := range m {
		n += v
	}
	return n
}
