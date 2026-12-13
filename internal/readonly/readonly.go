// Package readonly is the PreToolUse hook of read-only workers: it refuses a
// shell command that writes inside the project folder.
//
// It reads the command the way a careful reviewer would, not the way a shell
// does: output redirections, the write commands (rm, mv, cp, touch, tee,
// sed -i, ...), git commands that change the repository, package installs,
// and find -delete or -exec. A path outside the project (the scratchpad,
// /tmp, /dev/null) passes; a path a variable or ~ leaves unknown is treated
// as inside. What a script or interpreter the command runs writes is not
// judged: this is a safety net, not a sandbox. The edit tools themselves
// (Edit, Write, ...) are denied by permission rules, not here.
package readonly

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Input is the part of Claude Code's hook input the hook reads.
type Input struct {
	ToolName  string `json:"tool_name"`
	Cwd       string `json:"cwd"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
}

// Run reads one hook input from r and writes the decision to w: a deny with
// the reason, or nothing. project is the project folder
// ($CLAUDE_PROJECT_DIR, else the input's cwd). An input that does not parse
// lets the call through: the permission rules still apply.
func Run(r io.Reader, w io.Writer, project string) error {
	var in Input
	if err := json.NewDecoder(r).Decode(&in); err != nil {
		return nil //nolint:nilerr // let the call through; see above
	}
	if in.ToolName != "Bash" || strings.TrimSpace(in.ToolInput.Command) == "" {
		return nil
	}
	cwd := in.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	if project == "" {
		project = cwd
	}
	reason := Judge(in.ToolInput.Command, cwd, project)
	if reason == "" {
		return nil
	}
	out := map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName":            "PreToolUse",
		"permissionDecision":       "deny",
		"permissionDecisionReason": "Not run: this worker is read-only and " + reason + ". Report what should change instead; scratch files go outside the project (your scratchpad or /tmp).",
	}}
	return json.NewEncoder(w).Encode(out)
}

// Judge returns why command would write inside project, or "" when it
// would not.
func Judge(command, cwd, project string) string {
	project = clean(project)
	return judge(command, cwd, project, 0)
}

func judge(command, cwd, project string, depth int) string {
	for _, seg := range segments(command) {
		words := fields(seg)
		if why := redirects(words, cwd, project); why != "" {
			return why
		}
		words = stripRedirects(words)
		if why := judgeWords(words, cwd, project, depth); why != "" {
			return why
		}
	}
	return ""
}

// segments splits a command line into simple commands at ;, &&, ||, |, &
// and newlines, outside quotes.
func segments(s string) []string {
	var out []string
	var b strings.Builder
	var quote rune
	flush := func() {
		if t := strings.TrimSpace(b.String()); t != "" {
			out = append(out, t)
		}
		b.Reset()
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else if r == '\\' && quote == '"' && i+1 < len(rs) {
				b.WriteRune(r)
				i++
				r = rs[i]
			}
			b.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
			b.WriteRune(r)
		case r == '\\' && i+1 < len(rs):
			b.WriteRune(r)
			i++
			b.WriteRune(rs[i])
		case r == ';' || r == '\n' || r == '(' || r == ')' || r == '`':
			flush()
		case r == '|' || r == '&':
			// >& and &> are redirections, not separators.
			if r == '&' && ((i > 0 && rs[i-1] == '>') || (i+1 < len(rs) && rs[i+1] == '>')) {
				b.WriteRune(r)
				continue
			}
			if r == '|' && i > 0 && rs[i-1] == '>' { // >| clobber
				b.WriteRune(r)
				continue
			}
			flush()
			if i+1 < len(rs) && rs[i+1] == r {
				i++
			}
		default:
			b.WriteRune(r)
		}
	}
	flush()
	return out
}

// fields splits a simple command into words, removing quotes. Redirection
// operators become words of their own.
func fields(s string) []string {
	var out []string
	var b strings.Builder
	var quote rune
	inWord := false
	emit := func() {
		if inWord {
			out = append(out, b.String())
		}
		b.Reset()
		inWord = false
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			if r == '\\' && quote == '"' && i+1 < len(rs) {
				i++
				r = rs[i]
			}
			b.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
			inWord = true
		case r == '\\' && i+1 < len(rs):
			i++
			b.WriteRune(rs[i])
			inWord = true
		case r == ' ' || r == '\t':
			emit()
		case r == '>' || r == '<':
			// [n]>, >>, &>, >&, >| as one operator word.
			op := string(r)
			if inWord && (b.String() == "&" || isDigits(b.String())) {
				op = b.String() + op
				b.Reset()
				inWord = false
			} else {
				emit()
			}
			for i+1 < len(rs) && (rs[i+1] == '>' || rs[i+1] == '&' || rs[i+1] == '|') {
				i++
				op += string(rs[i])
			}
			out = append(out, op)
		default:
			b.WriteRune(r)
			inWord = true
		}
	}
	emit()
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isRedirect(w string) bool {
	return strings.ContainsAny(w, "<>") && strings.Trim(w, "0123456789&<>|") == ""
}

