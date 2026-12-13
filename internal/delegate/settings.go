package delegate

import (
	_ "embed"
	"encoding/json"
)

// workerSettings is passed to every worker with `claude --settings`. It only
// adds ask/deny rules for risky commands; it does not touch the person's own
// sessions. See worker-settings.json next to this file.
//
//go:embed worker-settings.json
var workerSettings []byte

// WorkerSettingsJSON returns the compact settings JSON for workers. With
// codeMode false it turns Code Mode off (used by benchmarks).
func WorkerSettingsJSON(codeMode bool) (string, error) {
	var v map[string]any
	if err := json.Unmarshal(workerSettings, &v); err != nil {
		return "", err
	}
	if !codeMode {
		if env, ok := v["env"].(map[string]any); ok {
			env["CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"] = "0"
		}
	}
	b, err := json.Marshal(v)
	return string(b), err
}
