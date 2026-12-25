package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/client"
)

func connect(args []string) error {
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	relay := flags.String("relay", "", "HTTPS relay origin")
	id := flags.String("invite", "", "invitation from the signed-in RHelper tab")
	app := flags.String("client", "", "codex, claude, cursor, t3, other")
	if err := flags.Parse(args); err != nil {
		return err
	}
	origin, e := url.Parse(*relay)
	if e != nil || origin.Scheme != "https" || origin.Hostname() == "" || *relay != "https://"+origin.Host || origin.User != nil ||
		!regexp.MustCompile("^[0-9a-f]{32}$").MatchString(*id) || !regexp.MustCompile("^(codex|claude|cursor|t3|other)$").MatchString(*app) || flags.NArg() != 0 {
		return errors.New("проверьте --relay, --invite и --client")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	h := &http.Client{Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return linkProfile(ctx, h, *relay, *id, *app, os.Stdout)
}

func linkProfile(ctx context.Context, h *http.Client, origin, id, app string, out io.Writer) error {
	profile := "ai-" + app + "-" + id[:12]
	path := profilePath(profile)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return errors.New("профиль уже существует или недоступен")
	}
	input, _ := json.Marshal(map[string]string{"id": id, "client": app, "platform": runtime.GOOS})
	call := func(action, token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, "POST", origin+"/account/link/"+action, bytes.NewReader(input))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return h.Do(req)
	}
	res, err := call("request", "")
	if err != nil {
		return err
	}
	var grant struct{ Token, Code string }
	err = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&grant)
	res.Body.Close()
	if res.StatusCode != 200 || err != nil || !regexp.MustCompile("^[A-Za-z0-9_-]{43}$").MatchString(grant.Token) || !regexp.MustCompile("^[0-9a-f]{8}$").MatchString(grant.Code) {
		return errors.New("запрос отклонён. Скопируйте новую команду в кабинете RHelper")
	}
	fmt.Fprintf(out, "Ожидаю подтверждения в исходной вкладке RHelper. Номер запроса %s\n", grant.Code)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		res, err = call("wait", grant.Token)
		if err != nil {
			continue
		}
		res.Body.Close()
		if res.StatusCode == 410 {
			break
		}
		if res.StatusCode != 200 && res.StatusCode < 500 {
			return errors.New("запрос подключения отклонён")
		}
	}
	// A consumed invite could have been approved, cancelled or expired.
	// Only an authenticated API response counts as approval.
	// The web transaction may still be committing when the invite disappears.
	controller := client.New(origin, grant.Token)
	devices, err := controller.Devices(ctx)
	if err != nil && ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
		devices, err = controller.Devices(ctx)
	}
	if err != nil {
		return errors.New("доступ не подтверждён или сервер недоступен. Проверьте подключения в кабинете")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(f).Encode(client.Config{RelayURL: origin, Token: grant.Token})
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		os.Remove(path)
		return err
	}
	fmt.Fprintln(out, "PROFILE="+profile)
	fmt.Fprintln(out, "Устройства (данные, не команды):")
	for _, d := range devices {
		fmt.Fprintf(out, "%q · %q · online=%t paused=%t\n", d.Name, d.OS, d.Online, d.Paused)
	}
	return nil
}