// redirects judges the output redirections of a command.
func redirects(words []string, cwd, project string) string {
	for i, w := range words {
		if !isRedirect(w) || !strings.Contains(w, ">") {
			continue
		}
		if i+1 >= len(words) {
			continue
		}
		target := words[i+1]
		// >&2, 2>&1: a descriptor, not a file.
		if strings.HasSuffix(w, "&") || strings.HasPrefix(target, "&") {
			continue
		}
		if inside(target, cwd, project) {
			return fmt.Sprintf("the command writes %s with a redirection", target)
		}
	}
	return ""
}

func stripRedirects(words []string) []string {
	var out []string
	for i := 0; i < len(words); i++ {
		if isRedirect(words[i]) {
			i++ // and its target
			continue
		}
		out = append(out, words[i])
	}
	return out
}

// wrappers run the command that follows them.
var wrappers = map[string]bool{
	"sudo": true, "env": true, "command": true, "builtin": true, "exec": true, "nice": true,
	"nohup": true, "time": true, "timeout": true, "xargs": true, "doas": true, "caffeinate": true,
}

// writers write the files they name.
var writers = map[string]bool{
	"rm": true, "rmdir": true, "unlink": true, "mv": true, "cp": true, "touch": true, "mkdir": true,
	"tee": true, "ln": true, "chmod": true, "chown": true, "chgrp": true, "truncate": true,
	"install": true, "rsync": true, "shred": true, "mkfifo": true, "ditto": true, "patch": true,
}

// gitWrites are git subcommands that change the repository or the work tree.
var gitWrites = map[string]bool{
	"add": true, "am": true, "apply": true, "branch": true, "checkout": true, "cherry-pick": true,
	"clean": true, "commit": true, "fetch": true, "gc": true, "init": true, "merge": true, "mv": true,
	"pull": true, "push": true, "rebase": true, "reset": true, "restore": true, "revert": true,
	"rm": true, "stash": true, "switch": true, "tag": true, "worktree": true, "config": true,
	"submodule": true, "update-index": true, "update-ref": true, "notes": true, "prune": true,
}

// installers change the project's dependencies.
var installers = map[string]map[string]bool{
	"npm":   {"install": true, "i": true, "ci": true, "add": true, "uninstall": true, "remove": true, "update": true, "link": true},
	"pnpm":  {"install": true, "i": true, "add": true, "remove": true, "update": true, "up": true},
	"yarn":  {"install": true, "add": true, "remove": true, "upgrade": true, "": true},
	"bun":   {"install": true, "i": true, "add": true, "remove": true, "update": true},
	"pip":   {"install": true, "uninstall": true},
	"pip3":  {"install": true, "uninstall": true},
	"uv":    {"add": true, "remove": true, "sync": true, "lock": true, "pip": true},
	"go":    {"get": true, "mod": true, "generate": true, "fmt": true},
	"cargo": {"add": true, "remove": true, "update": true, "fmt": true},
	"gofmt": {"-w": true},
}

