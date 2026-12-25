package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Hub timings and limits.
const (
	defaultCallGrace = 15 * time.Second
	pingInterval     = 25 * time.Second
	pingTimeout      = 15 * time.Second
	helloTimeout     = 30 * time.Second
	writeTimeout     = 30 * time.Second
	// agentReadLimit bounds one message from an agent (a 50 MiB file_read is
	// ~67 MiB in base64 plus JSON overhead).
	agentReadLimit = 96 << 20
	// maxCallBody bounds the controller's call body (file_write carries base64 data).
	maxCallBody = 96 << 20
)

// hub tracks the live WebSocket connection of each device.
type hub struct {
	mu    sync.Mutex
	conns map[string]*devConn
}

func newHub() *hub { return &hub{conns: make(map[string]*devConn)} }

// devConn is one device WebSocket with its pending calls.
type devConn struct {
	id string
	ip string
	ws *websocket.Conn

	mu      sync.Mutex
	closed  bool
	pending map[string]chan proto.Response
}

func (h *hub) get(id string) *devConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conns[id]
}

func (h *hub) online(id string) bool { return h.get(id) != nil }

// register makes c the device's connection and returns the one it replaced.
func (h *hub) register(c *devConn) (old *devConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	old = h.conns[c.id]
	h.conns[c.id] = c
	return old
}

// unregister removes c if it is still the device's current connection.
func (h *hub) unregister(c *devConn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conns[c.id] == c {
		delete(h.conns, c.id)
	}
}

// drop closes and forgets the device's connection, if any.
func (h *hub) drop(id string) {
	h.mu.Lock()
	c := h.conns[id]
	delete(h.conns, id)
	h.mu.Unlock()
	if c != nil {
		c.close(websocket.StatusPolicyViolation, "device removed")
	}
}

func (h *hub) pendingCount(id string) int {
	c := h.get(id)
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pending)
}

// close fails all pending calls with ErrDisconnected and closes the socket.
// Safe to call more than once and concurrently with call/deliver.
func (c *devConn) close(code websocket.StatusCode, reason string) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	for id, ch := range pending {
		ch <- proto.Response{ID: id, OK: false, Error: proto.ErrDisconnected} // buffered(1), sole sender
	}
	// Close waits for the peer's close frame; do not block the caller on it.
	go c.ws.Close(code, reason)
}

// deliver hands a Response to the call waiting for its ID; unknown IDs
// (late replies after a timeout) are dropped.
func (c *devConn) deliver(resp proto.Response) {
	c.mu.Lock()
	ch, ok := c.pending[resp.ID]
	delete(c.pending, resp.ID)
	c.mu.Unlock()
	if ok {
		ch <- resp
	}
}

func (c *devConn) forget(id string) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// send writes one message (an Event) to the device, failing fast if the
// connection is closed. coder/websocket allows concurrent writers.
func (c *devConn) send(ctx context.Context, v any) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return errors.New(proto.ErrDisconnected)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.ws.Write(ctx, websocket.MessageText, b)
}

// notifyTimeout bounds sending the name to a device (it runs inline, so
// renames reach the device in order).
const notifyTimeout = 5 * time.Second

// notifyRenamed tells the device its (new) name, if it is connected; the
// tray shows it. Best effort: a failure is only logged.
func (s *Server) notifyRenamed(id, name string) {
	c := s.hub.get(id)
	if c == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyTimeout)
	defer cancel()
	if err := c.send(ctx, proto.Event{Event: proto.EventRenamed, Name: name}); err != nil {
		s.log.Warn("cannot send name to device", "id", id, "err", err)
	}
}

