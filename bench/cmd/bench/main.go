// Command bench measures whether delegating to Claude Code workers with Code
// Mode saves tokens. See bench/README.md.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Da1mon/claude-delegate/bench"
	"github.com/Da1mon/claude-delegate/bench/check"
	"github.com/Da1mon/claude-delegate/bench/fixture"
	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/transcript"
)

const usageText = `bench: token benchmark for delegate.

  bench gen    -out DIR [-seed N]          write the fixture and answers.json
  bench run    [flags]                     run the matrix (see -h)
  bench report -in DIR                     write DIR/report.md from DIR/results.jsonl
  bench check  -task T -repo DIR -fixture DIR -answers FILE
`

func main() {
	if len(os.Args) < 2 {
		fmt.Print(usageText)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "gen":
		err = cmdGen(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "report":
		err = cmdReport(os.Args[2:])
	case "check":
		err = cmdCheck(os.Args[2:])
	default:
		fmt.Print(usageText)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "bench:", err)
		os.Exit(1)
	}
}

func cmdGen(args []string) error {
	fs := flag.NewFlagSet("gen", flag.ExitOnError)
	out := fs.String("out", "", "output dir (fixture goes to DIR/fixture)")
	seed := fs.Int64("seed", 42, "seed")
	_ = fs.Parse(args)
	if *out == "" {
		return errors.New("-out is required")
	}
	_, err := genFixture(*out, *seed)
	return err
}

func genFixture(out string, seed int64) (fixture.Answers, error) {
	fx := filepath.Join(out, "fixture")
	ansPath := filepath.Join(out, "answers.json")
	if b, err := os.ReadFile(ansPath); err == nil { //nolint:gosec // our own output
		var a fixture.Answers
		if json.Unmarshal(b, &a) == nil && a.Seed == seed {
			return a, nil
		}
	}
	_ = os.RemoveAll(fx)
	a, err := fixture.Generate(fx, seed)
	if err != nil {
		return a, err
	}
	b, _ := json.MarshalIndent(a, "", "  ")
	return a, os.WriteFile(ansPath, b, 0o600)
}

func cmdCheck(args []string) error {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	task := fs.String("task", "", "task")
	repo := fs.String("repo", "", "run copy")
	fx := fs.String("fixture", "", "untouched fixture")
	ansPath := fs.String("answers", "", "answers.json")
	_ = fs.Parse(args)
	var a fixture.Answers
	b, err := os.ReadFile(*ansPath)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	s := check.Run(*task, *repo, *fx, a)
	out, _ := json.MarshalIndent(s, "", "  ")
	fmt.Println(string(out))
	return nil
}

// ---- run

type runConfig struct {
	out, model, workerModel, delegateBin, claudeBin, orchSystem, textFile string
	timeout                                                               time.Duration
	seed                                                                  int64
	claudeDir                                                             string
	build                                                                 string
}

// Result is one run, one line of results.jsonl.
type Result struct {
	ID          string         `json:"id"`
	Task        string         `json:"task"`
	Arm         string         `json:"arm"`
	Rep         int            `json:"rep"`
	Start       time.Time      `json:"start"`
	WallMS      int64          `json:"wall_ms"`
	TimedOut    bool           `json:"timed_out,omitempty"`
	Error       string         `json:"error,omitempty"`
	LimitHit    bool           `json:"limit_hit,omitempty"`
	Main        Usage          `json:"main"`   // the Claude the user talks to (orchestrator, or the CLI agent in A/E)
	Worker      Usage          `json:"worker"` // all delegate workers of the run
	Total       Usage          `json:"total"`
	CostUSD     float64        `json:"main_cost_usd"` // claude -p's own estimate for the main agent
	Workers     []WorkerStat   `json:"workers,omitempty"`
	MCPCalls    map[string]int `json:"mcp_calls,omitempty"`
	MCPBytes    int            `json:"mcp_result_bytes"` // bytes delegate returned to the orchestrator
	SendTasks   []string       `json:"send_tasks,omitempty"`
	Answer      string         `json:"answer"`
	Score       check.Score    `json:"score"`
	CodeModeOn  string         `json:"worker_code_mode,omitempty"`
	ReplCalls   int            `json:"repl_calls"`
	MainSession string         `json:"main_session"`
	Build       string         `json:"build"`              // commit the bench and delegate were built from
	Blocked     int            `json:"blocked,omitempty"`  // wait answers with status blocked
	Statuses    map[string]int `json:"statuses,omitempty"` // status values delegate returned (wait, start_worker...)
	ToolErrors  int            `json:"tool_errors,omitempty"`
}

