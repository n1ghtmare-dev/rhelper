package relay

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	bolt "go.etcd.io/bbolt"
	"golang.org/x/oauth2"
)

var emailPattern = regexp.MustCompile("^[a-z0-9_+][a-z0-9.!#$%&'*+/=?^_{}|~-]*@[a-z0-9-]+([.][a-z0-9-]+)+$")

func emailAddress(raw string) string {
	addr := strings.ToLower(strings.TrimSpace(raw))
	a, e := mail.ParseAddress(addr)
	if e != nil || !emailPattern.MatchString(addr) || len(addr) > 254 || a.Address != addr || strings.ContainsAny(addr, "\r\n") {
		return ""
	}
	return addr
}
func (c AccountConfig) mailEnabled() bool {
	if emailAddress(c.SMTPFrom) == "" {
		return false
	}
	if !c.LocalMail {
		return c.SMTPAddress != ""
	}
	// Never send plaintext credentials or verification messages off-host.
	host, _, err := net.SplitHostPort(c.SMTPAddress)
	return err == nil && net.ParseIP(host).IsLoopback() && c.SMTPUser == "" && c.SMTPPassword == ""
}

func (c AccountConfig) message(to, purpose, code string) string {
	subject := "Подтверждение почты в RHelper"
	label := "завершить регистрацию"
	if purpose == "reset" {
		subject = "Смена пароля в RHelper"
		label = "изменить пароль"
	}
	return fmt.Sprintf("From: RHelper <%s>\r\nTo: %s\r\nDate: %s\r\nMessage-ID: <%s@%s>\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: 8bit\r\nAuto-Submitted: auto-generated\r\n\r\nВаш код RHelper\r\n\r\n%s\r\n\r\nВведите его на %s, чтобы %s. Код действует 10 минут.\r\nНикому не сообщайте код. Если вы не запрашивали письмо, проигнорируйте его.\r\n",
		c.SMTPFrom, to, time.Now().UTC().Format(time.RFC1123Z), randomHex(16), strings.SplitN(c.SMTPFrom, "@", 2)[1], mime.BEncoding.Encode("UTF-8", subject), code, c.PublicURL, label)
}

func (c AccountConfig) sendCode(to, purpose, code string) error {
	if !c.mailEnabled() || emailAddress(to) != to || to == "" {
		return errDenied
	}
	message := c.message(to, purpose, code)
	host, _, err := net.SplitHostPort(c.SMTPAddress)
	if err != nil {
		return err
	}
	conn, err := net.DialTimeout("tcp", c.SMTPAddress, 6*time.Second)
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(15 * time.Second))
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return err
	}
	defer client.Close()
	if c.LocalMail {
		if err = client.Hello(strings.TrimPrefix(c.PublicURL, "https://")); err != nil {
			return err
		}
	} else if err = client.StartTLS(&tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}); err != nil {
		return err
	}
	if c.SMTPUser != "" {
		if err = client.Auth(smtp.PlainAuth("", c.SMTPUser, c.SMTPPassword, host)); err != nil {
			return err
		}
	}
	if err = client.Mail(c.SMTPFrom); err != nil {
		return err
	}
	if err = client.Rcpt(to); err != nil {
		return err
	}
	w, err := client.Data()
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, message)
	if err != nil {
		return err
	}
	return w.Close()
}

// noPassword is a hash to check against when there is no account.
var noPassword = sync.OnceValue(func() string { return HashPassword(randomToken(16)) })