// call sends req and waits up to wait for the reply, the connection closing,
// or ctx (the controller's HTTP request) ending.
func (c *devConn) call(ctx context.Context, req proto.Request, wait time.Duration) proto.Response {
	ch := make(chan proto.Response, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return proto.Response{ID: req.ID, Error: proto.ErrDisconnected}
	}
	c.pending[req.ID] = ch
	c.mu.Unlock()

	b, err := json.Marshal(req)
	if err != nil {
		c.forget(req.ID)
		return proto.Response{ID: req.ID, Error: "encode request: " + err.Error()}
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	err = c.ws.Write(wctx, websocket.MessageText, b)
	cancel()
	if err != nil {
		c.forget(req.ID)
		// A failed write leaves the socket unusable.
		c.close(websocket.StatusInternalError, "write failed")
		return proto.Response{ID: req.ID, Error: proto.ErrDisconnected}
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case resp := <-ch:
		return resp
	case <-timer.C:
		c.forget(req.ID)
		return proto.Response{ID: req.ID, Error: proto.ErrTimeout}
	case <-ctx.Done():
		c.forget(req.ID)
		return proto.Response{ID: req.ID, Error: "canceled"}
	}
}

// clientIP returns the peer address; behind the local nginx it trusts X-Real-IP / X-Forwarded-For.
func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); v != "" {
			return v
		}
		if v := r.Header.Get("X-Forwarded-For"); v != "" {
			return strings.TrimSpace(strings.Split(v, ",")[0])
		}
	}
	return host
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(h[len(prefix):])
}

// GET /ws/device (Authorization: Bearer <device secret>)
func (s *Server) handleDeviceWS(w http.ResponseWriter, r *http.Request) {
	d, ok := s.store.BySecret(bearer(r))
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="rhelper"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	ip := clientIP(r)
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		s.log.Warn("device ws accept failed", "device", d.Name, "id", d.ID, "ip", ip, "err", err)
		return
	}
	ws.SetReadLimit(agentReadLimit)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// First message must be Hello (by position, Ruling R1).
	hctx, hcancel := context.WithTimeout(ctx, helloTimeout)
	_, data, err := ws.Read(hctx)
	hcancel()
	if err != nil {
		ws.CloseNow()
		return
	}
	var hello proto.Hello
	if proto.IsEvent(data) || json.Unmarshal(data, &hello) != nil || (hello.DeviceID != "" && hello.DeviceID != d.ID) {
		s.log.Warn("device bad hello", "device", d.Name, "id", d.ID, "ip", ip)
		ws.Close(websocket.StatusPolicyViolation, "first message must be hello")
		return
	}
	if err := s.store.Touch(d.ID, hello); err != nil {
		if errors.Is(err, ErrNotFound) { // deleted meanwhile
			ws.Close(websocket.StatusPolicyViolation, "device removed")
			return
		}
		s.log.Error("store touch", "id", d.ID, "err", err)
	}

	c := &devConn{id: d.ID, ip: ip, ws: ws, pending: make(map[string]chan proto.Response)}
	if old := s.hub.register(c); old != nil {
		old.close(websocket.StatusPolicyViolation, "replaced by a new connection")
		s.log.Info("device connection replaced", "device", d.Name, "id", d.ID, "old_ip", old.ip, "ip", ip)
	}
	// A DELETE that ran between BySecret and register must not leave a ghost.
	if _, ok := s.store.ByID(d.ID); !ok {
		s.hub.unregister(c)
		c.close(websocket.StatusPolicyViolation, "device removed")
		return
	}
	s.audit(d.Owner, "online", d.ID)
	s.log.Info("device connected", "device", d.Name, "id", d.ID, "ip", ip, "version", hello.Version, "os", hello.OS, "arch", hello.Arch)
	start := s.now()
	if cur, ok := s.store.ByID(d.ID); ok { // the agent knows its name only from us
		s.notifyRenamed(d.ID, cur.Name)
	}

	go s.pingLoop(ctx, c)
	err = s.readLoop(ctx, c)

	s.hub.unregister(c)
	c.close(websocket.StatusNormalClosure, "")
	if !s.hub.online(d.ID) {
		s.audit(d.Owner, "offline", d.ID)
	}
	s.log.Info("device disconnected", "device", d.Name, "id", d.ID, "ip", ip, "after", s.now().Sub(start).Round(time.Second).String(), "reason", closeReason(err))
}

