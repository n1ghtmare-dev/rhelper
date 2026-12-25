// Package relay implements rh-relay: the device registry, pairing and the
// controller HTTP API. Device WebSocket connections are attached later via
// Server.online / Server.disconnect and extra routes on Server.mux.
package relay

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

//go:embed admin.html
var adminTemplate []byte

//go:embed install-command.js
var installCommandJS []byte

//go:embed portal.js
var portalJS []byte

//go:embed devices.js
var devicesJS []byte

//go:embed portal.css
var portalCSS []byte

//go:embed banner.svg
var banner []byte

// Inline the device illustration once. Content filters can hide /banner.svg
// even when the file is available. Keep the old URL for cached clients.
var adminHTML = bytes.Replace(adminTemplate, []byte("{{deviceDiagram}}"),
	[]byte("data:image/svg+xml;base64,"+base64.StdEncoding.EncodeToString(banner)), 1)

//go:embed meadow.webp
var meadow []byte

//go:embed manrope.ttf
var manrope []byte

// miniAppHTML is the Telegram Mini App served at /app.
//
//go:embed miniapp.html
var miniAppHTML []byte

// DefaultListen is where rh-relay listens; nginx proxies TLS to it.
const DefaultListen = "127.0.0.1:8790"

// Config is read from <DataDir>/relay.json.
type Config struct {
	Accounts              AccountConfig `json:"accounts,omitempty"`
	DataDir               string        `json:"-"`
	ControllerTokenHashes []string      `json:"controller_token_hashes"`
	Listen                string        `json:"listen"`
	DownloadDir           string        `json:"download_dir"`
	// TelegramBotToken enables the Mini App (/app + /tgapi): it verifies
	// Telegram initData. TelegramOwnerID is required and is the only allowed user.
	TelegramBotToken string `json:"telegram_bot_token"`
	TelegramOwnerID  int64  `json:"telegram_owner_id"`
	// ControllerTokens are tokens kept in plaintext so /tokens can show them.
	ControllerTokens []string `json:"controller_tokens,omitempty"`
	// AdminLogin identifies the owner separately from registered email accounts.
	AdminLogin string `json:"admin_login,omitempty"`
	// AdminPassword is the owner's PBKDF2 hash (see HashPassword).
	AdminPassword string `json:"admin_password,omitempty"`
}

// LoadConfig reads <dataDir>/relay.json and applies defaults.
func LoadConfig(dataDir string) (Config, error) {
	var cfg Config
	b, err := os.ReadFile(filepath.Join(dataDir, "relay.json"))
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse relay.json: %w", err)
	}
	cfg.DataDir = dataDir
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	return cfg, nil
}

// Server is the relay HTTP server.
type Server struct {
	accounts    *accounts
	cfg         Config
	tokenHashes []string
	admin       adminSessions
	store       *Store
	pairs       *pairs
	mux         *http.ServeMux

	// now is the clock (replaceable in tests).
	now func() time.Time
	// online reports whether a device has a live connection (hub hook).
	online func(id string) bool
	// disconnect drops a device's live connection, if any (hub hook).
	disconnect func(id string)

	// hub holds live device connections.
	hub *hub
	// callGrace is added to a call's timeout_sec before the relay gives up.
	callGrace time.Duration
	// log receives connection and call lines (never args, results or secrets).
	log *slog.Logger
}

