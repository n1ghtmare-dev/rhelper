package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

// With no public URL, the original private, single-owner relay still works.
// Empty Device.Owner belongs exclusively to the original operator.
type AccountConfig struct {
	PublicURL      string `json:"public_url"`
	LocalMail      bool   `json:"local_mail,omitempty"`
	SMTPAddress    string `json:"smtp_address"`
	SMTPFrom       string `json:"smtp_from"`
	SMTPUser       string `json:"smtp_user"`
	SMTPPassword   string `json:"smtp_password"`
	GoogleID       string `json:"google_id"`
	GoogleSecret   string `json:"google_secret"`
	TelegramID     string `json:"telegram_id"`
	TelegramSecret string `json:"telegram_secret"`
}
type accounts struct {
	db         *bolt.DB
	send       func(string, string, string) error
	mu         sync.Mutex
	limits     map[string][]time.Time
	challenges map[string]challenge
	invites    map[string]aiInvite
}
type challenge struct {
	Expires      time.Time
	Value, Owner string
	Retries      int
}
type account struct {
	Label, Password, Factor, Recovery string
	LastStep                          int64
	Revision                          int
	Keys                              []accessKey
	Grants                            []grant
	Events                            []event
}
type accessKey struct {
	ID, Name, Digest string
	Expires          time.Time
}
type grant struct {
	Device, Guest string
	Expires       time.Time
}
type event struct {
	At             time.Time
	Action, Device string
}
type principal struct {
	Owner, Source string
	Shares        map[string]time.Time
}
type contextKey struct{}

func actor(r *http.Request) principal { p, _ := r.Context().Value(contextKey{}).(principal); return p }
func as(r *http.Request, p principal) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), contextKey{}, p))
}
func (s *Server) owned(r *http.Request, name string) (*Device, bool) {
	owner := actor(r).Owner
	if d, ok := s.store.ByID(name); ok && d.Owner == owner {
		return d, true
	}
	for _, d := range s.store.List() {
		if d.Owner == owner && strings.EqualFold(name, d.Name) {
			return &d, true
		}
	}
	return nil, false
}
func (s *Server) visible(r *http.Request, d Device) bool {
	p := actor(r)
	return d.Owner == p.Owner || p.Shares[d.ID].After(s.now())
}
func (s *Server) callDevice(r *http.Request, name, op string) (*Device, bool) {
	if d, ok := s.owned(r, name); ok {
		return d, true
	}
	// Guest links are view-only, by exact ID and only in the web session.
	if op == "sysinfo" || op == "screenshot" {
		if d, ok := s.store.ByID(name); ok && s.visible(r, *d) {
			return d, true
		}
	}
	return nil, false
}

var records = []byte("accounts-v1")

func (s *Server) enableAccounts() error {
	c := s.cfg.Accounts
	u, err := url.Parse(c.PublicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || c.PublicURL != "https://"+u.Host || !regexp.MustCompile("^[A-Za-z0-9.-]+(:[0-9]+)?$").MatchString(u.Host) {
		return errors.New("accounts.public_url must be an HTTPS origin without a trailing slash")
	}
	db, err := bolt.Open(filepath.Join(s.cfg.DataDir, "accounts.db"), 0600, &bolt.Options{Timeout: time.Second})
	if err != nil {
		return err
	}
	s.accounts = &accounts{db: db, limits: map[string][]time.Time{}, challenges: map[string]challenge{}, invites: make(map[string]aiInvite), send: c.sendCode}
	err = db.Update(func(tx *bolt.Tx) error {
		b, e := tx.CreateBucketIfNotExists(records)
		if e != nil {
			return e
		}
		if b.Get([]byte("u:")) == nil {
			return saveUser(b, "", account{Label: "Владелец сервера"})
		}
		return nil
	})
	if err != nil {
		db.Close()
		return err
	}
	if s.ownerMiniApp() {
		s.registerMiniApp()
	} else {
		s.mux.HandleFunc("GET /app", s.handleAdmin)
	}
	s.mux.HandleFunc("GET /signup", s.handleAdmin)
	s.mux.HandleFunc("GET /connect/{id}", s.connectGuide)
	s.mux.HandleFunc("POST /account/link/{action}", s.linkState)
	s.mux.HandleFunc("GET /account/info", s.info)
	s.mux.HandleFunc("POST /account/auth/{method}", s.signIn)
	s.mux.HandleFunc("GET /account/oauth/{provider}", s.oauth)
	s.mux.HandleFunc("GET /account/callback/{provider}", s.oauth)
	s.mux.HandleFunc("POST /account/settings/{method}", s.settings)
	return nil
}
func (s *Server) Close() error {
	if s.accounts != nil {
		return s.accounts.db.Close()
	}
	return nil
}
func user(b *bolt.Bucket, id string) (account, error) {
	var a account
	err := json.Unmarshal(b.Get([]byte("u:"+id)), &a)
	return a, err
}
func saveUser(b *bolt.Bucket, id string, a account) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	return b.Put([]byte("u:"+id), data)
}
func (s *Server) update(fn func(*bolt.Bucket) error) error {
	return s.accounts.db.Update(func(tx *bolt.Tx) error { return fn(tx.Bucket(records)) })
}
func (s *Server) viewAccount(fn func(*bolt.Bucket) error) error {
	return s.accounts.db.View(func(tx *bolt.Tx) error { return fn(tx.Bucket(records)) })
}
func (a *account) log(now time.Time, action, id string) {
	a.Events = append([]event{{now, action, id}}, a.Events...)
	if len(a.Events) > 150 {
		a.Events = a.Events[:150]
	}
}
func (s *Server) audit(owner, action, id string) {
	if s.accounts == nil {
		return
	}
	err := s.update(func(b *bolt.Bucket) error {
		a, e := user(b, owner)
		if e != nil {
			return e
		}
		a.log(s.now(), action, id)
		return saveUser(b, owner, a)
	})
	if err != nil {
		s.log.Error("audit unavailable")
	}
}
func (s *Server) recordCall(r *http.Request, d Device, op string, ok bool) {
	if s.accounts == nil {
		return
	}
	// Never store request arguments or response content.
	switch op {
	case "mouse", "keyboard", "screenshot", "exec", "sysinfo", "update", "file_push", "file_pull", "fetch_url":
	default:
		op = "other"
	}
	p := actor(r)
	label := p.Source
	if p.Owner != d.Owner {
		label = "guest " + p.Owner
	}
	result := "ok"
	if !ok {
		result = "failed"
	}
	s.audit(d.Owner, fmt.Sprintf("%s · %s · %s", label, op, result), d.ID)
}
func (s *Server) allow(key string, n int, d time.Duration) bool {
	a := s.accounts
	a.mu.Lock()
	defer a.mu.Unlock()
	now := s.now()
	if len(a.limits) > 4096 {
		for k, times := range a.limits {
			if now.Sub(times[len(times)-1]) > 24*time.Hour {
				delete(a.limits, k)
			}
		}
		if len(a.limits) > 4096 {
			return false
		}
	}
	ts := within(a.limits[key], now, d)
	if len(ts) >= n {
		return false
	}
	a.limits[key] = append(ts, now)
	return true
}
func (s *Server) remember(key, value, owner string) bool {
	a := s.accounts
	a.mu.Lock()
	defer a.mu.Unlock()
	now := s.now()
	for k, v := range a.challenges {
		if !v.Expires.After(now) {
			delete(a.challenges, k)
		}
	}
	if len(a.challenges) >= 4096 {
		return false
	}
	a.challenges[key] = challenge{now.Add(10 * time.Minute), value, owner, 5}
	return true
}
func (s *Server) consume(key, expected string) (challenge, bool) {
	a := s.accounts
	a.mu.Lock()
	defer a.mu.Unlock()
	v, ok := a.challenges[key]
	delete(a.challenges, key)
	if !ok || !v.Expires.After(s.now()) {
		return challenge{}, false
	}
	if expected != "" && v.Value != expected {
		v.Retries--
		if v.Retries > 0 {
			a.challenges[key] = v
		}
		return challenge{}, false
	}
	return v, true
}