func closeReason(err error) string {
	if err == nil {
		return ""
	}
	if st := websocket.CloseStatus(err); st != -1 {
		return "close " + st.String()
	}
	if errors.Is(err, io.EOF) {
		return "eof"
	}
	return err.Error()
}

func (s *Server) readLoop(ctx context.Context, c *devConn) error {
	for {
		_, data, err := c.ws.Read(ctx)
		if err != nil {
			return err
		}
		if proto.IsEvent(data) {
			var ev proto.Event
			if json.Unmarshal(data, &ev) != nil {
				continue
			}
			s.handleEvent(c, ev)
			continue
		}
		var resp proto.Response
		if err := json.Unmarshal(data, &resp); err != nil || resp.ID == "" {
			s.log.Warn("device sent bad message", "id", c.id)
			continue
		}
		c.deliver(resp)
	}
}

func (s *Server) handleEvent(c *devConn, ev proto.Event) {
	switch ev.Event {
	case proto.EventPaused:
		if ev.Value == nil {
			return
		}
		if err := s.store.SetPaused(c.id, *ev.Value); err != nil {
			s.log.Error("store set paused", "id", c.id, "err", err)
			return
		}
		s.log.Info("device paused", "id", c.id, "paused", *ev.Value)
	default:
		s.log.Warn("device sent unknown event", "id", c.id, "event", ev.Event)
	}
}

func (s *Server) pingLoop(ctx context.Context, c *devConn) {
	t := time.NewTicker(pingInterval)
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
					c.close(websocket.StatusGoingAway, "ping timeout")
				}
				return
			}
		}
	}
}

