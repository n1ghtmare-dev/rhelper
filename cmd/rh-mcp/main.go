// Command rh-mcp is the MCP server (stdio) that lets MCP clients manage the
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
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/n1ghtmare-dev/rhelper/internal/client"
	"github.com/n1ghtmare-dev/rhelper/internal/mcpserver"
	"github.com/n1ghtmare-dev/rhelper/internal/version"
	"golang.org/x/term"
)

func usage() {
	fmt.Fprintf(os.Stderr, "usage:\n  rh-mcp [serve [--profile NAME]]\n  rh-mcp setup --relay URL [--token TOKEN] [--config PATH | --profile NAME]\n  rh-mcp connect --relay URL --invite ID --client CLIENT\n  rh-mcp version\n")
	os.Exit(2)
}

func profilePath(name string) string {
	if !regexp.MustCompile("^[a-z0-9-]{1,32}$").MatchString(name) {
		usage()
	}
	return filepath.Join(filepath.Dir(client.ConfigPath()), "controller-"+name+".json")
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
		if len(os.Args) > 2 {
			fs := flag.NewFlagSet("serve", flag.ExitOnError)
			profile := fs.String("profile", "", "client profile")
			fs.Parse(os.Args[2:])
			if *profile != "" {
				if err = os.Setenv(client.ConfigEnv, profilePath(*profile)); err != nil {
					break
				}
			}
		}
		err = serve()
	case "connect":
		err = connect(os.Args[2:])
	case "setup":
		fs := flag.NewFlagSet("setup", flag.ExitOnError)
		relayURL := fs.String("relay", "", "relay URL, e.g. https://relay.example.org")
		token := fs.String("token", "", "controller token (rh-relay token new)")
		profile := fs.String("profile", "", "client profile")
		path := fs.String("config", client.ConfigPath(), "config file")
		fs.Parse(os.Args[2:])
		if *profile != "" {
			*path = profilePath(*profile)
		}
		if *relayURL != "" && *token == "" && term.IsTerminal(int(os.Stdin.Fd())) {
			fmt.Fprint(os.Stderr, "Вставьте ключ RHelper и нажмите Enter (ввод скрыт) ")
			secret, e := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			if e != nil {
				err = e
				break
			}
			*token = strings.TrimSpace(string(secret))
		}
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
