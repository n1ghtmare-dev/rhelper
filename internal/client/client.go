// Package client talks to the rh-relay controller HTTP API on behalf of
// rh-mcp: device list, pairing, rename/remove and calls to devices.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Config is %USERPROFILE%\.rhelper\controller.json.
type Config struct {
	RelayURL string `json:"relay_url"`
	Token    string `json:"token"`
}

// ConfigEnv overrides the controller config path.
const ConfigEnv = "RH_CONTROLLER_CONFIG"

// ConfigPath returns $RH_CONTROLLER_CONFIG or ~/.rhelper/controller.json.
func ConfigPath() string {
	if p := os.Getenv(ConfigEnv); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(home, ".rhelper", "controller.json")
}

// ValidateRelayURL accepts https, or plain http only for a loopback host,
// and returns the URL without a trailing slash.
func ValidateRelayURL(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("неверный адрес посредника %q", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); !strings.EqualFold(h, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("адрес посредника %q: http разрешён только для localhost, нужен https", raw)
		}
	default:
		return "", fmt.Errorf("адрес посредника %q: нужен https", raw)
	}
	return s, nil
}

// SaveConfig validates cfg and writes it to path (0600, parent dir 0700).
func SaveConfig(path string, cfg Config) error {
	u, err := ValidateRelayURL(cfg.RelayURL)
	if err != nil {
		return err
	}
	cfg.RelayURL = u
	cfg.Token = strings.TrimSpace(cfg.Token)
	if cfg.Token == "" {
		return errors.New("пустой токен")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// Load reads the controller config (ConfigPath) and returns a client.
func Load() (*Client, error) {
	path := ConfigPath()
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("нет %s — выполните: rh-mcp setup --relay URL --token TOKEN", path)
		}
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	u, err := ValidateRelayURL(cfg.RelayURL)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if cfg.Token == "" {
		return nil, fmt.Errorf("%s: нет token — выполните rh-mcp setup", path)
	}
	return New(u, cfg.Token), nil
}

// Client calls the relay with the controller token.
type Client struct {
	base  string
	token string
	http  *http.Client

	mu  sync.Mutex
	oss map[string]string // operating system by the name or id callers use, see OS
}

// New returns a client for relayURL authenticated with token.
func New(relayURL, token string) *Client {
	// No client-wide timeout: calls may legitimately take up to an hour;
	// every request carries a context deadline instead.
	return &Client{base: strings.TrimRight(relayURL, "/"), token: token, http: &http.Client{}}
}

// RelayURL returns the relay base URL.
func (c *Client) RelayURL() string { return c.base }

// apiTimeout bounds non-call API requests.
const apiTimeout = 30 * time.Second

// callGrace is added to the relay's wait: the relay itself gives up at
// timeout_sec + 15 s, so the HTTP request must outlive that.
const callGrace = 30 * time.Second

// Device is one entry of GET /api/devices.
type Device struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Online   bool       `json:"online"`
	Paused   bool       `json:"paused"`
	OS       string     `json:"os"`
	Version  string     `json:"version"`
	LastSeen *time.Time `json:"last_seen"`
}

// Error is a failed call to a device. Code is the relay/agent error string
// (proto.Err* or free text); Error() is a readable Russian message.
type Error struct {
	Device  string
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// httpStatusError is a non-2xx reply of the relay API.
type httpStatusError struct {
	status int
	msg    string
}

func (e *httpStatusError) Error() string {
	switch e.status {
	case http.StatusUnauthorized:
		return "посредник отклонил токен контроллера (проверьте controller.json / rh-mcp setup)"
	case http.StatusTooManyRequests:
		return "посредник: слишком много попыток, подождите минуту (" + e.msg + ")"
	}
	return fmt.Sprintf("посредник: HTTP %d: %s", e.status, e.msg)
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("посредник %s недоступен: %w", c.base, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var e struct {
			Error string `json:"error"`
		}
		msg := strings.TrimSpace(string(b))
		if json.Unmarshal(b, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &httpStatusError{status: resp.StatusCode, msg: msg}
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("посредник: непонятный ответ: %w", err)
	}
	return nil
}

func statusIs(err error, status int) bool {
	var he *httpStatusError
	return errors.As(err, &he) && he.status == status
}

func withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, apiTimeout)
}

