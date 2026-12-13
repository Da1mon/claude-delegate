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

	bin, err := hc.FindBinary()
	if err != nil {
		// Still serve: every tool then reports mux_unavailable with a hint.
		log.Print(err)
		bin = "hc"
	}
	client := hc.NewClient(hc.CommandDialer(bin))
	defer func() { _ = client.Close() }()

	path, err := registry.DefaultPath()
	if err != nil {
		return err
	}
	store, err := registry.Open(path)
	if err != nil {
		return err
	}
	svc := delegate.New(client, store, delegate.DefaultConfig())
	return mcpserver.New(svc, version).Run(ctx, &mcp.StdioTransport{})
}