func (s *Server) findUser(identity string) (string, account, error) {
	var uid string
	var a account
	err := s.viewAccount(func(b *bolt.Bucket) error {
		if identity != "owner" {
			uid = string(b.Get([]byte("id:" + identity)))
			if uid == "" {
				return errDenied
			}
		}
		var err error
		a, err = user(b, uid)
		return err
	})
	return uid, a, err
}
func (s *Server) createUser(identity, label, password string) (string, error) {
	uid := randomHex(16)
	err := s.update(func(b *bolt.Bucket) error {
		key := []byte("id:" + identity)
		if b.Get(key) != nil || b.Get([]byte("u:"+uid)) != nil {
			return errDenied
		}
		if err := b.Put(key, []byte(uid)); err != nil {
			return err
		}
		return saveUser(b, uid, account{Label: label, Password: password})
	})
	return uid, err
}
func (s *Server) authenticate(w http.ResponseWriter, r *http.Request, uid string, revision int, redirect bool) {
	raw := randomToken(32)
	pending := false
	err := s.update(func(b *bolt.Bucket) error {
		a, e := user(b, uid)
		if e != nil || a.Revision != revision {
			return errDenied
		}
		if a.Factor != "" {
			pending = true
			return nil
		}
		return s.issue(b, &a, uid, raw)
	})
	if err != nil {
		writeError(w, 403, "Войдите заново")
		return
	}
	if pending {
		if !s.remember("mfa:"+HashSecret(raw), fmt.Sprint(revision), uid) {
			writeError(w, 429, "Попробуйте позже")
			return
		}
		putCookie(w, "__Host-factor", raw, 600)
	} else {
		putCookie(w, sessionName, raw, 43200)
	}
	if redirect {
		path := "/"
		if pending {
			path = "/?factor=1"
		}
		http.Redirect(w, r, path, 303)
		return
	}
	writeJSON(w, 200, map[string]bool{"factor": pending})
}
func (s *Server) issue(b *bolt.Bucket, a *account, id, raw string) error {
	if e := pruneTickets(b, s.now()); e != nil {
		return e
	}
	a.log(s.now(), "login", "")
	if e := saveUser(b, id, *a); e != nil {
		return e
	}
	return saveTicket(b, "session:"+HashSecret(raw), ticket{id, "web", a.Revision, s.now().Add(12 * time.Hour)})
}
func (a *account) checkFactor(code string, now time.Time) bool {
	if a.Factor == "" {
		return false
	}
	if a.Recovery != "" && HashSecret(code) == a.Recovery {
		a.Recovery = ""
		a.Factor = ""
		a.LastStep = 0
		a.Revision++
		a.log(now, "factor.recovered", "")
		return true
	}
	for _, diff := range []int64{0, -1, 1} {
		step := now.Unix()/30 + diff
		if step <= a.LastStep {
			continue
		}
		ok, err := totp.ValidateCustom(code, a.Factor, time.Unix(step*30, 0), totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err == nil && ok {
			a.LastStep = step
			return true
		}
	}
	return false
}
func (s *Server) signIn(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-RHelper") != "web" {
		writeError(w, 403, "client")
		return
	}
	var v struct{ Login, Email, Password, Code, Purpose, Factor, Proof string }
	if !readJSON(w, r, &v) {
		return
	}
	method := r.PathValue("method")
	if method != "logout" && !s.allow("login:"+clientIP(r), 24, time.Minute) {
		writeError(w, 429, "Слишком много попыток. Подождите минуту.")
		return
	}
	denied := func() {
		writeError(w, 401, "Проверьте данные или запросите новый код.")
	}
	if method == "logout" {
		_ = s.update(func(b *bolt.Bucket) error { return b.Delete([]byte("session:" + HashSecret(cookie(r, sessionName)))) })
		putCookie(w, sessionName, "", -1)
		putCookie(w, "__Host-factor", "", -1)
		writeJSON(w, 200, true)
		return
	}
	if method == "factor" {
		key := "mfa:" + HashSecret(cookie(r, "__Host-factor"))
		ch, ok := s.consume(key, "")
		// Whoever knows the password must not get to guess the second factor.
		if !ok || !s.allow("factor:"+ch.Owner, 10, 15*time.Minute) {
			denied()
			return
		}
		raw := randomToken(32)
		err := s.update(func(b *bolt.Bucket) error {
			a, e := user(b, ch.Owner)
			if e != nil || fmt.Sprint(a.Revision) != ch.Value || !a.checkFactor(v.Code, s.now()) {
				return errDenied
			}
			if a.Factor == "" {
				if e = dropKeys(b, &a); e != nil {
					return e
				}
			}
			return s.issue(b, &a, ch.Owner, raw)
		})
		if err != nil {
			denied()
			return
		}
		putCookie(w, "__Host-factor", "", -1)
		putCookie(w, sessionName, raw, 43200)
		writeJSON(w, 200, true)
		return
	}
	if method == "owner" {
		http.NotFound(w, r)
		return
	}
	// Older email clients still send "email". Only an explicit non-email
	// login can select the owner, never a registration or recovery request.
	if method == "login" && v.Login != "" && strings.Contains(v.Login, "@") {
		v.Email = v.Login
	}
	if method == "login" && v.Email == "" {
		if !s.checkOwner(v.Login, v.Password) {
			denied()
			return
		}
		id, a, e := s.findUser("owner")
		if e != nil {
			denied()
			return
		}
		s.authenticate(w, r, id, a.Revision, false)
		return
	}
	email := emailAddress(v.Email)
	if email == "" || !s.cfg.Accounts.mailEnabled() {
		writeError(w, 400, "Вход по почте недоступен или адрес неверен")
		return
	}
	identity := "email:" + email
	uid, a, err := s.findUser(identity)
	binding := func(purpose string) string {
		return fmt.Sprintf("%s:%s:%d", purpose, email, a.Revision)
	}
	switch method {
	case "login":
		// The answer takes as long for an address without an account.
		known := err == nil && a.Password != ""
		if !known {
			a.Password = noPassword()
		}
		if !checkPassword(a.Password, v.Password) || !known {
			denied()
			return
		}
		s.authenticate(w, r, uid, a.Revision, false)
	case "code":
		if v.Purpose != "register" && v.Purpose != "reset" {
			denied()
			return
		}
		if !s.allow("send:"+clientIP(r), 10, time.Hour) || !s.allow("mail:"+email, 4, time.Hour) || !s.allow("outgoing", 200, time.Hour) {
			writeError(w, 429, "Лимит писем. Попробуйте позже.")
			return
		}
		n, e := rand.Int(rand.Reader, big.NewInt(100000000))
		if e != nil {
			writeError(w, 503, "Сбой отправки")
			return
		}
		code := fmt.Sprintf("%08d", n)
		if (v.Purpose == "reset") == (err == nil) {
			key := v.Purpose + ":" + email
			if !s.remember(key, HashSecret(code), uid) {
				writeError(w, 429, "Лимит писем. Попробуйте позже.")
				return
			}
			if e := s.accounts.send(email, v.Purpose, code); e != nil {
				s.accounts.mu.Lock()
				if s.accounts.challenges[key].Value == HashSecret(code) {
					delete(s.accounts.challenges, key)
				}
				s.accounts.mu.Unlock()
				s.log.Error("mail submission failed", "type", fmt.Sprintf("%T", e))
				writeError(w, 503, "Не удалось отправить письмо")
				return
			}
		}
		writeJSON(w, 200, true)
	case "verify":
		if v.Purpose != "register" && v.Purpose != "reset" {
			denied()
			return
		}
		ch, ok := s.consume(v.Purpose+":"+email, HashSecret(v.Code))
		if !ok || ch.Owner != uid || (v.Purpose == "reset") != (err == nil) {
			writeError(w, 401, "Код неверный или устарел. Проверьте последнее письмо.")
			return
		}
		// The password step gets a short-lived, single-use grant. No session yet.
		proof := randomToken(32)
		if !s.remember("verified:"+HashSecret(proof), binding(v.Purpose), uid) {
			writeError(w, 429, "Запросите новый код позже.")
			return
		}
		writeJSON(w, 200, map[string]any{"proof": proof, "factor": v.Purpose == "reset" && a.Factor != ""})
	case "register", "reset":
		if utf8.RuneCountInString(v.Password) < 12 || len(v.Password) > 256 {
			writeError(w, 400, "Пароль должен содержать минимум 12 символов и занимать до 256 байт")
			return
		}
		var ch challenge
		var ok bool
		if v.Proof != "" {
			ch, ok = s.consume("verified:"+HashSecret(v.Proof), binding(method))
		} else {
			// Support clients that still submit the code and password together.
			ch, ok = s.consume(method+":"+email, HashSecret(v.Code))
		}
		if !ok || ch.Owner != uid {
			denied()
			return
		}
		password := HashPassword(v.Password)
		if method == "register" {
			if err != nil {
				uid, err = s.createUser(identity, email, password)
			} else {
				err = errDenied
			}
			if err != nil {
				denied()
				return
			}
			s.authenticate(w, r, uid, 0, false)
			return
		}
		if err != nil {
			denied()
			return
		}
		err = s.update(func(b *bolt.Bucket) error {
			current, e := user(b, uid)
			if e != nil {
				return e
			}
			if current.Revision != a.Revision || (current.Factor != "" && !current.checkFactor(v.Factor, s.now())) {
				return errDenied
			}
			current.Password = password
			current.Revision++
			if e = dropKeys(b, &current); e != nil {
				return e
			}
			current.log(s.now(), "password.reset", "")
			return saveUser(b, uid, current)
		})
		if err != nil {
			denied()
			return
		}
		writeJSON(w, 200, true)
	default:
		http.NotFound(w, r)
	}
}

