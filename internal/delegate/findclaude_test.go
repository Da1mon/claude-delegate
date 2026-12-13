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
	t.Setenv("PATH", t.TempDir())
	if got := FindClaude(t.TempDir()); got != "claude" {
		t.Fatalf("FindClaude = %q, want claude", got)
	}
}