// WorkerStat is one worker of a run.
type WorkerStat struct {
	ID         string `json:"id"`
	ProjectDir string `json:"project_dir"`
	SessionID  string `json:"session_id"`
	CodeMode   string `json:"code_mode"`
	Transcript string `json:"transcript"`
	Usage      Usage  `json:"usage"`
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	home, _ := os.UserHomeDir()
	var c runConfig
	fs.StringVar(&c.out, "out", "", "results dir (default ~/delegate-bench/<time>); rerun with the same dir to resume")
	arms := fs.String("arms", "A,B,C,D,E", "arms: A (CLI alone), B (delegate, no Code Mode), C (delegate + Code Mode), D (C without worker guidance), E (CLI alone + Code Mode)")
	tasks := fs.String("tasks", strings.Join(bench.TaskOrder, ","), "tasks: links, stats, rename, cleanup, control")
	reps := fs.Int("reps", 3, "runs per task and arm")
	fs.StringVar(&c.model, "model", "claude-opus-5-5", "model of the main agent (orchestrator or CLI)")
	fs.StringVar(&c.workerModel, "worker-model", "", "worker model (default: -model)")
	fs.Int64Var(&c.seed, "seed", 42, "fixture seed")
	fs.DurationVar(&c.timeout, "timeout", 15*time.Minute, "per-run limit")
	fs.StringVar(&c.delegateBin, "delegate", "", "delegate binary (default: build this checkout into DIR/bin)")
	fs.StringVar(&c.claudeBin, "claude", "claude", "claude binary")
	fs.StringVar(&c.orchSystem, "orch-system", "desktop", "orchestrator system prompt: desktop (Desktop-like, prompts/orchestrator-system.md) or default (Claude Code's)")
	fs.StringVar(&c.textFile, "text", "", "JSON file with instructions/tool description overrides for delegate (DELEGATE_TEXT_FILE)")
	startAt := fs.String("start-at", "", "local time HH:MM to start at (waits until then)")
	dry := fs.Bool("dry-run", false, "print the plan and exit")
	limitWait := fs.Duration("limit-wait", 30*time.Minute, "on a usage limit, wait this long and retry the run")
	limitMax := fs.Duration("limit-max-wait", 10*time.Hour, "give up after waiting this long in total for limits")
	_ = fs.Parse(args)
	if c.workerModel == "" {
		c.workerModel = c.model
	}
	if c.out == "" {
		c.out = filepath.Join(home, "delegate-bench", time.Now().Format("20060102-1504"))
	}
	c.claudeDir = filepath.Join(home, ".claude")
	if v := os.Getenv("CLAUDE_CONFIG_DIR"); v != "" {
		c.claudeDir = v
	}
	for _, a := range bench.SplitList(*arms) {
		if _, ok := bench.Arms[a]; !ok {
			return fmt.Errorf("unknown arm %q", a)
		}
	}
	for _, t := range bench.SplitList(*tasks) {
		if _, ok := bench.Tasks[t]; !ok {
			return fmt.Errorf("unknown task %q", t)
		}
	}

	// Plan: rep-major, arms shuffled per task so no arm always runs first.
	type job struct {
		task, arm string
		rep       int
	}
	var jobs []job
	rng := rand.New(rand.NewSource(c.seed))
	for rep := 1; rep <= *reps; rep++ {
		for _, t := range bench.SplitList(*tasks) {
			as := bench.SplitList(*arms)
			rng.Shuffle(len(as), func(i, j int) { as[i], as[j] = as[j], as[i] })
			for _, a := range as {
				jobs = append(jobs, job{t, a, rep})
			}
		}
	}
	fmt.Printf("bench: %d runs into %s (model %s, workers %s)\n", len(jobs), c.out, c.model, c.workerModel)
	if *dry {
		for _, j := range jobs {
			fmt.Printf("  %s-%s-%d\n", j.task, j.arm, j.rep)
		}
		return nil
	}
	if err := os.MkdirAll(c.out, 0o755); err != nil {
		return err
	}
	out, err := filepath.EvalSymlinks(c.out)
	if err != nil {
		return err
	}
	c.out = out
	if *startAt != "" {
		if err := waitUntil(*startAt); err != nil {
			return err
		}
	}
	ans, err := genFixture(c.out, c.seed)
	if err != nil {
		return err
	}
	if c.delegateBin == "" {
		c.delegateBin = filepath.Join(c.out, "bin", "delegate")
		cmd := exec.Command("go", "build", "-o", c.delegateBin, "./cmd/delegate")
		cmd.Dir = repoRoot()
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("build delegate: %v\n%s", err, b)
		}
	}
	if b, err := exec.Command("git", "-C", repoRoot(), "describe", "--always", "--dirty", "--tags").Output(); err == nil {
		c.build = strings.TrimSpace(string(b))
	}
	fmt.Printf("bench: build %s\n", c.build)
	if err := writeMeta(c, *arms, *tasks, *reps); err != nil {
		return err
	}

	waited := time.Duration(0)
	for i := 0; i < len(jobs); i++ {
		j := jobs[i]
		id := fmt.Sprintf("%s-%s-%d", j.task, j.arm, j.rep)
		if _, err := os.Stat(filepath.Join(c.out, "runs", id, "result.json")); err == nil {
			fmt.Printf("[%d/%d] %s: done before, skipped\n", i+1, len(jobs), id)
			continue
		}
		fmt.Printf("[%d/%d] %s %s ... ", i+1, len(jobs), time.Now().Format("15:04"), id)
		r := runOne(c, ans, j.task, bench.Arms[j.arm], j.rep, id)
		if r.LimitHit {
			_ = os.Rename(filepath.Join(c.out, "runs", id), filepath.Join(c.out, "runs", fmt.Sprintf("%s.limit-%d", id, time.Now().Unix())))
			if waited >= *limitMax {
				fmt.Println("usage limit; waited too long, stopping. Rerun the same command to resume.")
				break
			}
			fmt.Printf("usage limit; waiting %s and retrying\n", *limitWait)
			time.Sleep(*limitWait)
			waited += *limitWait
			i--
			continue
		}
		fmt.Printf("pass=%v score=%.2f total=%.0f main=%.0f worker=%.0f repl=%d %s %s\n", r.Score.Pass, r.Score.Score,
			r.Total.Weighted, r.Main.Weighted, r.Worker.Weighted, r.ReplCalls, time.Duration(r.WallMS)*time.Millisecond, r.Error)
		if err := appendResult(c.out, r); err != nil {
			return err
		}
		_ = writeReport(c.out)
	}
	return writeReport(c.out)
}