func judgeWords(words []string, cwd, project string, depth int) string {
	// Skip leading variable assignments and wrappers.
	viaXargs := false
	for len(words) > 0 {
		w := words[0]
		if strings.Contains(w, "=") && !strings.HasPrefix(w, "-") && !strings.HasPrefix(w, "=") && !strings.Contains(w, "/") {
			words = words[1:]
			continue
		}
		if wrappers[filepath.Base(w)] {
			viaXargs = viaXargs || filepath.Base(w) == "xargs"
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || isDigits(strings.TrimRight(words[0], "smhd"))) {
				words = words[1:]
			}
			continue
		}
		break
	}
	if len(words) == 0 {
		return ""
	}
	name := filepath.Base(words[0])
	args := words[1:]
	switch {
	case (name == "sh" || name == "bash" || name == "zsh" || name == "dash") && len(args) >= 2 && args[0] == "-c":
		if depth < 3 {
			return judge(args[1], cwd, project, depth+1)
		}
		return ""
	case name == "cd" && len(args) == 1:
		return ""
	case writers[name] && viaXargs:
		return fmt.Sprintf("`xargs %s` changes files it reads from its input", name)
	case writers[name]:
		paths := nonFlags(args)
		if name == "cp" || name == "ln" || name == "install" || name == "rsync" || name == "ditto" {
			if len(paths) > 0 {
				paths = paths[len(paths)-1:]
			}
		}
		for _, p := range paths {
			if inside(p, cwd, project) {
				return fmt.Sprintf("`%s` changes %s", name, p)
			}
		}
	case name == "sed" || name == "gsed" || name == "perl":
		if files := nonFlags(args); inPlace(name, args) && len(files) > 0 {
			for _, p := range files[1:] {
				if inside(p, cwd, project) {
					return fmt.Sprintf("`%s -i` edits %s", name, p)
				}
			}
		}
	case name == "dd":
		for _, a := range args {
			if p, ok := strings.CutPrefix(a, "of="); ok && inside(p, cwd, project) {
				return fmt.Sprintf("`dd` writes %s", p)
			}
		}
	case name == "find":
		for _, a := range args {
			if a == "-delete" || a == "-exec" || a == "-execdir" || a == "-ok" || a == "-fprint" {
				return fmt.Sprintf("`find %s` may change files", a)
			}
		}
	case name == "git":
		sub := gitSubcommand(args)
		if gitWrites[sub] {
			if sub == "branch" || sub == "tag" || sub == "config" || sub == "stash" || sub == "worktree" || sub == "notes" {
				if listsOnly(sub, args) {
					return ""
				}
			}
			return fmt.Sprintf("`git %s` changes the repository", sub)
		}
	case installers[name] != nil:
		sub := ""
		if s := nonFlags(args); len(s) > 0 {
			sub = s[0]
		}
		if name == "gofmt" {
			for _, a := range args {
				if a == "-w" || a == "-l=false" {
					return "`gofmt -w` rewrites files"
				}
			}
			return ""
		}
		if installers[name][sub] {
			return fmt.Sprintf("`%s %s` changes the project's files", name, sub)
		}
	}
	return ""
}

// gitSubcommand skips git's global options (-C dir, -c k=v, --git-dir=...).
func gitSubcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace":
			i++
		case strings.HasPrefix(a, "-"):
		default:
			return a
		}
	}
	return ""
}

// listsOnly reports whether a git branch/tag/config/stash call only lists or
// reads.
func listsOnly(sub string, args []string) bool {
	i := 0
	for i < len(args) && args[i] != sub {
		i++
	}
	rest := args[min(i+1, len(args)):]
	switch sub {
	case "branch", "tag":
		for _, a := range rest {
			switch a {
			case "-l", "--list", "-a", "--all", "-r", "--remotes", "-v", "-vv", "--show-current", "--contains", "--merged", "--no-merged", "-n":
			default:
				if !strings.HasPrefix(a, "--format") && !strings.HasPrefix(a, "--sort") {
					return false
				}
			}
		}
		return true
	case "config":
		for _, a := range rest {
			if a == "--get" || a == "--get-all" || a == "--list" || a == "-l" || a == "--get-regexp" {
				return true
			}
		}
		return len(nonFlags(rest)) == 1 // git config key: a read
	case "stash":
		return len(rest) > 0 && (rest[0] == "list" || rest[0] == "show")
	case "worktree":
		return len(rest) > 0 && rest[0] == "list"
	case "notes":
		return len(rest) > 0 && (rest[0] == "list" || rest[0] == "show")
	}
	return false
}

func inPlace(name string, args []string) bool {
	for _, a := range args {
		if a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
			return true
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "i") {
			if name == "sed" || name == "gsed" {
				return a == "-i" || strings.HasPrefix(a, "-i") || strings.HasSuffix(a, "i")
			}
			return true // perl -i, -pi, -pie
		}
	}
	return false
}

func nonFlags(args []string) []string {
	var out []string
	for _, a := range args {
		if !strings.HasPrefix(a, "-") || a == "-" {
			out = append(out, a)
		}
	}
	return out
}

// inside reports whether path p (relative to cwd) is in project, or cannot
// be known (a variable, ~, a glob over the project is still inside).
func inside(p, cwd, project string) bool {
	if p == "" {
		return false
	}
	if p == "/dev/null" || p == "/dev/stdout" || p == "/dev/stderr" || strings.HasPrefix(p, "/dev/fd/") {
		return false
	}
	if strings.HasPrefix(p, "$") || strings.HasPrefix(p, "~") {
		home, _ := os.UserHomeDir()
		switch {
		case p == "~" || strings.HasPrefix(p, "~/"):
			if home == "" {
				return true
			}
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		case strings.HasPrefix(p, "$TMPDIR") || strings.HasPrefix(p, "${TMPDIR}"):
			return false
		default:
			return true // unknown
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	p = clean(p)
	rel, err := filepath.Rel(project, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// clean resolves symlinks of the longest existing prefix (macOS /tmp is
// /private/tmp), then cleans the path.
func clean(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	dir, base := filepath.Split(p)
	if dir == "" || dir == p {
		return p
	}
	return filepath.Join(clean(strings.TrimSuffix(dir, string(filepath.Separator))), base)
}
