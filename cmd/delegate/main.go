// Command delegate is a stdio MCP server that lets Claude Desktop hand work
// to interactive Claude Code sessions with Code Mode running in Herdr Core.
package main

import (
	"context"
	"flag"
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

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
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
