package setup

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// CodeModeEnv is the variable that turns Code Mode on in Claude Code.
const CodeModeEnv = "CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"

// ServerName is the key of delegate in Claude Desktop's mcpServers.
const ServerName = "delegate"

// Env describes the machine; tests replace it.
type Env struct {
	GOOS   string
	Home   string
	Getenv func(string) string
}

// HostEnv is the real machine.
func HostEnv() (Env, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Env{}, err
	}
	return Env{GOOS: goos, Home: home, Getenv: os.Getenv}, nil
}

// ClaudeDir is Claude Code's config folder: $CLAUDE_CONFIG_DIR or ~/.claude.
func (e Env) ClaudeDir() string {
	if d := e.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(e.Home, ".claude")
}

// SettingsPath is Claude Code's user settings.json.
func (e Env) SettingsPath() string { return filepath.Join(e.ClaudeDir(), "settings.json") }

// StateDir is delegate's state folder: $DELEGATE_STATE_DIR, else
// $XDG_STATE_HOME/claude-delegate, else ~/.local/state/claude-delegate.
func (e Env) StateDir() string {
	if d := e.Getenv("DELEGATE_STATE_DIR"); d != "" {
		return d
	}
	if d := e.Getenv("XDG_STATE_HOME"); d != "" {
		return filepath.Join(d, "claude-delegate")
	}
	return filepath.Join(e.Home, ".local", "state", "claude-delegate")
}

// installRecord says what setup added, so uninstall removes only that.
type installRecord struct {
	AddedCodeMode bool `json:"added_code_mode"`
}

func (e Env) recordPath() string { return filepath.Join(e.StateDir(), "install.json") }

// RecordInstall notes the applied changes: whether setup itself turned Code
// Mode on in settings.json.
func RecordInstall(e Env, applied []Change) error {
	rec := e.readRecord()
	for _, c := range applied {
		if c.Path == e.SettingsPath() {
			rec.AddedCodeMode = true
		}
	}
	b, err := marshal(rec)
	if err != nil {
		return err
	}
	return writeAtomic(e.recordPath(), append(b, '\n'))
}

func (e Env) readRecord() installRecord {
	var rec installRecord
	if b, err := os.ReadFile(e.recordPath()); err == nil {
		_ = json.Unmarshal(b, &rec)
	}
	return rec
}

// AddedCodeMode reports whether setup turned Code Mode on (rather than the
// user before installing).
func (e Env) AddedCodeMode() bool { return e.readRecord().AddedCodeMode }

// ForgetInstall removes the install record.
func (e Env) ForgetInstall() { _ = os.Remove(e.recordPath()) }

// BackupDir is where every file is copied before it is changed.
func (e Env) BackupDir() string { return filepath.Join(e.ClaudeDir(), "backups") }

// DesktopDir is Claude Desktop's config folder.
func (e Env) DesktopDir() string {
	switch e.GOOS {
	case "darwin":
		return filepath.Join(e.Home, "Library", "Application Support", "Claude")
	case "windows":
		if d := e.Getenv("APPDATA"); d != "" {
			return filepath.Join(d, "Claude")
		}
		return filepath.Join(e.Home, "AppData", "Roaming", "Claude")
	default:
		if d := e.Getenv("XDG_CONFIG_HOME"); d != "" {
			return filepath.Join(d, "Claude")
		}
		return filepath.Join(e.Home, ".config", "Claude")
	}
}

// DesktopConfigPath is claude_desktop_config.json.
func (e Env) DesktopConfigPath() string {
	return filepath.Join(e.DesktopDir(), "claude_desktop_config.json")
}

// Change is one file to write.
type Change struct {
	Path    string
	Summary string
	Old     []byte // nil when the file does not exist
	New     []byte
}

// Diff is a unified diff of the change.
func (c Change) Diff() string { return unifiedDiff(c.Path, c.Old, c.New) }

// Options say what to install.
type Options struct {
	Binary   string // command for mcpServers.delegate
	CodeMode bool   // add CodeModeEnv=1 to settings.json env
}