func (c AccountConfig) provider(name string) (string, string, string) {
	switch name {
	case "google":
		return "https://accounts.google.com", c.GoogleID, c.GoogleSecret
	case "telegram":
		return "https://oauth.telegram.org", c.TelegramID, c.TelegramSecret
	}
	return "", "", ""
}
func (s *Server) oauth(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("provider")
	issuer, id, secret := s.cfg.Accounts.provider(name)
	if id == "" || secret == "" {
		http.NotFound(w, r)
		return
	}
	if !s.allow("oidc:"+clientIP(r), 20, time.Minute) {
		writeError(w, 429, "Попробуйте позже")
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	fail := func() { http.Redirect(w, r, "/?login_error=1", 303) }
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	start := strings.HasPrefix(r.URL.Path, "/account/oauth/")
	if !start && (cookie(r, "__Host-oauth") == "" || cookie(r, "__Host-oauth") != r.URL.Query().Get("state")) {
		fail()
		return
	}
	provider, err := oidc.NewProvider(ctx, issuer)
	if err != nil {
		fail()
		return
	}
	scopes := []string{oidc.ScopeOpenID, "profile"}
	if name == "google" {
		scopes = append(scopes, "email")
	}
	conf := oauth2.Config{ClientID: id, ClientSecret: secret, Endpoint: provider.Endpoint(), RedirectURL: s.cfg.Accounts.PublicURL + "/account/callback/" + name, Scopes: scopes}
	if start {
		verifier := oauth2.GenerateVerifier()
		state := randomToken(32)
		nonce := randomToken(24)
		if !s.remember("oauth:"+name+":"+HashSecret(state), verifier, nonce) {
			fail()
			return
		}
		putCookie(w, "__Host-oauth", state, 600)
		http.Redirect(w, r, conf.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oidc.Nonce(nonce)), 302)
		return
	}
	state := cookie(r, "__Host-oauth")

	flow, ok := s.consume("oauth:"+name+":"+HashSecret(state), "")
	if !ok {
		fail()
		return
	}
	putCookie(w, "__Host-oauth", "", -1)
	token, err := conf.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(flow.Value))
	if err != nil {
		fail()
		return
	}
	raw, _ := token.Extra("id_token").(string)
	proof, err := provider.Verifier(&oidc.Config{ClientID: id}).Verify(ctx, raw)
	if err != nil || proof.Subject == "" || proof.Nonce != flow.Owner {
		fail()
		return
	}
	var claims struct {
		Email         string
		EmailVerified bool `json:"email_verified"`
		Name          string
		ID            json.Number
	}
	if proof.Claims(&claims) != nil {
		fail()
		return
	}
	label := name + " · " + claims.Name
	if name == "google" {
		if !claims.EmailVerified || claims.Email == "" {
			fail()
			return
		}
		label = "Google · " + claims.Email
	}
	identity := name + ":" + proof.Subject
	uid, a, e := s.findUser(identity)
	if e != nil {
		uid, e = s.createUser(identity, label, "")
		if e != nil {
			fail()
			return
		}
	}
	s.authenticate(w, r, uid, a.Revision, true)
}
