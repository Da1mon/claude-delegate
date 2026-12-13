package delegate

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Da1mon/claude-delegate/internal/hc"
)

// Error codes returned to the MCP client.
const (
	CodeMuxUnavailable      = "mux_unavailable"
	CodeWorkerNotFound      = "worker_not_found"
	CodeWorkerExists        = "worker_exists"
	CodeWorkerDead          = "worker_dead"
	CodeWorkerBusy          = "worker_busy"
	CodeWorkerBlocked       = "worker_blocked"
	CodeWorkerNotBlocked    = "worker_not_blocked"
	CodeCodeModeUnavailable = "code_mode_unavailable"
	CodeStartupStuck        = "startup_stuck"
	CodeContextFull         = "context_full"
	CodeInvalidArgs         = "invalid_args"
	CodeTaskNotFound        = "task_not_found"
	CodeTranscriptNotFound  = "transcript_not_found"
	CodeInternal            = "internal"
)

// Error is a tool error with a stable code and a hint for the orchestrator.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
	// Screen is the worker's visible screen where it helps (blocked, stuck).
	Screen string `json:"screen,omitempty"`
}

func (e *Error) Error() string {
	b, _ := json.Marshal(e)
	return string(b)
}

func errf(code, hint, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Hint: hint}
}

// CodeOf returns the code of err, or "".
func CodeOf(err error) string {
	var de *Error
	if errors.As(err, &de) {
		return de.Code
	}
	return ""
}

const hintStartHerdr = "Herdr Core is not running. Ask the user to open the Herdr app or run `hc server start`, then try again."

// fromHC maps a core error to a delegate error.
func fromHC(err error, worker string) error {
	if err == nil {
		return nil
	}
	var de *Error
	if errors.As(err, &de) {
		return err
	}
	if errors.Is(err, hc.ErrUnavailable) {
		return &Error{Code: CodeMuxUnavailable, Message: err.Error(), Hint: hintStartHerdr}
	}
	switch hc.KindOf(err) {
	case "unavailable", "unreachable", "hc_missing":
		return &Error{Code: CodeMuxUnavailable, Message: err.Error(), Hint: hintStartHerdr}
	case "not_found", "finished":
		return errf(CodeWorkerDead, "Stop the worker with stop_worker and start it again with start_worker.",
			"worker %q's terminal is gone: %v", worker, err)
	case "blocked", "status_mismatch":
		return errf(CodeWorkerBlocked, "Read the question with wait, ask the user, then answer with respond.",
			"worker %q is waiting for an answer: %v", worker, err)
	case "name_taken":
		return errf(CodeWorkerExists, "Pick another name or stop the old worker.", "%v", err)
	case "invalid_params":
		return errf(CodeInvalidArgs, "", "%v", err)
	}
	return &Error{Code: CodeInternal, Message: err.Error()}
}