func waitUntil(hhmm string) error {
	t, err := time.ParseInLocation("15:04", hhmm, time.Local)
	if err != nil {
		return fmt.Errorf("-start-at: %w", err)
	}
	now := time.Now()
	at := time.Date(now.Year(), now.Month(), now.Day(), t.Hour(), t.Minute(), 0, 0, time.Local)
	if at.Before(now) {
		at = at.Add(24 * time.Hour)
	}
	fmt.Printf("bench: waiting until %s\n", at.Format("2006-01-02 15:04"))
	time.Sleep(time.Until(at))
	return nil
}

func repoRoot() string {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}").Output()
	if err != nil {
		return "."
	}
	return strings.TrimSpace(string(out))
}

func writeMeta(c runConfig, arms, tasks string, reps int) error {
	ver, _ := exec.Command(c.claudeBin, "--version").Output()
	commit, _ := exec.Command("git", "-C", repoRoot(), "rev-parse", "--short", "HEAD").Output()
	m := map[string]any{
		"started": time.Now(), "arms": arms, "tasks": tasks, "reps": reps, "model": c.model, "worker_model": c.workerModel,
		"seed": c.seed, "claude_version": strings.TrimSpace(string(ver)), "commit": strings.TrimSpace(string(commit)),
		"orch_system": c.orchSystem, "text_file": c.textFile, "delegate": c.delegateBin,
	}
	b, _ := json.MarshalIndent(m, "", "  ")
	return os.WriteFile(filepath.Join(c.out, "meta.json"), b, 0o600)
}

