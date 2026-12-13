package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/Da1mon/claude-delegate/internal/registry"
	"github.com/Da1mon/claude-delegate/internal/setup"
)

func selfPath() string {
	p, err := os.Executable()
	if err != nil {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

func cmdSetup(args []string) int {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	dry := fs.Bool("dry-run", false, "show the diff and the checks, change nothing")
	yes := fs.Bool("yes", false, "apply without asking")
	noCodeMode := fs.Bool("no-code-mode", false, "do not add "+setup.CodeModeEnv+"=1 to Claude Code's settings.json")
	binary := fs.String("binary", selfPath(), "path Claude Desktop should start")
	_ = fs.Parse(args)

	env, err := setup.HostEnv()
	if err != nil {
		return fail(err)
	}
	bin, err := filepath.Abs(*binary)
	if err != nil {
		return fail(err)
	}
	fmt.Println("Checking prerequisites:")
	checks := setup.Doctor(context.Background(), env, "")
	setup.PrintChecks(os.Stdout, checks[:2]) // Claude Code and Herdr Core; config is about to change

	changes, err := setup.PlanInstall(env, setup.Options{Binary: bin, CodeMode: !*noCodeMode})
	if err != nil {
		return fail(err)
	}
	setup.Show(os.Stdout, changes)
	if len(changes) == 0 || *dry {
		if *dry && len(changes) > 0 {
			fmt.Println("Dry run: nothing was written.")
		}
		return 0
	}
	if !*yes {
		ok, err := setup.Confirm(os.Stdin, os.Stdout, "Apply these changes?")
		if err != nil {
			return fail(err)
		}
		if !ok {
			fmt.Println("Nothing was changed.")
			return 1
		}
	}
	backups, err := setup.Apply(changes, env.BackupDir(), time.Now())
	for _, b := range backups {
		fmt.Println("backup:", b)
	}
	if err != nil {
		return fail(err)
	}
	if err := setup.RecordInstall(env, changes); err != nil {
		fmt.Fprintln(os.Stderr, "warning: could not record the install:", err)
	}
	fmt.Println("\nDone. Quit Claude Desktop completely (Cmd+Q on macOS, File > Exit on Windows) and open it again.")
	return 0
}

func cmdUninstall(args []string) int {
	fs := flag.NewFlagSet("uninstall", flag.ExitOnError)
	dry := fs.Bool("dry-run", false, "show the diff, change nothing")
	yes := fs.Bool("yes", false, "apply without asking")
	keep := fs.Bool("keep-code-mode", false, "leave "+setup.CodeModeEnv+" in Claude Code's settings.json")
	remove := fs.Bool("remove-code-mode", false, "remove "+setup.CodeModeEnv+" even if it was set before delegate was installed")
	_ = fs.Parse(args)

	env, err := setup.HostEnv()
	if err != nil {
		return fail(err)
	}
	removeCodeMode := !*keep && (*remove || env.AddedCodeMode())
	if !*keep && !removeCodeMode {
		fmt.Println("Leaving " + setup.CodeModeEnv + " in settings.json: delegate setup did not add it (pass --remove-code-mode to remove it anyway).")
	}
	changes, err := setup.PlanUninstall(env, removeCodeMode)
	if err != nil {
		return fail(err)
	}
	setup.Show(os.Stdout, changes)
	if *dry {
		return 0
	}
	if len(changes) > 0 && !*yes {
		ok, err := setup.Confirm(os.Stdin, os.Stdout, "Apply these changes?")
		if err != nil {
			return fail(err)
		}
		if !ok {
			fmt.Println("Nothing was changed.")
			return 1
		}
	}
	backups, err := setup.Apply(changes, env.BackupDir(), time.Now())
	for _, b := range backups {
		fmt.Println("backup:", b)
	}
	if err != nil {
		return fail(err)
	}
	env.ForgetInstall()
	if p, err := registry.DefaultPath(); err == nil {
		for _, f := range []string{p, p + ".lock"} {
			if os.Remove(f) == nil {
				fmt.Println("deleted:", f)
			}
		}
		_ = os.Remove(filepath.Dir(p))
	}
	fmt.Println("\nDone. Workers still running in Herdr are not touched (stop them with `hc kill`).")
	fmt.Println("Restart Claude Desktop. The delegate binary itself is removed by the uninstall script.")
	return 0
}

func cmdDoctor(args []string) int {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	binary := fs.String("binary", selfPath(), "the delegate Claude Desktop should start")
	_ = fs.Parse(args)
	env, err := setup.HostEnv()
	if err != nil {
		return fail(err)
	}
	fmt.Println("delegate", version)
	if !setup.PrintChecks(os.Stdout, setup.Doctor(context.Background(), env, *binary)) {
		return 1
	}
	return 0
}

func fail(err error) int {
	fmt.Fprintln(os.Stderr, "error:", err)
	return 1
}
