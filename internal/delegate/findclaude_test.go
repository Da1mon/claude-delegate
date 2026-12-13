package delegate

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFindClaudeFallsBackToLocalBin(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX executable")
	}
	home := t.TempDir()
	bin := filepath.Join(home, ".local", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(bin, "claude")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/usr/bin:/bin") // what Claude Desktop gives an MCP server
	t.Setenv("SHELL", "")
	if got := FindClaude(home); got != want {
		t.Fatalf("FindClaude = %q, want %q", got, want)
	}
}

func TestFindClaudePrefersPATH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a POSIX executable")
	}
	dir := t.TempDir()
	want := filepath.Join(dir, "claude")
	if err := os.WriteFile(want, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if got := FindClaude(t.TempDir()); got != want {
		t.Fatalf("FindClaude = %q, want %q", got, want)
	}
}

func TestFindClaudeBareNameWhenMissing(t *testing.T) {
	if _, err := os.Stat("/opt/homebrew/bin/claude"); err == nil {
		t.Skip("claude is installed with Homebrew here")
	}
	if _, err := os.Stat("/usr/local/bin/claude"); err == nil {
		t.Skip("claude is installed in /usr/local/bin here")
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("SHELL", "")
	if got := FindClaude(t.TempDir()); got != "claude" {
		t.Fatalf("FindClaude = %q, want claude", got)
	}
}
