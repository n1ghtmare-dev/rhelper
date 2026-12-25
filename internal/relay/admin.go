package relay

import (
	"crypto/pbkdf2"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const pbkdf2Iter = 600_000

// HashPassword returns "pbkdf2-sha256$<iter>$<salt>$<key>" for the password.
func HashPassword(password string) string {
	salt := randomToken(16)
	key, err := pbkdf2.Key(sha256.New, password, []byte(salt), pbkdf2Iter, 32)
	if err != nil {
		panic("relay: pbkdf2: " + err.Error())
	}
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iter, salt, base64.RawStdEncoding.EncodeToString(key))
}

// checkPassword verifies password against a HashPassword result.
func checkPassword(encoded, password string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter < 1 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, []byte(parts[2]), iter, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

func (s *Server) checkOwner(login, password string) bool {
	want := s.cfg.AdminLogin
	if want == "" {
		want = "admin" // Existing self-hosted relays without an explicit login.
	}
	// Perform the same password verification for unknown usernames.
	valid := checkPassword(s.cfg.AdminPassword, password)
	login = strings.TrimSpace(login)
	return valid && login != "" && login == want
}

const adminCookie = "rh_admin"

// adminSessions holds logged-in /admin sessions (session id -> expiry).
type adminSessions struct {
	mu sync.Mutex
	m  map[string]time.Time
}

func (a *adminSessions) add(now time.Time) string {
	id := randomToken(32)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.m == nil {
		a.m = map[string]time.Time{}
	}
	for k, exp := range a.m {
		if now.After(exp) {
			delete(a.m, k)
		}
	}
	a.m[id] = now.Add(12 * time.Hour)
	return id
}

func (a *adminSessions) valid(id string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	exp, ok := a.m[id]
	return ok && now.Before(exp)
}

const pageHead = `<!doctype html>
<html lang="ru"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex"><title>RHelper</title>
<style>body{font-family:system-ui,sans-serif;max-width:52rem;margin:2rem auto;padding:0 1rem}
code{display:block;padding:.6rem;background:#f2f2f2;border-radius:6px;word-break:break-all;margin:.4rem 0 1rem}
table{border-collapse:collapse;width:100%}th,td{text-align:left;padding:.35rem .6rem;border-bottom:1px solid #ddd}
input,button{font-size:1rem;padding:.4rem .6rem}.err{color:#b00}</style></head><body>`

var loginPage = template.Must(template.New("login").Parse(pageHead + `<h1>RHelper</h1>
<form method="post" action="/tokens">{{if .}}<p class="err">Неверный логин или пароль</p>{{end}}
<input name="login" autocomplete="username" placeholder="Логин" autofocus required>
<input type="password" name="password" autocomplete="current-password" placeholder="Пароль" required>
<button type="submit">Войти</button></form></body></html>`))

var adminPage = template.Must(template.New("admin").Parse(pageHead + `<h1>Устройства</h1>
<table><tr><th>Имя</th><th>Статус</th><th>ОС</th><th>Версия</th><th>Последний сигнал</th><th>ID</th></tr>
{{range .Devices}}<tr><td>{{.Name}}</td><td>{{if .Paused}}⏸ пауза{{else if .Online}}🟢 в сети{{else}}⚪ не в сети{{end}}</td>
<td>{{.OS}}</td><td>{{.Version}}</td><td>{{with .LastSeen}}{{.Local.Format "02.01.2006 15:04"}}{{else}}—{{end}}</td><td><small>{{.ID}}</small></td></tr>
{{else}}<tr><td colspan="6">Устройств нет</td></tr>{{end}}</table>
<h1>Токены контроллера</h1>
{{if .Tokens}}{{range .Tokens}}<code>{{.}}</code>{{end}}
{{else}}<p>Открытых токенов нет. Выпустите новый на сервере командой <b>rh-relay token new</b>.</p>{{end}}
{{if .Hidden}}<p>Ещё токенов, сохранённых только как хеш (их показать нельзя): {{.Hidden}}.</p>{{end}}
</body></html>`))

func adminHeaders(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
}

// handleTokens shows controller tokens to a session logged in with the admin
// password. Without a configured password the page does not exist.
func (s *Server) handleTokens(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AdminPassword == "" {
		http.NotFound(w, r)
		return
	}
	adminHeaders(w)
	c, err := r.Cookie(adminCookie)
	if err != nil || !s.admin.valid(c.Value, s.now()) {
		w.WriteHeader(http.StatusUnauthorized)
		loginPage.Execute(w, false)
		return
	}
	var devices []deviceView
	for _, d := range s.store.List() {
		if d.Owner == "" {
			devices = append(devices, s.view(d))
		}
	}
	adminPage.Execute(w, struct {
		Devices []deviceView
		Tokens  []string
		Hidden  int
	}{devices, s.cfg.ControllerTokens, len(s.cfg.ControllerTokenHashes)})
}

// handleTokensLogin checks the password form and starts a session.
func (s *Server) handleTokensLogin(w http.ResponseWriter, r *http.Request) {
	if s.cfg.AdminPassword == "" {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !s.checkOwner(r.PostFormValue("login"), r.PostFormValue("password")) {
		time.Sleep(time.Second)
		adminHeaders(w)
		w.WriteHeader(http.StatusUnauthorized)
		loginPage.Execute(w, true)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: adminCookie, Value: s.admin.add(s.now()), Path: "/tokens",
		HttpOnly: true, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteStrictMode, MaxAge: 12 * 3600})
	http.Redirect(w, r, "/tokens", http.StatusSeeOther)
}

// handleLogin exchanges owner credentials for a private relay controller token.
func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Login    string `json:"login"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if s.cfg.AdminPassword == "" || len(s.cfg.ControllerTokens) == 0 {
		writeError(w, http.StatusServiceUnavailable, "password login is not configured")
		return
	}
	if !s.checkOwner(req.Login, req.Password) {
		time.Sleep(time.Second)
		writeError(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]string{"token": s.cfg.ControllerTokens[0]})
}