// PlanInstall returns the changes that install delegate; files that are
// already right are left out.
func PlanInstall(e Env, o Options) ([]Change, error) {
	var out []Change
	if o.CodeMode {
		c, err := plan(e.SettingsPath(), "env", CodeModeEnv, json.RawMessage(`"1"`),
			"turn on Code Mode for Claude Code ("+CodeModeEnv+"=1)")
		if err != nil {
			return nil, err
		}
		out = appendChange(out, c)
	}
	// Keep what the user added to the entry (env, args); only the command
	// is ours.
	cmd, err := marshal(o.Binary)
	if err != nil {
		return nil, err
	}
	doc, _ := os.ReadFile(e.DesktopConfigPath())
	existing := getNested(doc, "mcpServers", ServerName)
	set := []member{{"command", cmd}}
	if existing == nil || getKey(existing, "args") == nil {
		set = append(set, member{"args", json.RawMessage("[]")})
	}
	entry := mergeObject(existing, set)
	c, err := plan(e.DesktopConfigPath(), "mcpServers", ServerName, entry,
		"add the delegate MCP server to Claude Desktop")
	if err != nil {
		return nil, err
	}
	return appendChange(out, c), nil
}

// PlanUninstall returns the changes that remove delegate, and Code Mode
// when removeCodeMode.
func PlanUninstall(e Env, removeCodeMode bool) ([]Change, error) {
	keepCodeMode := !removeCodeMode
	var out []Change
	c, err := plan(e.DesktopConfigPath(), "mcpServers", ServerName, nil,
		"remove the delegate MCP server from Claude Desktop")
	if err != nil {
		return nil, err
	}
	out = appendChange(out, c)
	if !keepCodeMode {
		c, err := plan(e.SettingsPath(), "env", CodeModeEnv, nil, "remove "+CodeModeEnv+" from Claude Code settings")
		if err != nil {
			return nil, err
		}
		out = appendChange(out, c)
	}
	return out, nil
}

func appendChange(cs []Change, c *Change) []Change {
	if c == nil {
		return cs
	}
	return append(cs, *c)
}

func plan(path, key, sub string, val json.RawMessage, summary string) (*Change, error) {
	old, err := os.ReadFile(path) //nolint:gosec // our own config paths
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if val == nil {
			return nil, nil
		}
		old = nil
	case err != nil:
		return nil, err
	}
	nw, changed, err := setNested(old, key, sub, val)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON (%w); fix or move it and run again", path, err)
	}
	if !changed {
		return nil, nil
	}
	return &Change{Path: path, Summary: summary, Old: old, New: nw}, nil
}

// Apply backs each file up to backupDir and writes it atomically. It
// returns the backup paths.
func Apply(cs []Change, backupDir string, now time.Time) ([]string, error) {
	var backups []string
	ts := now.Format("20060102-150405")
	for _, c := range cs {
		if c.Old != nil {
			if err := os.MkdirAll(backupDir, 0o700); err != nil {
				return backups, err
			}
			b, err := writeNew(filepath.Join(backupDir, filepath.Base(c.Path)+"."+ts), c.Old)
			if err != nil {
				return backups, err
			}
			backups = append(backups, b)
		}
		if err := writeAtomic(c.Path, c.New); err != nil {
			return backups, err
		}
	}
	return backups, nil
}

// writeNew writes data to base.bak, or base-2.bak and so on if it exists,
// so a backup never replaces an older one.
func writeNew(base string, data []byte) (string, error) {
	for i := 1; ; i++ {
		p := base + ".bak"
		if i > 1 {
			p = fmt.Sprintf("%s-%d.bak", base, i)
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // backup next to our own config
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if _, err := f.Write(data); err != nil {
			_ = f.Close()
			return "", err
		}
		return p, f.Close()
	}
}

func writeAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	mode := fs.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmp.Name(), mode); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Show prints each change with its diff.
func Show(w io.Writer, cs []Change) {
	if len(cs) == 0 {
		_, _ = fmt.Fprintln(w, "Nothing to change: the config is already set up.")
		return
	}
	for _, c := range cs {
		state := "change"
		if c.Old == nil {
			state = "create"
		}
		_, _ = fmt.Fprintf(w, "\n%s %s: %s\n%s", state, c.Path, c.Summary, c.Diff())
	}
	_, _ = fmt.Fprintln(w)
}

// Confirm asks y/N on in; a non-interactive in is an error that tells the
// caller to pass --yes.
func Confirm(in *os.File, out io.Writer, question string) (bool, error) {
	if st, err := in.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return false, errors.New("no terminal to ask for confirmation: review the diff above, then run again with --yes")
	}
	_, _ = fmt.Fprintf(out, "%s [y/N] ", question)
	line, err := bufio.NewReader(in).ReadString('\n')
	ans := strings.ToLower(strings.TrimSpace(line))
	if err != nil && ans == "" {
		return false, errors.New("no answer: review the diff above, then run again with --yes")
	}
	return ans == "y" || ans == "yes", nil
}
