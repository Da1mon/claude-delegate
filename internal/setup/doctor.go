package setup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Da1mon/claude-delegate/internal/hc"
)

var goos = runtime.GOOS

// MinClaudeVersion is the first Claude Code release with Code Mode.
const MinClaudeVersion = "2.1.323"

// Level is how a check came out: OK, Warn or Fail.
type Level string

// Check levels.
const (
	OK   Level = "ok"
	Warn Level = "warn"
	Fail Level = "FAIL"
)

// Check is one prerequisite.
type Check struct {
	Name   string
	Level  Level
	Detail string
	Fix    string
}

// Doctor checks what delegate needs. binary is the installed delegate, to
// compare with Claude Desktop's config ("" skips that).
func Doctor(ctx context.Context, e Env, binary string) []Check {
	var cs []Check
	cs = append(cs, checkClaude(ctx, e), checkHerdr(ctx))
	cs = append(cs, checkDesktop(e, binary), checkCodeModeSetting(e), checkCodeModeBlockers(e))
	return cs
}

// PrintChecks writes the checks and reports whether none failed.
func PrintChecks(w io.Writer, cs []Check) bool {
	ok := true
	for _, c := range cs {
		_, _ = fmt.Fprintf(w, "[%-4s] %s: %s\n", c.Level, c.Name, c.Detail)
		if c.Fix != "" && c.Level != OK {
			_, _ = fmt.Fprintf(w, "       fix: %s\n", c.Fix)
		}
		if c.Level == Fail {
			ok = false
		}
	}
	return ok
}

func lookPath(e Env, name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	exe := name
	if e.GOOS == "windows" {
		exe += ".exe"
	}
	p := filepath.Join(e.Home, ".local", "bin", exe)
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return p
	}
	return ""
}

var versionRe = regexp.MustCompile(`\d+\.\d+\.\d+`)

func checkClaude(ctx context.Context, e Env) Check {
	c := Check{Name: "Claude Code"}
	bin := e.Getenv("DELEGATE_CLAUDE_BIN")
	if bin == "" {
		bin = lookPath(e, "claude")
	}
	if bin == "" {
		c.Level, c.Detail = Fail, "claude not found in PATH or ~/.local/bin"
		c.Fix = "install Claude Code: https://code.claude.com/docs/en/setup"
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "--version").Output()
	v := versionRe.FindString(string(out))
	if err != nil || v == "" {
		c.Level, c.Detail = Warn, fmt.Sprintf("%s: could not read its version", bin)
		return c
	}
	if versionLess(v, MinClaudeVersion) {
		c.Level, c.Detail = Fail, fmt.Sprintf("%s is %s, Code Mode needs %s or newer", bin, v, MinClaudeVersion)
		c.Fix = "claude update"
		return c
	}
	c.Level, c.Detail = OK, fmt.Sprintf("%s (%s)", v, bin)
	return c
}

func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		x, _ := strconv.Atoi(pa[i])
		y, _ := strconv.Atoi(pb[i])
		if x != y {
			return x < y
		}
	}
	return false
}

func checkHerdr(ctx context.Context) Check {
	c := Check{Name: "Herdr Core"}
	bin, err := hc.FindBinary()
	if err != nil {
		c.Level, c.Detail = Fail, "hc not found"
		c.Fix = "install Herdr Core: https://herdr.dev/core/ (or the Herdr app), then run `hc server start`"
		return c
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, bin, "server", "status", "--json").Output()
	var st struct {
		Version string `json:"version"`
	}
	if err != nil || json.Unmarshal(out, &st) != nil {
		c.Level, c.Detail = Warn, bin+" is installed but its server is not running"
		c.Fix = "open the Herdr app or run `hc server start`"
		return c
	}
	c.Level, c.Detail = OK, fmt.Sprintf("server %s running (%s)", st.Version, bin)
	return c
}

