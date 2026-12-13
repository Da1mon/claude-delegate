package delegate

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"
)

// workerSettings is passed to every worker with `claude --settings`. It only
// adds ask/deny rules for risky commands; it does not touch the person's own
// sessions. See worker-settings.json next to this file.
//
//go:embed worker-settings.json
var workerSettings []byte

// Worker profiles.
const (
	ProfileDefault  = "default"
	ProfileReadOnly = "read_only"
)

// Profiles are the profiles start_worker accepts.
var Profiles = []string{ProfileDefault, ProfileReadOnly}

// Efforts are the effort levels Claude Code accepts (--effort).
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

func oneOf(v string, list []string) bool {
	for _, a := range list {
		if v == a {
			return true
		}
	}
	return false
}

// readOnlyDeny are the edit tools a read-only worker may not use. Code Mode
// scripts edit through the same tools, so the rules cover them too.
var readOnlyDeny = []string{"Edit", "Write", "MultiEdit", "NotebookEdit"}

// WorkerSettingsJSON returns the compact settings JSON for the default
// profile.
func WorkerSettingsJSON() (string, error) { return ProfileSettingsJSON(ProfileDefault, "") }

// ProfileSettingsJSON returns the settings JSON for a profile. For the
// read-only profile it adds deny rules for the edit tools and a PreToolUse
// hook, `<self> hook read-only`, that refuses shell commands writing inside
// the project. self is the delegate binary.
func ProfileSettingsJSON(profile, self string) (string, error) {
	var v map[string]any
	if err := json.Unmarshal(workerSettings, &v); err != nil {
		return "", err
	}
	if profile == ProfileReadOnly {
		if self == "" {
			return "", fmt.Errorf("the read-only profile needs the path of the delegate binary")
		}
		perms, _ := v["permissions"].(map[string]any)
		deny, _ := perms["deny"].([]any)
		for _, t := range readOnlyDeny {
			deny = append(deny, t)
		}
		perms["deny"] = deny
		v["hooks"] = map[string]any{
			"PreToolUse": []any{map[string]any{
				"matcher": "Bash",
				"hooks": []any{map[string]any{
					"type": "command",
					// Exit 2 blocks the call: a hook that cannot run (the
					// binary moved) must not let writes through.
					"command": shellQuote(self) + " hook read-only || exit 2",
					"timeout": 10,
				}},
			}},
		}
	}
	b, err := json.Marshal(v)
	return string(b), err
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// workerGuidance is appended to every worker's system prompt: how to work
// so that its context stays small and its last message is a real report.
const workerGuidance = `You are a delegate worker. Another Claude session (the orchestrator) gave you this task through a terminal; it reads only your final message of each turn and cannot see your screen.
- Work in Code Mode scripts: read, search, edit and run inside one script and print only what the next decision needs (counts, failures, the lines you will change). What a script prints is what stays in your context: a script that reads twenty files and prints their summary costs the summary, not the files. Read wide, print narrow.
- Finish before you end your turn. Do not leave commands or agents running in the background at the end of a turn: your last message would be taken as the report while work is still going on. Run long commands in the foreground with a long timeout.
- End every task with a short report: what you did, what you checked, what is left open. If you need a decision from the user, end the turn with the question.`

const readOnlyGuidance = `
- This worker is read-only: do not create, change or delete files in the project, and do not run commands that do (git commit, installs, formatters that rewrite files). Edits are refused. Put scratch files outside the project, for example in your scratchpad or /tmp. Report findings instead of fixing them.`

// WorkerPrompt is the text appended to a worker's system prompt for a
// profile.
func WorkerPrompt(profile string) string {
	if profile == ProfileReadOnly {
		return workerGuidance + readOnlyGuidance
	}
	return workerGuidance
}

// withoutCodeMode turns Code Mode off in a worker settings JSON. Benchmarks
// use it (DELEGATE_CODE_MODE=0) to compare workers with and without it.
func withoutCodeMode(settings string) (string, error) {
	var v map[string]any
	if err := json.Unmarshal([]byte(settings), &v); err != nil {
		return "", err
	}
	env, _ := v["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
		v["env"] = env
	}
	env["CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"] = "0"
	b, err := json.Marshal(v)
	return string(b), err
}