type ticket struct {
	Owner, Source string
	Revision      int
	Expires       time.Time
}

const sessionName = "__Host-rh"

func cookie(r *http.Request, name string) string {
	c, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}
func putCookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}
func saveTicket(b *bolt.Bucket, key string, t ticket) error {
	data, e := json.Marshal(t)
	if e != nil {
		return e
	}
	return b.Put([]byte(key), data)
}
func (s *Server) identity(r *http.Request, webOnly bool) (principal, bool) {
	raw := cookie(r, sessionName)
	kind := "session:"
	if r.Header.Get("Authorization") != "" {
		if webOnly {
			return principal{}, false
		}
		if s.controllerOK(r) {
			return principal{Source: "server"}, true
		}
		kind = "api:"
		raw = bearer(r)
	}
	if raw == "" {
		return principal{}, false
	}
	var p principal
	err := s.viewAccount(func(b *bolt.Bucket) error {
		var t ticket
		if e := json.Unmarshal(b.Get([]byte(kind+HashSecret(raw))), &t); e != nil || !t.Expires.After(s.now()) {
			return errDenied
		}
		a, e := user(b, t.Owner)
		if e != nil || t.Revision != a.Revision {
			return errDenied
		}
		p = principal{Owner: t.Owner, Source: t.Source}
		if kind == "session:" {
			p.Shares = map[string]time.Time{}
			for _, g := range a.Grants {
				if g.Guest == t.Owner && g.Expires.After(s.now()) {
					p.Shares[g.Device] = g.Expires
				}
			}
		}
		return nil
	})
	return p, err == nil
}
func (s *Server) authorize(h http.HandlerFunc, w http.ResponseWriter, r *http.Request) {
	p, ok := s.identity(r, false)
	if !ok {
		writeError(w, 401, "unauthorized")
		return
	}
	if r.Method != "GET" && r.Header.Get("Authorization") == "" && r.Header.Get("X-RHelper") != "web" {
		writeError(w, 403, "missing client header")
		return
	}
	h(w, as(r, p))
}

var errDenied = errors.New("access denied")

// Sweep at most hourly, in the same transaction as issuing a new session.
func pruneTickets(b *bolt.Bucket, now time.Time) error {
	marker := []byte("last-pruned")
	last, _ := strconv.ParseInt(string(b.Get(marker)), 10, 64)
	if now.Unix()-last < 3600 {
		return nil
	}
	for _, prefix := range [][]byte{[]byte("api:"), []byte("session:")} {
		var expired [][]byte
		c := b.Cursor()
		for k, v := c.Seek(prefix); bytes.HasPrefix(k, prefix); k, v = c.Next() {
			var t ticket
			if json.Unmarshal(v, &t) != nil || !t.Expires.After(now) {
				expired = append(expired, bytes.Clone(k))
			}
		}
		for _, k := range expired {
			if e := b.Delete(k); e != nil {
				return e
			}
		}
	}
	return b.Put(marker, []byte(strconv.FormatInt(now.Unix(), 10)))
}