func appendResult(out string, r Result) error {
	f, err := os.OpenFile(filepath.Join(out, "results.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	return json.NewEncoder(f).Encode(r)
}

func runOne(c runConfig, ans fixture.Answers, task string, arm bench.Arm, rep int, id string) Result {
	r := Result{ID: id, Task: task, Arm: arm.Name, Rep: rep, Start: time.Now().UTC(), Build: c.build}
	dir := filepath.Join(c.out, "runs", id)
	_ = os.RemoveAll(dir)
	repo := filepath.Join(dir, "repo")
	if err := copyFixture(filepath.Join(c.out, "fixture"), repo); err != nil {
		r.Error = "copy: " + err.Error()
		return r
	}
	prompt := bench.Prompt(task, repo)
	sid := newUUID()
	r.MainSession = sid

	var cwd string
	argv := []string{"-p", prompt, "--model", c.model, "--session-id", sid, "--output-format", "json"}
	env := os.Environ()
	if arm.Delegate {
		cwd = filepath.Join(dir, "orchestrator")
		_ = os.MkdirAll(cwd, 0o755)
		state := filepath.Join(dir, "state")
		_ = os.MkdirAll(state, 0o755)
		denv := delegateEnv(c, arm, dir)
		cfg := map[string]any{"mcpServers": map[string]any{"delegate": map[string]any{
			"type": "stdio", "command": c.delegateBin, "args": []string{}, "env": denv}}}
		b, _ := json.MarshalIndent(cfg, "", "  ")
		mcpPath := filepath.Join(dir, "mcp.json")
		_ = os.WriteFile(mcpPath, b, 0o600)
		argv = append(argv, "--tools", "", "--mcp-config", mcpPath, "--strict-mcp-config",
			"--allowedTools", "mcp__delegate", "--permission-mode", "default")
		if c.orchSystem == "desktop" {
			argv = append(argv, "--system-prompt", bench.OrchestratorSystem)
		}
		env = append(env, "MCP_TOOL_TIMEOUT=300000")
	} else {
		cwd = repo
		cm := "0"
		if arm.CodeMode {
			cm = "1"
		}
		argv = append(argv, "--permission-mode", "auto", "--strict-mcp-config",
			"--settings", `{"env":{"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE":"`+cm+`"}}`)
		env = append(env, "CLAUDE_CODE_EXPERIMENTAL_CODE_MODE="+cm)
	}

	ctx, cancel := context.WithTimeout(context.Background(), c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.claudeBin, argv...)
	cmd.Dir = cwd
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	stderr, _ := os.Create(filepath.Join(dir, "main.stderr")) //nolint:gosec // our run dir
	cmd.Stderr = stderr
	start := time.Now()
	stdout, err := cmd.Output()
	r.WallMS = time.Since(start).Milliseconds()
	_ = stderr.Close()
	_ = os.WriteFile(filepath.Join(dir, "main.json"), stdout, 0o600)
	if ctx.Err() != nil {
		r.TimedOut = true
		r.Error = "timeout"
	} else if err != nil {
		r.Error = "claude: " + err.Error()
	}
	var res struct {
		IsError bool    `json:"is_error"`
		Result  string  `json:"result"`
		Cost    float64 `json:"total_cost_usd"`
		Subtype string  `json:"subtype"`
	}
	if json.Unmarshal(stdout, &res) == nil {
		r.Answer = res.Result
		r.CostUSD = res.Cost
		if res.IsError {
			r.Error = strings.TrimSpace(r.Error + " " + res.Subtype + ": " + trunc(res.Result, 300))
		}
	}
	low := strings.ToLower(r.Answer + " " + r.Error + readFileQuiet(filepath.Join(dir, "main.stderr")))
	if strings.Contains(low, "usage limit") || strings.Contains(low, "limit reached") || strings.Contains(low, "rate limit") {
		r.LimitHit = true
	}

	if p, err := transcript.Path(c.claudeDir, cwd, sid); err == nil {
		r.Main = readUsage(p)
	}
	r.Total.add(r.Main)
	r.ReplCalls = r.Main.Tools["REPL"]

	if arm.Delegate {
		r.SendTasks = sendTasks(filepath.Join(dir, "state", "workers.json"))
		collectWorkers(c, arm, dir, &r)
		readTrace(filepath.Join(dir, "trace.jsonl"), &r)
	}
	r.Score = check.Run(task, repo, filepath.Join(c.out, "fixture"), ans)
	b, _ := json.MarshalIndent(r, "", "  ")
	_ = os.WriteFile(filepath.Join(dir, "result.json"), b, 0o600)
	return r
}

func delegateEnv(c runConfig, arm bench.Arm, dir string) map[string]string {
	env := map[string]string{
		"DELEGATE_STATE_DIR":  filepath.Join(dir, "state"),
		"DELEGATE_TRACE_FILE": filepath.Join(dir, "trace.jsonl"),
		"DELEGATE_MODEL":      c.workerModel,
		"DELEGATE_CODE_MODE":  "0",
		"PATH":                os.Getenv("PATH"),
		"HOME":                os.Getenv("HOME"),
	}
	if arm.CodeMode {
		env["DELEGATE_CODE_MODE"] = "1"
	}
	if arm.NoGuidance {
		env["DELEGATE_WORKER_GUIDANCE"] = "0"
	}
	if c.textFile != "" {
		env["DELEGATE_TEXT_FILE"] = c.textFile
	}
	for _, k := range []string{"XDG_STATE_HOME", "DELEGATE_HC_BIN", "CLAUDE_CONFIG_DIR", "DELEGATE_CLAUDE_BIN"} {
		if v := os.Getenv(k); v != "" {
			env[k] = v
		}
	}
	return env
}

// collectWorkers reads the workers' transcripts, then stops them.
func collectWorkers(c runConfig, arm bench.Arm, dir string, r *Result) {
	var ids []string
	store, err := registry.Open(filepath.Join(dir, "state", "workers.json"))
	if err == nil {
		ws, _ := store.List()
		for _, w := range ws {
			p, _ := transcript.Path(c.claudeDir, w.ProjectDir, w.SessionID)
			u := readUsage(p)
			r.Workers = append(r.Workers, WorkerStat{ID: w.ID, ProjectDir: w.ProjectDir, SessionID: w.SessionID,
				CodeMode: w.CodeMode, Transcript: p, Usage: u})
			r.Worker.add(u)
			r.CodeModeOn = w.CodeMode
			ids = append(ids, w.ID)
		}
	}
	r.Total.add(r.Worker)
	r.ReplCalls += r.Worker.Tools["REPL"]
	stopWorkers(c, arm, dir, ids)
}

// stopWorkers asks a fresh delegate process (same state dir) to stop every worker.
func stopWorkers(c runConfig, arm bench.Arm, dir string, ids []string) {
	if len(ids) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.Command(c.delegateBin)
	for k, v := range delegateEnv(c, arm, dir) {
		if k == "DELEGATE_TRACE_FILE" {
			continue
		}
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "bench", Version: "1"}, nil).
		Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		return
	}
	defer func() { _ = cs.Close() }()
	for _, id := range ids {
		_, _ = cs.CallTool(ctx, &mcp.CallToolParams{Name: "stop_worker", Arguments: map[string]any{"worker": id}})
	}
}

