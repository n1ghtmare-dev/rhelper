package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Reconnect delays (variables so tests can shorten them).
var (
	backoffMin = time.Second
	backoffMax = 30 * time.Second
	// unauthorizedBackoff: after a 401 (device unpaired on the relay) the
	// agent retries rarely — the secret will not start working by itself
	// unless the relay's devices.json is restored.
	unauthorizedBackoff = 10 * time.Minute
)

const (
	// stableAfter: a connection that lived longer than this resets the backoff.
	stableAfter  = 30 * time.Second
	dialTimeout  = 30 * time.Second
	writeTimeout = 30 * time.Second
	// The relay pings every 25 s; the agent pings too, so a silently dead
	// network (no FIN/RST) is noticed on this side as well.
	pingEvery   = 30 * time.Second
	pingTimeout = 15 * time.Second
	// readLimit bounds one request from the relay (file_write carries base64 data).
	readLimit = 96 << 20
)

// Options are optional settings of Run. They are passed as a trailing
// variadic argument so callers that need none keep the plain
// Run(ctx, cfg, d, hello) form; only the first Options value is used.
type Options struct {
	// OnEvent, if set, receives every Event sent by the relay (e.g.
	// proto.EventRenamed). It runs on the connection's read goroutine, so it
	// must return quickly.
	OnEvent func(proto.Event)
	// OnOnline, if set, is called with true once a connection is up (Hello
	// sent) and with false when it drops.
	OnOnline func(online bool)
	// Paused, if set, is the live pause state (State.Paused): it is sent as
	// Event{paused} right after every Hello (true or false, so the relay
	// never keeps a stale pause), and again on every PausedChanged signal
	// while connected. Without it cfg.Paused is sent once, if true.
	Paused        func() bool
	PausedChanged <-chan struct{}
}

