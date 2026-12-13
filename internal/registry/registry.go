// Package registry persists worker handles, so delegate itself keeps no
// state in memory: a restart of Claude Desktop or of delegate finds every
// worker again.
package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// Task is one prompt sent to a worker.
type Task struct {
	ID     int    `json:"id"`
	Prompt string `json:"prompt"`
	// TurnIndex is how many turns the transcript had when the task was
	// sent: the task's own turn is the first matching prompt from there.
	TurnIndex int       `json:"turn_index"`
	SentAt    time.Time `json:"sent_at"`
	// InterimSeen identifies the interim answer wait has already reported
	// for the task: the next wait holds until the worker goes on.
	InterimSeen string `json:"interim_seen,omitempty"`
}

// Worker is a handle: one interactive Claude Code session in one terminal.
type Worker struct {
	ID         string    `json:"id"`
	Terminal   string    `json:"terminal"`
	ProjectDir string    `json:"project_dir"`
	SessionID  string    `json:"session_id"`
	Model      string    `json:"model"`
	Effort     string    `json:"effort,omitempty"`
	Profile    string    `json:"profile,omitempty"`
	CodeMode   string    `json:"code_mode"`
	CreatedAt  time.Time `json:"created_at"`
	Tasks      []Task    `json:"tasks,omitempty"`
	// Startup dialogs already answered, kept here so that another delegate
	// process (the wait command, a restarted server) does not answer them
	// again.
	AnsweredTrust   bool `json:"answered_trust,omitempty"`
	AnsweredConsent bool `json:"answered_consent,omitempty"`
}

// LastTask returns the newest task, if any.
func (w Worker) LastTask() (Task, bool) {
	if len(w.Tasks) == 0 {
		return Task{}, false
	}
	return w.Tasks[len(w.Tasks)-1], true
}

// ErrNotFound is returned for an unknown worker id.
var ErrNotFound = errors.New("worker not found")

// Store is a JSON file guarded by an advisory lock, so several delegate
// processes (one per Desktop window) can share it.
type Store struct {
	path string
}

// Open returns a store at path, creating its directory.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	return &Store{path: path}, nil
}

// DefaultPath is $DELEGATE_STATE_DIR/workers.json, else
// $XDG_STATE_HOME/claude-delegate/workers.json, else
// ~/.local/state/claude-delegate/workers.json.
func DefaultPath() (string, error) {
	if d := os.Getenv("DELEGATE_STATE_DIR"); d != "" {
		return filepath.Join(d, "workers.json"), nil
	}
	base := os.Getenv("XDG_STATE_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(base, "claude-delegate", "workers.json"), nil
}

type file struct {
	Workers map[string]Worker `json:"workers"`
}

// Update runs fn on the current workers under the lock and saves the result.
func (s *Store) Update(fn func(map[string]Worker) error) error {
	return s.locked(true, fn)
}

// View runs fn on the current workers under a shared lock.
func (s *Store) View(fn func(map[string]Worker) error) error {
	return s.locked(false, fn)
}

// Get returns one worker.
func (s *Store) Get(id string) (Worker, error) {
	var w Worker
	err := s.View(func(m map[string]Worker) error {
		var ok bool
		if w, ok = m[id]; !ok {
			return fmt.Errorf("%w: %q", ErrNotFound, id)
		}
		return nil
	})
	return w, err
}

// List returns all workers sorted by id.
func (s *Store) List() ([]Worker, error) {
	var out []Worker
	err := s.View(func(m map[string]Worker) error {
		for _, w := range m {
			out = append(out, w)
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

func (s *Store) locked(write bool, fn func(map[string]Worker) error) error {
	lf, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lf.Close() }()
	if err := lockFile(lf, write); err != nil {
		return err
	}
	defer func() { _ = unlockFile(lf) }()

	var f file
	b, err := os.ReadFile(s.path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &f); err != nil {
			return fmt.Errorf("registry %s is corrupt: %w", s.path, err)
		}
	}
	if f.Workers == nil {
		f.Workers = map[string]Worker{}
	}
	if err := fn(f.Workers); err != nil {
		return err
	}
	if !write {
		return nil
	}
	out, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
