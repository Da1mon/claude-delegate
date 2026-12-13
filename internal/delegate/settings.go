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

// WorkerSettingsJSON returns the compact settings JSON for workers.
func WorkerSettingsJSON() (string, error) {
	var v any
	if err := json.Unmarshal(workerSettings, &v); err != nil {
		return "", err
	}
	b, err := json.Marshal(v)
	return string(b), err
}
