package relay

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

// Simulate a mail queue on the loopback interface. No external recipients.
func TestLocalMail(t *testing.T) {
	cfg := accountConfig(t)
	cfg.Accounts.LocalMail = true
	for _, addr := range []string{"smtp.example.org:25", "192.0.2.1:25", "localhost:25", ""} {
		cfg.Accounts.SMTPAddress = addr
		if cfg.Accounts.mailEnabled() {
			t.Fatal("untrusted plaintext transport", addr)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	cfg.Accounts.SMTPAddress = listener.Addr().String()
	cfg.Accounts.SMTPUser = "unexpected"
	if cfg.Accounts.mailEnabled() {
		t.Fatal("credentials in local mode")
	}
	cfg.Accounts.SMTPUser = ""
	if !cfg.Accounts.mailEnabled() {
		t.Fatal("local mail unavailable")
	}

	received := make(chan string, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(4 * time.Second))
		reader := textproto.NewReader(bufio.NewReader(conn))
		fmt.Fprint(conn, "220 local ESMTP\r\n")
		for _, prefix := range []string{"EHLO relay.example.org", "MAIL FROM:<test@example.org>", "RCPT TO:<user@example.org>", "DATA"} {
			line, err := reader.ReadLine()
			if err != nil || !strings.HasPrefix(line, prefix) {
				return
			}
			if prefix != "DATA" {
				fmt.Fprint(conn, "250 OK\r\n")
			}
		}
		fmt.Fprint(conn, "354 Go ahead\r\n")
		body, err := reader.ReadDotBytes()
		if err != nil {
			return
		}
		received <- string(body)
		fmt.Fprint(conn, "250 Accepted\r\n")
	}()
	s := accountServer(t, cfg)
	b := testBrowser{t: t, s: s}
	b.do("POST", "/account/auth/code", map[string]string{"email": "user@example.org", "purpose": "register"}, 200)
	body := <-received
	if !strings.Contains(body, "From: RHelper <test@example.org>") || !strings.Contains(body, cfg.Accounts.PublicURL) {
		t.Fatal("missing sender or origin")
	}
	fields := strings.Split(body, "\n\n")
	if len(fields) < 4 || len(fields[2]) != 8 {
		t.Fatal("invalid confirmation message")
	}
	verified := b.json("POST", "/account/auth/verify", map[string]string{"email": "user@example.org", "purpose": "register", "code": fields[2]})
	b.do("POST", "/account/auth/register", map[string]any{"email": "user@example.org", "password": testPassword, "proof": verified["proof"]}, 200)
	if list := b.do("GET", "/api/devices", nil, 200); strings.TrimSpace(list) != "[]" {
		t.Fatal("new account must be empty")
	}
}

func TestMailFailureInvalidatesCode(t *testing.T) {
	s := accountServer(t, accountConfig(t))
	s.accounts.send = func(string, string, string) error { return errors.New("unavailable") }
	b := testBrowser{t: t, s: s}
	b.do("POST", "/account/auth/code", map[string]string{"email": "user@example.org", "purpose": "register"}, 503)
	if _, ok := s.consume("register:user@example.org", ""); ok {
		t.Fatal("undelivered code still active")
	}
}

func TestHostedOwnerMiniApp(t *testing.T) {
	cfg := accountConfig(t)
	cfg.TelegramBotToken = "fixture"
	cfg.TelegramOwnerID = 42
	s := accountServer(t, cfg)
	b := testBrowser{t: t, s: s}
	app := b.do("GET", "/app", nil, 200)
	if !strings.Contains(app, `data-hosted="1"`) || !strings.Contains(app, "/install-command.js") {
		t.Fatal("Mini App missing hosted installer commands")
	}
	if !strings.Contains(app, "telegram-web-app.js") {
		t.Fatal("missing owner Mini App")
	}
	b.register("user@example.org")
	b.do("GET", "/tgapi/devices", nil, 401)
	b.do("GET", "/tokens", nil, 404)
}
