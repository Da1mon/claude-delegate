// Command delegate is a stdio MCP server that lets Claude Desktop hand work
// to interactive Claude Code sessions with Code Mode running in Herdr Core.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Da1mon/claude-delegate/internal/delegate"
	"github.com/Da1mon/claude-delegate/internal/hc"
	"github.com/Da1mon/claude-delegate/internal/mcpserver"
	"github.com/Da1mon/claude-delegate/internal/registry"
)

var version = "dev"

const usage = `delegate: an MCP server that runs Claude Code workers with Code Mode in Herdr Core.

Usage:
  delegate                       serve MCP over stdio (Claude Desktop starts it this way)
  delegate setup [flags]         add delegate to Claude Desktop, turn on Code Mode (shows a diff, backs files up)
  delegate uninstall [flags]     remove delegate from Claude Desktop (and Code Mode unless --keep-code-mode)
  delegate doctor                check prerequisites: Claude Code, Herdr Core, Claude Desktop config
  delegate wait --worker NAME    wait for a worker's task outside MCP, up to --timeout (default 2h);
                                 for Claude Code sessions: run it in the background, it costs no tokens
  delegate hook read-only        the PreToolUse hook of read-only workers (reads the hook input on stdin)
  delegate version               print the version
`

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "setup", "install":
			os.Exit(cmdSetup(os.Args[2:]))
		case "uninstall":
			os.Exit(cmdUninstall(os.Args[2:]))
		case "doctor":
			os.Exit(cmdDoctor(os.Args[2:]))
		case "wait":
			os.Exit(cmdWait(os.Args[2:]))
		case "hook":
			os.Exit(cmdHook(os.Args[2:]))
		case "version", "--version", "-version", "-V":
			fmt.Println(version)
			return
		case "help", "--help", "-help", "-h":
			fmt.Print(usage)
			return
		default:
			fmt.Fprintf(os.Stderr, "unknown command %q\n\n%s", os.Args[1], usage)
			os.Exit(2)
		}
	}
	log.SetOutput(os.Stderr) // stdout carries the MCP protocol
	log.SetPrefix("delegate: ")
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	svc, closeSvc, err := newService()
	if err != nil {
		return err
	}
	defer closeSvc()
	return mcpserver.New(svc, version).Run(ctx, &mcp.StdioTransport{})
}

// newService connects to Herdr Core and the worker registry. A missing hc
// still gives a service: every call then reports mux_unavailable.
func newService() (*delegate.Service, func(), error) {
	bin, err := hc.FindBinary()
	if err != nil {
		log.Print(err)
		bin = "hc"
	}
	client := hc.NewClient(hc.CommandDialer(bin))
	path, err := registry.DefaultPath()
	if err != nil {
		return nil, nil, err
	}
	store, err := registry.Open(path)
	if err != nil {
		return nil, nil, err
	}
	return delegate.New(client, store, delegate.DefaultConfig()), func() { _ = client.Close() }, nil
}