// New loads <DataDir>/devices.json and builds the server.
func New(cfg Config) (*Server, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("relay: DataDir is required")
	}
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, err
	}
	st, err := Load(filepath.Join(cfg.DataDir, "devices.json"))
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:        cfg,
		store:      st,
		pairs:      newPairs(),
		mux:        http.NewServeMux(),
		now:        time.Now,
		online:     func(string) bool { return false },
		disconnect: func(string) {},
		log:        slog.New(slog.NewTextHandler(os.Stdout, nil)),
	}
	for _, h := range cfg.ControllerTokenHashes {
		h = strings.ToLower(strings.TrimSpace(h))
		if b, err := hex.DecodeString(h); err != nil || len(b) != sha256.Size {
			return nil, fmt.Errorf("relay: controller token hash %q is not a hex SHA-256", h)
		}
		s.tokenHashes = append(s.tokenHashes, h)
	}
	for _, t := range cfg.ControllerTokens {
		if t = strings.TrimSpace(t); t != "" {
			s.tokenHashes = append(s.tokenHashes, HashSecret(t))
		}
	}
	st.now = func() time.Time { return s.now() }

	s.mux.HandleFunc("POST /api/pair/start", s.handlePairStart)
	s.mux.HandleFunc("GET /api/pair/{pair_id}", s.handlePairGet)
	s.mux.HandleFunc("POST /api/pair/claim", s.requireController(s.handlePairClaim))
	s.mux.HandleFunc("GET /api/devices", s.requireController(s.handleDevices))
	s.mux.HandleFunc("PATCH /api/devices/{id}", s.requireController(s.handleDevicePatch))
	s.mux.HandleFunc("DELETE /api/devices/{id}", s.requireController(s.handleDeviceDelete))
	s.mux.HandleFunc("DELETE /api/self", s.handleSelfDelete)
	for path, asset := range map[string]struct {
		mime string
		data []byte
	}{
		"/portal.css":         {"text/css; charset=utf-8", portalCSS},
		"/devices.js":         {"text/javascript; charset=utf-8", devicesJS},
		"/install-command.js": {"text/javascript; charset=utf-8", installCommandJS},
		"/portal.js":          {"text/javascript; charset=utf-8", portalJS},
		"/banner.svg":         {"image/svg+xml", banner},
		"/meadow.webp":        {"image/webp", meadow},
		"/manrope.ttf":        {"font/ttf", manrope},
	} {
		s.mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", asset.mime)
			_, _ = w.Write(asset.data)
		})
	}
	s.mux.HandleFunc("GET /admin", s.handleAdmin)
	s.mux.HandleFunc("GET /{$}", s.handleAdmin)
	s.registerHub()
	if cfg.Accounts.PublicURL != "" {
		if err := s.enableAccounts(); err != nil {
			return nil, err
		}
		return s, nil
	}
	s.mux.HandleFunc("GET /tokens", s.handleTokens)
	s.mux.HandleFunc("POST /api/login", s.handleLogin)
	s.mux.HandleFunc("POST /tokens", s.handleTokensLogin)
	s.registerMiniApp()
	return s, nil
}

func (s *Server) ownerMiniApp() bool {
	return s.cfg.TelegramBotToken != "" && s.cfg.TelegramOwnerID != 0
}

func (s *Server) registerMiniApp() {
	// Owner-only Mini App is independent of Telegram OIDC sign-in.
	s.mux.HandleFunc("GET /app", s.handleMiniApp)
	s.mux.HandleFunc("GET /tgapi/devices", s.requireTelegram(s.handleDevices))
	s.mux.HandleFunc("POST /tgapi/pair/claim", s.requireTelegram(s.handlePairClaim))
	s.mux.HandleFunc("PATCH /tgapi/devices/{id}", s.requireTelegram(s.handleDevicePatch))
	s.mux.HandleFunc("DELETE /tgapi/devices/{id}", s.requireTelegram(s.handleDeviceDelete))
	s.mux.HandleFunc("POST /tgapi/devices/{id}/call", s.requireTelegram(s.handleCall))
}

// handleAdmin serves the embedded admin panel. The page itself is public;
// every action it performs requires the controller token.
func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	s.servePortal(w, adminHTML)
}

func (s *Server) servePortal(w http.ResponseWriter, page []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if s.accounts != nil {
		page = bytes.Replace(page, []byte(`data-hosted="0"`), []byte(`data-hosted="1"`), 1)
	}
	_, _ = w.Write(page)
}