func readTrace(path string, r *Result) {
	f, err := os.Open(path) //nolint:gosec // our run dir
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	r.MCPCalls = map[string]int{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e struct {
			Tool   string `json:"tool"`
			Bytes  int    `json:"result_bytes"`
			Status string `json:"status"`
			Error  bool   `json:"is_error"`
		}
		if json.Unmarshal(sc.Bytes(), &e) == nil {
			if e.Status == "blocked" {
				r.Blocked++
			}
			if e.Status != "" {
				if r.Statuses == nil {
					r.Statuses = map[string]int{}
				}
				r.Statuses[e.Tool+":"+e.Status]++
			}
			if e.Error {
				r.ToolErrors++
			}
			r.MCPCalls[e.Tool]++
			r.MCPBytes += e.Bytes
		}
	}
}

func sendTasks(path string) []string {
	store, err := registry.Open(path)
	if err != nil {
		return nil
	}
	ws, _ := store.List()
	var out []string
	for _, w := range ws {
		for _, t := range w.Tasks {
			out = append(out, t.Prompt)
		}
	}
	return out
}

func copyFixture(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	if b, err := exec.Command("cp", "-R", src, dst).CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, b)
	}
	for _, a := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=bench", "-c", "user.email=bench@example.com", "commit", "-qm", "fixture"}} {
		cmd := exec.Command("git", a...)
		cmd.Dir = dst
		if b, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %v: %v: %s", a, err, b)
		}
	}
	return nil
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.New(rand.NewSource(time.Now().UnixNano())).Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func readFileQuiet(p string) string {
	b, _ := os.ReadFile(p) //nolint:gosec // our run dir
	return string(b)
}