func checkDesktop(e Env, binary string) Check {
	c := Check{Name: "Claude Desktop"}
	if st, err := os.Stat(e.DesktopDir()); err != nil || !st.IsDir() {
		c.Level, c.Detail = Warn, "config folder "+e.DesktopDir()+" not found"
		c.Fix = "install Claude Desktop (https://claude.ai/download) and open it once"
		if e.GOOS == "windows" {
			c.Fix += "; for the Microsoft Store build, edit the config from Settings > Developer > Edit Config"
		}
		return c
	}
	doc, _ := os.ReadFile(e.DesktopConfigPath())
	raw := getNested(doc, "mcpServers", ServerName)
	if raw == nil {
		c.Level, c.Detail = Warn, "delegate is not in "+e.DesktopConfigPath()
		c.Fix = "delegate setup"
		return c
	}
	var entry struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(raw, &entry)
	if _, err := os.Stat(entry.Command); err != nil {
		c.Level, c.Detail = Fail, "delegate entry points to a missing file: "+entry.Command
		c.Fix = "delegate setup"
		return c
	}
	if binary != "" && !samePath(entry.Command, binary) {
		c.Level, c.Detail = Warn, "delegate entry points to "+entry.Command+", not to "+binary
		c.Fix = "delegate setup"
		return c
	}
	c.Level, c.Detail = OK, "delegate configured ("+entry.Command+"); restart Claude Desktop after changes"
	return c
}

func samePath(a, b string) bool {
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	if err1 != nil || err2 != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func checkCodeModeSetting(e Env) Check {
	c := Check{Name: "Code Mode setting"}
	doc, _ := os.ReadFile(e.SettingsPath())
	if v := getNested(doc, "env", CodeModeEnv); v != nil && sameJSON(v, []byte(`"1"`)) {
		c.Level, c.Detail = OK, CodeModeEnv+"=1 in "+e.SettingsPath()
		return c
	}
	// Workers get the variable from delegate anyway; the global setting
	// keeps it on when you resume a worker's session by hand.
	c.Level, c.Detail = Warn, CodeModeEnv+" is not set in "+e.SettingsPath()+
		" (workers still get it; a worker session you resume by hand with claude --resume will not)"
	c.Fix = "delegate setup"
	return c
}

// codeModeBlockers are settings Claude Code's docs list as keeping Code Mode
// off (an API key helper, a gateway, telemetry changes, Bedrock/Vertex).
var codeModeBlockers = []struct{ key, sub, what string }{
	{"apiKeyHelper", "", "apiKeyHelper"},
	{"env", "ANTHROPIC_BASE_URL", "a gateway (ANTHROPIC_BASE_URL)"},
	{"env", "HTTPS_PROXY", "a proxy (HTTPS_PROXY)"},
	{"env", "DISABLE_TELEMETRY", "telemetry turned off (DISABLE_TELEMETRY)"},
	{"env", "CLAUDE_CODE_ENABLE_TELEMETRY", "OpenTelemetry (CLAUDE_CODE_ENABLE_TELEMETRY)"},
	{"env", "CLAUDE_CODE_USE_BEDROCK", "Amazon Bedrock"},
	{"env", "CLAUDE_CODE_USE_VERTEX", "Google Vertex AI"},
}

func checkCodeModeBlockers(e Env) Check {
	c := Check{Name: "Code Mode blockers"}
	doc, _ := os.ReadFile(e.SettingsPath())
	var found []string
	for _, b := range codeModeBlockers {
		var v []byte
		if b.sub == "" {
			v = getKey(doc, b.key)
		} else {
			v = getNested(doc, b.key, b.sub)
		}
		if v != nil {
			found = append(found, b.what)
		}
	}
	if len(found) == 0 {
		c.Level, c.Detail = OK, "none found in "+e.SettingsPath()
		return c
	}
	c.Level, c.Detail = Warn, "settings.json has "+strings.Join(found, ", ")+": these can keep Code Mode off"
	c.Fix = "see https://code.claude.com/docs/en/code-mode; start_worker reports code_mode_unavailable if it stays off"
	return c
}
