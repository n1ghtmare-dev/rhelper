// Command rh-relay is the RHelper relay: devices connect to it over
// WebSocket, the controller (rh-mcp) calls them through its HTTP API.
//
//	rh-relay serve --data /opt/rhelper/data
//	rh-relay token new --data /opt/rhelper/data
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/relay"
	"github.com/n1ghtmare-dev/rhelper/internal/version"
	"golang.org/x/term"
)

const defaultData = "/opt/rhelper/data"

func usage() {
	fmt.Fprintf(os.Stderr, "usage:\n  rh-relay serve --data DIR\n  rh-relay token new --data DIR\n")
	os.Exit(2)
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		data := fs.String("data", defaultData, "data directory (relay.json, devices.json)")
		fs.Parse(os.Args[2:])
		if err := serve(*data); err != nil {
			fmt.Fprintln(os.Stderr, "rh-relay:", err)
			os.Exit(1)
		}
	case "token":
		if len(os.Args) < 3 || os.Args[2] != "new" {
			usage()
		}
		fs := flag.NewFlagSet("token new", flag.ExitOnError)
		data := fs.String("data", defaultData, "data directory (relay.json)")
		fs.Parse(os.Args[3:])
		tok, err := relay.AddControllerToken(*data)
		if err != nil {
			fmt.Fprintln(os.Stderr, "rh-relay:", err)
			os.Exit(1)
		}
		fmt.Println(tok)
	case "admin-password":
		fs := flag.NewFlagSet("admin-password", flag.ExitOnError)
		data := fs.String("data", defaultData, "data directory (relay.json)")
		fs.Parse(os.Args[2:])
		fmt.Fprint(os.Stderr, "admin password: ")
		var line string
		if fd := int(os.Stdin.Fd()); term.IsTerminal(fd) {
			secret, err := term.ReadPassword(fd)
			fmt.Fprintln(os.Stderr)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			line = string(secret)
		} else {
			line, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		}
		if err := relay.SetAdminPassword(*data, strings.TrimRight(line, "\r\n")); err != nil {
			fmt.Fprintln(os.Stderr, "rh-relay:", err)
			os.Exit(1)
		}
		fmt.Fprintln(os.Stderr, "ok; restart rh-relay to apply")
	case "version", "--version", "-v":
		fmt.Println(version.Version)
	default:
		usage()
	}
}

func serve(data string) error {
	cfg, err := relay.LoadConfig(data)
	if err != nil {
		return fmt.Errorf("load config (create it with `rh-relay token new --data %s`): %w", data, err)
	}
	s, err := relay.New(cfg)
	if err != nil {
		return err
	}
	defer s.Close()
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		// No Read/WriteTimeout: calls may legitimately last up to an hour.
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Info("rh-relay listening", "addr", cfg.Listen, "version", version.Version, "devices", len(s.Store().List()))
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("rh-relay shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := hs.Shutdown(sctx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}