// POST /api/devices/{id}/call {op, args, timeout_sec} → proto.Response
func (s *Server) handleCall(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Op         string          `json:"op"`
		Args       json.RawMessage `json:"args"`
		TimeoutSec int             `json:"timeout_sec"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxCallBody)
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.Op == "" {
		writeError(w, http.StatusBadRequest, "op is required")
		return
	}
	d, ok := s.callDevice(r, r.PathValue("id"), body.Op)
	if !ok {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	timeout := body.TimeoutSec
	if timeout <= 0 {
		timeout = proto.ExecDefaultTimeoutSec
	}
	if timeout > proto.ExecMaxTimeoutSec {
		timeout = proto.ExecMaxTimeoutSec
	}

	req := proto.Request{ID: randomHex(8), Op: body.Op, Args: body.Args}
	start := time.Now()
	var resp proto.Response
	c := s.hub.get(d.ID)
	switch {
	case c == nil:
		resp = proto.Response{ID: req.ID, Error: proto.ErrOffline}
	case d.Paused:
		resp = proto.Response{ID: req.ID, Error: proto.ErrPaused}
	default:
		resp = c.call(r.Context(), req, time.Duration(timeout)*time.Second+s.callGrace)
	}
	resp.ID = req.ID
	if resp.OK {
		resp.Error = ""
	} else if resp.Error == "" {
		resp.Error = "failed"
	}
	s.recordCall(r, *d, body.Op, resp.OK)
	s.log.Info("call", "device", d.Name, "id", d.ID, "op", body.Op, "ms", time.Since(start).Milliseconds(), "ok", resp.OK, "error", resp.Error)
	writeJSON(w, http.StatusOK, resp)
}

// utf8BOM starts install.ps1 (see serveInstaller).
const utf8BOM = "\xEF\xBB\xBF"

// maxInstallerSize caps an installer script read into memory by /i.
const maxInstallerSize = 1 << 20

// serveDownload serves one regular file from DownloadDir; anything else is 404.
func (s *Server) serveDownload(w http.ResponseWriter, r *http.Request, name string) {
	s.serveFile(w, r, name, false)
}

// serveInstaller serves an installer script as UTF-8 text whatever the
// server's MIME table says about .ps1/.sh: Windows PowerShell 5.1
// Invoke-RestMethod decodes by this charset (`irm .../i | iex`). A leading
// UTF-8 BOM is dropped: install.ps1 is stored with one (so PS 5.1 reads the
// Cyrillic when the file itself is run), but irm keeps it as U+FEFF and iex
// then takes the first comment line for a command.
func (s *Server) serveInstaller(w http.ResponseWriter, r *http.Request, name string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	s.serveFile(w, r, name, true)
}

func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, name string, stripBOM bool) {
	if s.cfg.DownloadDir == "" || name == "" || !filepath.IsLocal(filepath.FromSlash(name)) {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.DownloadDir, filepath.FromSlash(name)))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	if !stripBOM {
		http.ServeContent(w, r, st.Name(), st.ModTime(), f)
		return
	}
	b, err := io.ReadAll(io.LimitReader(f, maxInstallerSize+1))
	if err != nil || len(b) > maxInstallerSize {
		// A truncated script would still run under iex: fail instead.
		http.Error(w, "installer unavailable", http.StatusInternalServerError)
		return
	}
	b = bytes.TrimPrefix(b, []byte(utf8BOM))
	if s.accounts != nil {
		b = bytes.ReplaceAll(b, []byte("__RH_PUBLIC_URL__"), []byte(s.cfg.Accounts.PublicURL))
	}
	http.ServeContent(w, r, st.Name(), st.ModTime(), bytes.NewReader(b))
}

// registerHub wires the hub, device WebSocket, call and static routes into s.
func (s *Server) registerHub() {
	s.hub = newHub()
	s.callGrace = defaultCallGrace
	s.online = s.hub.online
	s.disconnect = s.hub.drop

	s.mux.HandleFunc("GET /ws/device", s.handleDeviceWS)
	s.mux.HandleFunc("POST /api/devices/{id}/call", s.requireController(s.handleCall))
	s.mux.HandleFunc("GET /i", func(w http.ResponseWriter, r *http.Request) { s.serveInstaller(w, r, "install.ps1") })
	s.mux.HandleFunc("GET /i.sh", func(w http.ResponseWriter, r *http.Request) { s.serveInstaller(w, r, "install.sh") })
	s.mux.HandleFunc("GET /dl/{path...}", func(w http.ResponseWriter, r *http.Request) { s.serveDownload(w, r, r.PathValue("path")) })
}

// AddControllerToken creates a controller token, stores it (in plaintext, so
// /admin can show it) in <dataDir>/relay.json and returns the token.
func AddControllerToken(dataDir string) (string, error) {
	token := randomToken(32)
	err := updateConfig(dataDir, func(cfg *Config) {
		cfg.ControllerTokens = append(cfg.ControllerTokens, token)
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// SetAdminPassword stores the /admin password hash in <dataDir>/relay.json.
func SetAdminPassword(dataDir, password string) error {
	if len(password) < 8 {
		return errors.New("admin password must be at least 8 characters")
	}
	h := HashPassword(password)
	return updateConfig(dataDir, func(cfg *Config) { cfg.AdminPassword = h })
}

// updateConfig loads <dataDir>/relay.json (defaults if missing), applies fn
// and writes it back atomically with mode 0600.
func updateConfig(dataDir string, fn func(*Config)) error {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(dataDir, "relay.json")
	cfg := Config{Listen: DefaultListen}
	b, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &cfg); err != nil {
			return errors.New("parse relay.json: " + err.Error())
		}
	case errors.Is(err, os.ErrNotExist):
		// Server layout is /opt/rhelper/{data,dl}: default to the sibling "dl".
		if abs, aerr := filepath.Abs(dataDir); aerr == nil {
			cfg.DownloadDir = filepath.Join(filepath.Dir(abs), "dl")
		}
	default:
		return err
	}
	fn(&cfg)
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dataDir, ".relay-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(out, '\n'))
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp.Name(), 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp.Name(), path)
	}
	if werr != nil {
		os.Remove(tmp.Name())
		return werr
	}
	return nil
}
