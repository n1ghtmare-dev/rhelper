// Command rh-mcp is the MCP server (stdio) that lets Claude Code manage the
// user's devices through rh-relay.
//
//	rh-mcp [serve]                       — MCP over stdin/stdout (for Claude Code)
//	rh-mcp setup --relay URL --token T   — write ~/.rhelper/controller.json
//	rh-mcp version
//
// stdout carries the MCP protocol only; all logs go to stderr.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/mcpserver"
	"github.com/n1ghtmare-dev/rhelper/internal/version"
)

func usage() {
	fmt.Fprintf(os.Stderr, "usage:\n  rh-mcp [serve]\n  rh-mcp setup --relay URL --token TOKEN [--config PATH]\n  rh-mcp version\n")
	os.Exit(2)
}

func main() {
	// Never let a log line reach stdout (it would break the MCP stream).
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "setup":
		fs := flag.NewFlagSet("setup", flag.ExitOnError)
		relayURL := fs.String("relay", "", "relay URL, e.g. https://rh.indigosmart.ru")
		token := fs.String("token", "", "controller token (rh-relay token new)")
		path := fs.String("config", client.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		if *relayURL == "" || *token == "" {
			usage()
		}
		if err = client.SaveConfig(*path, client.Config{RelayURL: *relayURL, Token: *token}); err == nil {
			fmt.Fprintln(os.Stderr, "Сохранено:", *path)
		}
	case "version", "--version", "-v":
		fmt.Println(version.Version)
	default:
		usage()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "rh-mcp:", err)
		os.Exit(1)
	}
}

func serve() error {
	c, err := client.Load()
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return mcpserver.New(c).Run(ctx, &mcp.StdioTransport{})
}