// handleMiniApp serves the embedded Telegram Mini App page.
func (s *Server) handleMiniApp(w http.ResponseWriter, r *http.Request) {
	s.servePortal(w, miniAppHTML)
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	protected := http.NewCrossOriginProtection().Handler(s.mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if s.accounts != nil {
			if !strings.EqualFold("https://"+r.Host, s.cfg.Accounts.PublicURL) {
				http.Error(w, "invalid host", http.StatusMisdirectedRequest)
				return
			}
			if r.URL.Path == "/app" && s.ownerMiniApp() {
				w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'none'; object-src 'none'; frame-ancestors https://web.telegram.org https://*.telegram.org; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' https://telegram.org")
			} else {
				w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; form-action 'self'; object-src 'none'; frame-ancestors 'none'; img-src 'self' data:; style-src 'self' 'unsafe-inline'; script-src 'self'")
			}
		}
		protected.ServeHTTP(w, r)
	})
}

// Store returns the device store.
func (s *Server) Store() *Store { return s.store }

type deviceView struct {
	ID       string     `json:"id"`
	Name     string     `json:"name"`
	Shared   bool       `json:"shared,omitempty"`
	Online   bool       `json:"online"`
	Paused   bool       `json:"paused"`
	OS       string     `json:"os"`
	Version  string     `json:"version"`
	LastSeen *time.Time `json:"last_seen"` // null if never connected
}

func (s *Server) view(d Device) deviceView {
	v := deviceView{ID: d.ID, Name: d.Name, Online: s.online(d.ID), Paused: d.Paused, OS: d.OS, Version: d.Version}
	if !d.LastSeen.IsZero() {
		t := d.LastSeen
		v.LastSeen = &t
	}
	return v
}

// GET /api/devices
func (s *Server) handleDevices(w http.ResponseWriter, r *http.Request) {
	list := s.store.List()
	out := make([]deviceView, 0, len(list))
	for _, d := range list {
		if !s.visible(r, d) {
			continue
		}
		v := s.view(d)
		v.Shared = d.Owner != actor(r).Owner
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// PATCH /api/devices/{id} {name}
func (s *Server) handleDevicePatch(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	name, err := validName(req.Name)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	d, ok := s.owned(r, r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	switch err := s.store.Rename(d.ID, name); {
	case errors.Is(err, ErrNotFound):
		writeError(w, http.StatusNotFound, "device not found")
		return
	case errors.Is(err, ErrNameTaken):
		writeError(w, http.StatusConflict, "device name already taken")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "store: "+err.Error())
		return
	}
	d, ok = s.store.ByID(d.ID)
	if !ok {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	if s.hub != nil {
		s.audit(d.Owner, "device.renamed", d.ID)
		s.notifyRenamed(d.ID, d.Name)
	}
	writeJSON(w, http.StatusOK, s.view(*d))
}

// DELETE /api/devices/{id} — forgets the device and drops its connection.
func (s *Server) handleDeviceDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.owned(r, r.PathValue("id"))
	if !ok {
		writeError(w, http.StatusNotFound, "device not found")
		return
	}
	if err := s.store.Remove(d.ID); err != nil {
		if errors.Is(err, ErrNotFound) {
			writeError(w, http.StatusNotFound, "device not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "store: "+err.Error())
		return
	}
	s.disconnect(d.ID)
	s.audit(d.Owner, "device.removed", d.ID)
	w.WriteHeader(http.StatusNoContent)
}

// DELETE /api/self (Authorization: Bearer <device secret>) — the device
// unpairs itself (rh-agent service-uninstall): forgets it and drops its
// connection. Same device authentication as /ws/device.
func (s *Server) handleSelfDelete(w http.ResponseWriter, r *http.Request) {
	d, ok := s.store.BySecret(bearer(r))
	if !ok {
		w.Header().Set("WWW-Authenticate", `Bearer realm="rhelper"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	if err := s.store.Remove(d.ID); err != nil {
		if errors.Is(err, ErrNotFound) { // removed concurrently: nothing left to do
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeError(w, http.StatusInternalServerError, "store: "+err.Error())
		return
	}
	s.disconnect(d.ID)
	s.audit(d.Owner, "device.removed", d.ID)
	s.log.Info("device unpaired itself", "device", d.Name, "id", d.ID, "ip", clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}

const maxBody = 64 << 10

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