// Devices lists all paired devices.
func (c *Client) Devices(ctx context.Context) ([]Device, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	var out []Device
	if err := c.do(ctx, http.MethodGet, "/api/devices", nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Find returns the device with this ID or name (case-insensitive).
func (c *Client) Find(ctx context.Context, device string) (Device, error) {
	list, err := c.Devices(ctx)
	if err != nil {
		return Device{}, err
	}
	for _, d := range list {
		if d.ID == device {
			return d, nil
		}
	}
	for _, d := range list {
		if strings.EqualFold(d.Name, device) {
			return d, nil
		}
	}
	return Device{}, notFound(device)
}

// OS returns the device's operating system ("" if it never connected). It is
// remembered: asking the relay before every command would cost a round trip.
// Rename and Remove, which may free a name for another device, forget it.
func (c *Client) OS(ctx context.Context, device string) (string, error) {
	c.mu.Lock()
	known, ok := c.oss[device]
	c.mu.Unlock()
	if ok {
		return known, nil
	}
	d, err := c.Find(ctx, device)
	if err != nil || d.OS == "" {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.oss == nil {
		c.oss = map[string]string{}
	}
	c.oss[device] = d.OS
	return d.OS, nil
}

func (c *Client) forgetOS() {
	c.mu.Lock()
	c.oss = nil
	c.mu.Unlock()
}

func notFound(device string) error {
	return &Error{Device: device, Code: "not_found", Message: fmt.Sprintf("устройство %q не найдено (список — rh_devices)", device)}
}

// Claim confirms the pairing code shown on a device ("482-913") and names it.
func (c *Client) Claim(ctx context.Context, code, name string) (Device, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	var out struct {
		DeviceID string `json:"device_id"`
		Name     string `json:"name"`
	}
	err := c.do(ctx, http.MethodPost, "/api/pair/claim", map[string]string{"code": code, "name": name}, &out)
	switch {
	case statusIs(err, http.StatusNotFound):
		return Device{}, fmt.Errorf("код %s не найден или истёк (код живёт 10 минут) — запустите привязку на устройстве заново", code)
	case statusIs(err, http.StatusConflict):
		return Device{}, fmt.Errorf("имя %q уже занято — выберите другое", name)
	case err != nil:
		return Device{}, err
	}
	return Device{ID: out.DeviceID, Name: out.Name}, nil
}

// Rename gives the device a new name.
func (c *Client) Rename(ctx context.Context, device, name string) (Device, error) {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	var out Device
	c.forgetOS()
	err := c.do(ctx, http.MethodPatch, "/api/devices/"+url.PathEscape(device), map[string]string{"name": name}, &out)
	switch {
	case statusIs(err, http.StatusNotFound):
		return Device{}, notFound(device)
	case statusIs(err, http.StatusConflict):
		return Device{}, fmt.Errorf("имя %q уже занято", name)
	case err != nil:
		return Device{}, err
	}
	return out, nil
}

// Remove forgets the device on the relay (its agent loses access).
func (c *Client) Remove(ctx context.Context, device string) error {
	ctx, cancel := withTimeout(ctx)
	defer cancel()
	c.forgetOS()
	err := c.do(ctx, http.MethodDelete, "/api/devices/"+url.PathEscape(device), nil, nil)
	if statusIs(err, http.StatusNotFound) {
		return notFound(device)
	}
	return err
}

// Call runs op on device and decodes the result into out (if non-nil).
// For proto.OpExec the timeout comes from the ExecArgs (default 120 s) and is
// sent both inside the args and as the relay's wait time; other ops use the
// relay default (120 s). See CallTimeout.
func (c *Client) Call(ctx context.Context, device, op string, args any, out any) error {
	timeout := 0
	switch a := args.(type) {
	case proto.ExecArgs:
		timeout = a.Normalized().TimeoutSec
	case *proto.ExecArgs:
		timeout = a.Normalized().TimeoutSec
	}
	return c.CallTimeout(ctx, device, op, args, timeout, out)
}

// CallTimeout is Call with an explicit relay wait (seconds; <=0 → 120, max 3600).
// For proto.OpExec, ExecArgs.TimeoutSec is set to the same value.
func (c *Client) CallTimeout(ctx context.Context, device, op string, args any, timeoutSec int, out any) error {
	if timeoutSec <= 0 {
		timeoutSec = proto.ExecDefaultTimeoutSec
	}
	if timeoutSec > proto.ExecMaxTimeoutSec {
		timeoutSec = proto.ExecMaxTimeoutSec
	}
	switch a := args.(type) {
	case proto.ExecArgs:
		a.TimeoutSec = timeoutSec
		args = a
	case *proto.ExecArgs:
		cp := *a
		cp.TimeoutSec = timeoutSec
		args = cp
	}
	var raw json.RawMessage
	if args != nil {
		b, err := json.Marshal(args)
		if err != nil {
			return err
		}
		raw = b
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second+callGrace)
	defer cancel()
	var resp proto.Response
	body := struct {
		Op         string          `json:"op"`
		Args       json.RawMessage `json:"args,omitempty"`
		TimeoutSec int             `json:"timeout_sec"`
	}{op, raw, timeoutSec}
	err := c.do(cctx, http.MethodPost, "/api/devices/"+url.PathEscape(device)+"/call", body, &resp)
	if statusIs(err, http.StatusNotFound) {
		return notFound(device)
	}
	if err != nil {
		return err
	}
	if !resp.OK {
		return c.callError(ctx, device, op, timeoutSec, resp.Error)
	}
	if out != nil && len(resp.Result) > 0 {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("устройство %s: непонятный результат %s: %w", device, op, err)
		}
	}
	return nil
}

// callError turns a Response.Error code into a readable error.
func (c *Client) callError(ctx context.Context, device, op string, timeoutSec int, code string) error {
	e := &Error{Device: device, Code: code}
	switch code {
	case proto.ErrOffline:
		e.Message = fmt.Sprintf("устройство %s офлайн", device)
		if d, err := c.Find(ctx, device); err == nil {
			if d.LastSeen != nil {
				e.Message += " с " + d.LastSeen.Local().Format("02.01.2006 15:04:05")
			} else {
				e.Message += " (ещё ни разу не подключалось)"
			}
		}
	case proto.ErrPaused:
		e.Message = fmt.Sprintf("устройство %s на паузе — пользователь приостановил управление в трее", device)
	case proto.ErrNoDesktop:
		e.Message = "на устройстве никто не вошёл в систему — доступны только команды"
	case proto.ErrTimeout:
		e.Message = fmt.Sprintf("устройство %s не ответило за %d с", device, timeoutSec)
	case proto.ErrDisconnected:
		e.Message = fmt.Sprintf("связь с устройством %s оборвалась во время вызова %s", device, op)
	case proto.ErrUnknownOp:
		e.Message = fmt.Sprintf("агент на устройстве %s не умеет %s (старая версия? — rh_update)", device, op)
	default:
		e.Message = fmt.Sprintf("устройство %s: %s", device, code)
	}
	return e
}
