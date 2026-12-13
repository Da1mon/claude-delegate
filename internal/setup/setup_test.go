package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testEnv(t *testing.T, goos string) Env {
	t.Helper()
	home := t.TempDir()
	vars := map[string]string{"APPDATA": filepath.Join(home, "AppData", "Roaming")}
	return Env{GOOS: goos, Home: home, Getenv: func(k string) string { return vars[k] }}
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestSetNestedKeepsOrderAndFormat(t *testing.T) {
	old := "{\n    \"z\": 1,\n    \"mcpServers\": {\n        \"other\": {\"command\": \"x\"}\n    },\n    \"a\": \"<&>\"\n}"
	got, changed, err := setNested([]byte(old), "mcpServers", "delegate", []byte(`{"command":"/bin/d","args":[]}`))
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	want := `{
    "z": 1,
    "mcpServers": {
        "other": {
            "command": "x"
        },
        "delegate": {
            "command": "/bin/d",
            "args": []
        }
    },
    "a": "<&>"
}`
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}

	back, changed, err := setNested(got, "mcpServers", "delegate", nil)
	if err != nil || !changed {
		t.Fatal(err, changed)
	}
	if strings.Contains(string(back), "delegate") || !strings.Contains(string(back), `"other"`) {
		t.Fatalf("delete failed:\n%s", back)
	}
	gone, _, _ := setNested([]byte(`{"env":{"K":"1"}}`), "env", "K", nil)
	if strings.TrimSpace(string(gone)) != "{}" {
		t.Fatalf("empty env should be dropped: %s", gone)
	}
}

func TestSetNestedRejectsBadJSON(t *testing.T) {
	for _, doc := range []string{`[1]`, `{"a":1} x`, `{"env": 3}`, `{`} {
		if _, _, err := setNested([]byte(doc), "env", "K", []byte(`"1"`)); err == nil {
			t.Errorf("%q: want error", doc)
		}
	}
}

func TestInstallUninstallRoundTrip(t *testing.T) {
	for _, goos := range []string{"darwin", "windows", "linux"} {
		t.Run(goos, func(t *testing.T) {
			e := testEnv(t, goos)
			desktop := e.DesktopConfigPath()
			orig := "{\n  \"mcpServers\": {\n    \"delegate\": {\"command\": \"/old\", \"env\": {\"DELEGATE_MODEL\": \"m\"}}\n  },\n  \"theme\": \"dark\"\n}"
			write(t, desktop, orig)

			cs, err := PlanInstall(e, Options{Binary: "/new/delegate", CodeMode: true})
			if err != nil || len(cs) != 2 {
				t.Fatalf("plan: %v %d", err, len(cs))
			}
			if cs[0].Old != nil || !strings.Contains(cs[1].Diff(), "+      \"command\": \"/new/delegate\"") {
				t.Fatalf("unexpected plan: %+v\n%s", cs[0], cs[1].Diff())
			}
			backups, err := Apply(cs, e.BackupDir(), time.Unix(0, 0))
			if err != nil || len(backups) != 1 || read(t, backups[0]) != orig {
				t.Fatalf("apply: %v %v", err, backups)
			}
			d := read(t, desktop)
			if !strings.Contains(d, `"DELEGATE_MODEL": "m"`) || !strings.Contains(d, `"args": []`) {
				t.Fatalf("user env lost or args missing:\n%s", d)
			}
			if again, _ := PlanInstall(e, Options{Binary: "/new/delegate", CodeMode: true}); len(again) != 0 {
				t.Fatalf("second install should change nothing: %+v", again)
			}

			un, err := PlanUninstall(e, true)
			if err != nil || len(un) != 2 {
				t.Fatalf("uninstall plan: %v %d", err, len(un))
			}
			ub, err := Apply(un, e.BackupDir(), time.Unix(0, 0)) // same second as the install
			if err != nil || len(ub) != 2 || ub[0] == backups[0] || read(t, backups[0]) != orig {
				t.Fatalf("uninstall backups must not replace older ones: %v %v", err, ub)
			}
			if d := read(t, desktop); strings.Contains(d, "delegate") || !strings.Contains(d, `"theme"`) {
				t.Fatalf("uninstall result:\n%s", d)
			}
			if s := read(t, e.SettingsPath()); strings.Contains(s, CodeModeEnv) {
				t.Fatalf("code mode left:\n%s", s)
			}
		})
	}
}

func TestDesktopPaths(t *testing.T) {
	e := Env{Home: "/h", Getenv: func(string) string { return "" }}
	for goos, want := range map[string]string{
		"darwin":  "/h/Library/Application Support/Claude/claude_desktop_config.json",
		"linux":   "/h/.config/Claude/claude_desktop_config.json",
		"windows": "/h/AppData/Roaming/Claude/claude_desktop_config.json",
	} {
		e.GOOS = goos
		if got := filepath.ToSlash(e.DesktopConfigPath()); got != want {
			t.Errorf("%s: %s", goos, got)
		}
	}
}

func TestVersionLess(t *testing.T) {
	cases := []struct {
		a, b string
		less bool
	}{{"2.1.322", "2.1.323", true}, {"2.1.346", "2.1.323", false}, {"2.1.323", "2.1.323", false}, {"2.0.999", "2.1.0", true}, {"10.0.0", "9.9.9", false}}
	for _, c := range cases {
		if versionLess(c.a, c.b) != c.less {
			t.Errorf("%s < %s", c.a, c.b)
		}
	}
}

func TestUnifiedDiff(t *testing.T) {
	a := "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n"
	b := "1\n2\n3\n4\nX\n6\n7\n8\n9\n10\n11\n"
	d := unifiedDiff("f", []byte(a), []byte(b))
	for _, s := range []string{"@@ -2,9 +2,10 @@", "-5\n+X\n", "+11\n"} {
		if !strings.Contains(d, s) {
			t.Errorf("diff lacks %q:\n%s", s, d)
		}
	}
	if unifiedDiff("f", []byte(a), []byte(a)) != "" {
		t.Error("equal files should have no diff")
	}
}

func TestUninstallKeepsUsersOwnCodeMode(t *testing.T) {
	e := testEnv(t, "darwin")
	write(t, e.SettingsPath(), "{\n  \"env\": {\n    \"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE\": \"1\"\n  }\n}\n")
	cs, err := PlanInstall(e, Options{Binary: "/d", CodeMode: true})
	if err != nil || len(cs) != 1 || cs[0].Path != e.DesktopConfigPath() {
		t.Fatalf("only Desktop should change: %v %+v", err, cs)
	}
	if _, err := Apply(cs, e.BackupDir(), time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := RecordInstall(e, cs); err != nil {
		t.Fatal(err)
	}
	if e.AddedCodeMode() {
		t.Fatal("setup did not add Code Mode, the user had it")
	}

	e2 := testEnv(t, "darwin")
	cs2, _ := PlanInstall(e2, Options{Binary: "/d", CodeMode: true})
	_, _ = Apply(cs2, e2.BackupDir(), time.Unix(0, 0))
	_ = RecordInstall(e2, cs2)
	if !e2.AddedCodeMode() {
		t.Fatal("setup added Code Mode and should remember it")
	}
	e2.ForgetInstall()
	if e2.AddedCodeMode() {
		t.Fatal("record not removed")
	}
}
