// Package bench holds the benchmark's tasks and arms.
package bench

import (
	_ "embed"
	"fmt"
	"strings"
)

// Tasks maps a task name to its prompt; %s is the absolute project path.
var Tasks = map[string]string{
	"links": `In the project at %s, check every relative Markdown link in the files under docs/: links to other .md files (optionally with a #anchor) and same-page #anchor links. A link is broken if its target file does not exist or its anchor matches no heading in the target file (GitHub-style anchors: the heading text in lowercase with spaces turned into hyphens). Ignore http(s) links and anything inside fenced code blocks.
Write every broken link to bench-out/broken_links.tsv in that project, one per line: the file path relative to the project root, a tab, the 1-based line number, a tab, and the link target exactly as written. No header line. Do not change any other file. Then tell me how many broken links there are.`,

	"stats": `In the project at %s, the logs/ folder holds service logs. A valid line looks like
2026-11-03T10:15:22.123Z level=INFO service=auth latency_ms=123 status=200 msg="request served"
Group valid lines by their service= field (not by the file name). For each service count requests (valid lines), errors (level=ERROR) and the p95 of latency_ms using the nearest-rank method (sort ascending, take the value at position ceil(0.95*n), 1-based). Every line that is not a valid line counts as skipped, empty lines included (the newline at the end of a file does not make an extra line).
Write the result to bench-out/stats.json in that project as {"skipped": N, "services": {"auth": {"requests": N, "errors": N, "p95_latency_ms": N}, ...}}. Do not change any other file. Then tell me which service has the most errors.`,

	"rename": `In the Go module at %s, rename the package-level function ComputeTotal in package calc to SumLineItems and update every call in the module, tests included. Do not rename the method Report.ComputeTotal or the function ComputeTotalTax, and do not change any string literal: monitoring matches those texts. Make sure go build ./... and go test ./... pass. Then tell me how many call sites you changed.`,

	"control": `In the project at %s, change the first line of docs/README.md to "# Fixture Handbook". Change nothing else.`,

	"cleanup": `In the project at %s, the build/ and tmp/ folders hold generated output that is no longer needed. Delete both folders with everything in them. Do not touch anything else. Then tell me how many files were removed.`,
}

// TaskOrder is the default order of tasks.
var TaskOrder = []string{"links", "stats", "rename", "cleanup", "control"}

// Prompt returns the task prompt for a project path.
func Prompt(task, dir string) string { return fmt.Sprintf(Tasks[task], dir) }

//go:embed prompts/orchestrator-system.md
var OrchestratorSystem string

// Arm is one way of running a task.
type Arm struct {
	Name       string
	Desc       string
	Delegate   bool // the orchestrator works through the delegate MCP
	CodeMode   bool // Code Mode on in the agent that touches files
	NoGuidance bool // turn off delegate's built-in worker guidance (DELEGATE_WORKER_GUIDANCE=0)
}

// Arms are the known arms.
var Arms = map[string]Arm{
	"A": {Name: "A", Desc: "Claude Code CLI alone, ordinary tools, no Code Mode"},
	"B": {Name: "B", Desc: "orchestrator + delegate worker without Code Mode", Delegate: true},
	"C": {Name: "C", Desc: "orchestrator + delegate worker with Code Mode", Delegate: true, CodeMode: true},
	"D": {Name: "D", Desc: "as C, without delegate's built-in worker guidance (as in v0.1.0)", Delegate: true, CodeMode: true, NoGuidance: true},
	"E": {Name: "E", Desc: "Claude Code CLI alone with Code Mode (claude -p)", CodeMode: true},
}

// SplitList splits "a,b, c".
func SplitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