// Run keeps the device connected to the relay until ctx is done: it dials
// /ws/device with the device secret, sends hello (DeviceID defaults to
// cfg.DeviceID), then the pause (see Options.Paused), and serves requests,
// each in its own goroutine. After a drop it waits with exponential backoff
// (1s, 2s, ... 30s, +-20% jitter; reset after a connection that lived >30s)
// and reconnects; after a 401 (device removed on the relay) it waits
// unauthorizedBackoff (10 min) instead and logs that once. Requests run on
// ctx, not on the connection (R10), so they outlive a reconnect. It returns
// ctx.Err() when ctx is done, or an error right away only if cfg.RelayURL is
// not a valid http(s) URL (a permanent error).
func Run(ctx context.Context, cfg Config, d *Dispatcher, hello proto.Hello, opts ...Options) error {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	u, err := wsURL(cfg.RelayURL)
	if err != nil {
		return err
	}
	if hello.DeviceID == "" {
		hello.DeviceID = cfg.DeviceID
	}
	b := backoff{min: backoffMin, max: backoffMax}
	rejected := false // the last attempt got a 401 (logged once per streak)
	for {
		lived, err := session(ctx, u, cfg, d, hello, o)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if lived > stableAfter {
			b.reset()
		}
		var wait time.Duration
		if errors.Is(err, errUnauthorized) {
			wait = unauthorizedBackoff
			if !rejected {
				slog.Error("relay rejected the device secret: the device was probably removed (rh_unpair); pair it again. Retrying every "+wait.String(), "err", err)
			}
			rejected = true
		} else {
			rejected = false
			wait = b.next()
			slog.Warn("relay connection lost", "err", err, "connected_for", lived.Round(time.Second).String(), "retry_in", wait.Round(time.Millisecond).String())
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
}

// errUnauthorized: the relay refused the device secret (HTTP 401).
var errUnauthorized = errors.New("relay rejected the device secret (device removed?)")

// session runs one connection. lived is how long it stayed up after Hello
// (0 if it never got that far).
func session(ctx context.Context, u string, cfg Config, d *Dispatcher, hello proto.Hello, o Options) (lived time.Duration, err error) {
	dctx, cancel := context.WithTimeout(ctx, dialTimeout)
	ws, resp, err := websocket.Dial(dctx, u, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer " + cfg.Secret}},
	})
	cancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusUnauthorized {
			return 0, errUnauthorized
		}
		return 0, fmt.Errorf("dial: %w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(readLimit)

	cctx, ccancel := context.WithCancel(ctx)
	defer ccancel() // stops this connection's goroutines (not the handlers, see below)
	c := &conn{ws: ws}
	if err := c.writeJSON(cctx, hello); err != nil {
		return 0, fmt.Errorf("send hello: %w", err)
	}
	sendPaused := func(on bool) error {
		return c.writeJSON(cctx, proto.Event{Event: proto.EventPaused, Value: &on})
	}
	if o.Paused != nil {
		if err := sendPaused(o.Paused()); err != nil {
			return 0, fmt.Errorf("send paused: %w", err)
		}
	} else if cfg.Paused {
		if err := sendPaused(true); err != nil {
			return 0, fmt.Errorf("send paused: %w", err)
		}
	}
	connected := time.Now()
	slog.Info("connected to relay", "url", u, "device_id", hello.DeviceID)
	if o.OnOnline != nil {
		o.OnOnline(true)
		defer o.OnOnline(false)
	}
	go c.pingLoop(cctx)
	if o.Paused != nil && o.PausedChanged != nil {
		go func() {
			for {
				select {
				case <-cctx.Done():
					return
				case <-o.PausedChanged:
					on := o.Paused()
					if err := sendPaused(on); err != nil {
						slog.Warn("send paused failed", "paused", on, "err", err)
						ws.CloseNow() // the read loop reconnects and resends the state
						return
					}
					slog.Info("pause sent to relay", "paused", on)
				}
			}
		}()
	}

	for {
		_, data, err := ws.Read(cctx)
		if err != nil {
			return time.Since(connected), err
		}
		if proto.IsEvent(data) {
			var ev proto.Event
			if json.Unmarshal(data, &ev) == nil && o.OnEvent != nil {
				o.OnEvent(ev)
			}
			continue
		}
		var req proto.Request
		if err := json.Unmarshal(data, &req); err != nil || req.ID == "" {
			slog.Warn("relay sent a bad message")
			continue
		}
		// R10: the handler runs on the agent's ctx, not this connection's: a
		// command (msiexec, apt upgrade) survives a network drop or a relay
		// restart, bounded by its own timeout. Its response is then lost —
		// the write on the dead connection fails and is dropped here.
		go func() {
			resp := d.Handle(ctx, req)
			if err := c.writeJSON(cctx, resp); err != nil {
				slog.Warn("send response failed", "op", req.Op, "id", req.ID, "err", err)
			}
		}()
	}
}

// conn serializes writes from parallel handler goroutines.
type conn struct {
	ws *websocket.Conn
	mu sync.Mutex
}

func (c *conn) writeJSON(ctx context.Context, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return c.ws.Write(wctx, websocket.MessageText, b)
}

func (c *conn) pingLoop(ctx context.Context) {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, pingTimeout)
			err := c.ws.Ping(pctx)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					slog.Warn("relay ping failed", "err", err)
					c.ws.CloseNow() // unblocks the read loop, which reconnects
				}
				return
			}
		}
	}
}

// parseRelayURL validates the relay base URL: https, or plain http only for
// a loopback host (localhost, 127.0.0.0/8, ::1) so the device secret never
// travels over the network unencrypted.
func parseRelayURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("bad relay URL %q: %w", raw, err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("bad relay URL %q: no host", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); !strings.EqualFold(h, "localhost") && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("bad relay URL %q: plain http is allowed only for localhost, use https", raw)
		}
	default:
		return nil, fmt.Errorf("bad relay URL %q: scheme must be https", raw)
	}
	return u, nil
}

// wsURL turns the relay base URL into its device WebSocket URL
// (https to wss, http to ws, plus "/ws/device").
func wsURL(relayURL string) (string, error) {
	u, err := parseRelayURL(relayURL)
	if err != nil {
		return "", err
	}
	if u.Scheme == "https" {
		u.Scheme = "wss"
	} else {
		u.Scheme = "ws"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/ws/device"
	u.RawPath, u.RawQuery, u.Fragment = "", "", ""
	return u.String(), nil
}

// backoff yields exponentially growing delays with +-20% jitter.
type backoff struct {
	min, max, cur time.Duration
}

func (b *backoff) next() time.Duration {
	switch {
	case b.cur == 0:
		b.cur = b.min
	case b.cur < b.max:
		b.cur *= 2
	}
	if b.cur > b.max {
		b.cur = b.max
	}
	return time.Duration(float64(b.cur) * (0.8 + 0.4*rand.Float64()))
}

func (b *backoff) reset() { b.cur = 0 }
