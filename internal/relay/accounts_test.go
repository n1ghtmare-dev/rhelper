package relay

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

type testBrowser struct {
	t       *testing.T
	s       *Server
	cookies map[string]*http.Cookie
	token   string
}

func (b *testBrowser) do(method, path string, data any, status int) string {
	b.t.Helper()
	payload, err := json.Marshal(data)
	if err != nil {
		b.t.Fatal(err)
	}
	r := httptest.NewRequest(method, "https://relay.example.org"+path, strings.NewReader(string(payload)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-RHelper", "web")
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	for _, c := range b.cookies {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	b.s.Handler().ServeHTTP(w, r)
	if w.Code != status {
		b.t.Fatalf("%s %s: got %d want %d", method, path, w.Code, status)
	}
	for _, c := range w.Result().Cookies() {
		if !c.Secure || !c.HttpOnly || c.Path != "/" {
			b.t.Fatal("unsafe cookie")
		}
		if b.cookies == nil {
			b.cookies = map[string]*http.Cookie{}
		}
		b.cookies[c.Name] = c
	}
	return w.Body.String()
}

func (b *testBrowser) json(method, path string, data any) map[string]any {
	b.t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(b.do(method, path, data, 200)), &result); err != nil {
		b.t.Fatal(err)
	}
	return result
}

func accountServer(t *testing.T, c Config) *Server {
	t.Helper()
	s, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func accountConfig(t *testing.T) Config {
	return Config{DataDir: t.TempDir(), ControllerTokens: []string{"legacy-key"}, Accounts: AccountConfig{PublicURL: "https://relay.example.org", SMTPFrom: "test@example.org", SMTPAddress: "smtp.example.org:587"}}
}
func (b *testBrowser) mail(email, purpose string) string {
	var code string
	b.s.accounts.send = func(to, p, c string) error {
		if to != email || purpose != p {
			b.t.Fatal("wrong email challenge")
		}
		code = c
		return nil
	}
	b.do("POST", "/account/auth/code", map[string]string{"email": email, "purpose": purpose}, 200)
	if len(code) != 8 {
		b.t.Fatal("missing email challenge")
	}
	return code
}

const testPassword = "example-passphrase"

func (b *testBrowser) register(email string) string {
	code := b.mail(email, "register")
	b.do("POST", "/account/auth/register", map[string]string{"email": email, "password": testPassword, "code": code}, 200)
	info := b.json("GET", "/account/info", nil)
	if info["label"] != email {
		b.t.Fatal("wrong user")
	}
	return info["id"].(string)
}
func (b *testBrowser) pair() string {
	code := b.json("POST", "/api/pair/start", nil)["code"]
	return b.json("POST", "/api/pair/claim", map[string]any{"name": "Дом", "code": code})["device_id"].(string)
}
func (b *testBrowser) key() testBrowser {
	key := b.json("POST", "/account/settings/key", map[string]string{"name": "Codex"})
	return testBrowser{t: b.t, s: b.s, token: key["token"].(string)}
}
func TestAccountBoundaries(t *testing.T) {
	cfg := accountConfig(t)
	s := accountServer(t, cfg)
	now := time.Now()
	s.now = func() time.Time { return now }
	alice, bob, legacy := testBrowser{t: t, s: s}, testBrowser{t: t, s: s}, testBrowser{t: t, s: s, token: "legacy-key"}
	alice.register("alice@example.org")
	guest := bob.register("bob@example.org")
	aid, bid, lid := alice.pair(), bob.pair(), legacy.pair()
	ak, bk := alice.key(), bob.key()
	for _, tc := range []struct {
		b  *testBrowser
		id string
	}{{&alice, aid}, {&bob, bid}, {&legacy, lid}, {&ak, aid}, {&bk, bid}} {
		var list []deviceView
		if json.Unmarshal([]byte(tc.b.do("GET", "/api/devices", nil, 200)), &list) != nil || len(list) != 1 || list[0].ID != tc.id {
			t.Fatal("device isolation")
		}
	}
	for _, path := range []string{"/tokens", "/tgapi/devices"} {
		alice.do("GET", path, nil, 404)
	}
	alice.do("POST", "/api/login", nil, 404)
	path := "/api/devices/" + aid
	bob.do("POST", path+"/call", map[string]string{"op": "sysinfo"}, 404)
	grant := map[string]any{"device": aid, "guest": guest, "minutes": 2}
	share := func() { alice.do("POST", "/account/settings/share", grant, 200) }
	share()
	if !strings.Contains(bob.do("GET", "/api/devices", nil, 200), aid) || strings.Contains(bk.do("GET", "/api/devices", nil, 200), aid) {
		t.Fatal("share scope")
	}
	bob.do("POST", path+"/call", map[string]string{"op": "sysinfo"}, 200)
	bob.do("POST", path+"/call", map[string]string{"op": "exec"}, 404)
	bob.do("PATCH", path, map[string]string{"name": "other"}, 404)
	bob.do("DELETE", path, nil, 404)
	alice.do("POST", "/account/settings/unshare", grant, 200)
	bob.do("POST", path+"/call", map[string]string{"op": "screenshot"}, 404)
	share()
	now = now.Add(3 * time.Minute)
	bob.do("POST", path+"/call", map[string]string{"op": "sysinfo"}, 404)
	info := alice.json("GET", "/account/info", nil)
	k := info["keys"].([]any)[0].(map[string]any)
	if k["Digest"] != "" {
		t.Fatal("leaked digest")
	}
	alice.do("POST", "/account/settings/revoke", map[string]any{"id": k["ID"]}, 200)
	ak.do("GET", "/api/devices", nil, 401)
	s.Close()
	bob.s = accountServer(t, cfg)
	bob.s.now = func() time.Time { return now }
	bk.s = bob.s
	if !strings.Contains(bk.do("GET", "/api/devices", nil, 200), bid) {
		t.Fatal("lost device after restart")
	}
	now = now.Add(91 * 24 * time.Hour)
	bk.do("GET", "/api/devices", nil, 401)
	bob.do("GET", "/api/devices", nil, 401)
}

func TestFactorsAndReset(t *testing.T) {
	s := accountServer(t, accountConfig(t))
	now := time.Now()
	s.now = func() time.Time { return now }
	b := testBrowser{t: t, s: s}
	const email = "user@example.org"
	b.register(email)
	k := b.key()
	secret := b.json("POST", "/account/settings/factor-start", nil)["secret"].(string)
	code, err := totp.GenerateCode(secret, now)
	if err != nil {
		t.Fatal(err)
	}
	recovery := b.json("POST", "/account/settings/factor-enable", map[string]string{"code": code})["recovery"]
	k.do("GET", "/api/devices", nil, 401)
	b.do("POST", "/account/auth/logout", nil, 200)
	login := func() {
		if b.json("POST", "/account/auth/login", map[string]string{"email": email, "password": testPassword})["factor"] != true {
			t.Fatal("missing factor challenge")
		}
		b.do("GET", "/api/devices", nil, 401)
	}
	verified := b.json("POST", "/account/auth/verify", map[string]string{"email": email, "purpose": "reset", "code": b.mail(email, "reset")})
	if verified["factor"] != true {
		t.Fatal("missing second factor on reset")
	}
	b.do("POST", "/account/auth/reset", map[string]any{"email": email, "proof": verified["proof"], "password": testPassword}, 401)
	login()
	b.do("POST", "/account/auth/factor", map[string]string{"code": code}, 401)
	now = now.Add(time.Minute)
	login()
	code, _ = totp.GenerateCode(secret, now)
	b.do("POST", "/account/auth/factor", map[string]string{"code": code}, 200)
	b.do("POST", "/account/auth/logout", nil, 200)
	login()
	b.do("POST", "/account/auth/factor", map[string]any{"code": recovery}, 200)
	if b.json("GET", "/account/info", nil)["factor"] != false {
		t.Fatal("recovery failed")
	}
	k = b.key()
	reset := map[string]string{"email": email, "password": "new-passphrase", "code": b.mail(email, "reset")}
	b.do("POST", "/account/auth/reset", reset, 200)
	b.do("POST", "/account/auth/reset", reset, 401)
	b.do("GET", "/api/devices", nil, 401)
	k.do("GET", "/api/devices", nil, 401)
	b.do("POST", "/account/auth/login", reset, 200)
}

func TestPortalAndOwner(t *testing.T) {
	cfg := accountConfig(t)
	cfg.AdminLogin = "operator"
	cfg.AdminPassword = HashPassword(testPassword)
	cfg.Accounts.GoogleID = "test"
	cfg.Accounts.GoogleSecret = "test"
	cfg.DownloadDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(cfg.DownloadDir, "install.ps1"), []byte(utf8BOM+"__RH_PUBLIC_URL__"), 0600); err != nil {
		t.Fatal(err)
	}
	s := accountServer(t, cfg)
	b := testBrowser{t: t, s: s}
	for _, path := range []string{"/", "/admin", "/app", "/signup"} {
		page := b.do("GET", path, nil, 200)
		if !strings.Contains(page, `data-hosted="1"`) {
			t.Fatal("missing hosted portal")
		}
		if !strings.Contains(page, `src="data:image/svg+xml;base64,`+base64.StdEncoding.EncodeToString(banner)+`"`) {
			t.Fatal("missing embedded device diagram", path)
		}
	}
	for _, path := range []string{"/devices.js", "/install-command.js", "/portal.js", "/portal.css", "/manrope.ttf", "/banner.svg", "/meadow.webp"} {
		if len(b.do("GET", path, nil, 200)) < 128 {
			t.Fatal("empty asset", path)
		}
	}
	if b.do("GET", "/i", nil, 200) != cfg.Accounts.PublicURL {
		t.Fatal("installer not bound to relay")
	}
	b.do("GET", "/account/callback/google?state=unknown", nil, 303)
	b.do("GET", "/api/devices", nil, 401)
	legacy := testBrowser{t: t, s: s, token: "legacy-key"}
	id := legacy.pair()
	b.do("POST", "/account/auth/owner", map[string]string{"password": testPassword}, 404)
	for _, input := range []map[string]string{
		{"password": testPassword},
		{"login": "admin", "password": testPassword},
		{"login": "operator", "password": "wrong"},
	} {
		b.do("POST", "/account/auth/login", input, 401)
	}
	b.do("GET", "/api/devices", nil, 401)
	b.do("POST", "/account/auth/login", map[string]string{"login": "operator", "password": testPassword}, 200)
	if !strings.Contains(b.do("GET", "/api/devices", nil, 200), id) {
		t.Fatal("owner lost legacy device")
	}
	r := httptest.NewRequest("DELETE", cfg.Accounts.PublicURL+"/api/devices/"+id, nil)
	r.AddCookie(b.cookies[sessionName])
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("missing client header accepted: %d", w.Code)
	}
	r.Header.Set("X-RHelper", "web")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("cross-site action accepted")
	}
	k := b.key()
	b.do("POST", "/account/settings/logout-all", nil, 200)
	k.do("GET", "/api/devices", nil, 401)
	b.do("GET", "/api/devices", nil, 401)
	legacy.do("GET", "/api/devices", nil, 200)
}

func TestSeparateEmailVerification(t *testing.T) {
	b := testBrowser{t: t, s: accountServer(t, accountConfig(t))}
	now := time.Now()
	b.s.now = func() time.Time { return now }
	const email = "test@example.org"
	const verify = "/account/auth/verify"
	const register = "/account/auth/register"
	const reset = "/account/auth/reset"
	data := map[string]string{"email": email, "purpose": "register", "code": "bad"}
	code := b.mail(email, "register")
	b.do("POST", verify, data, 401)
	data["code"] = code
	result := b.json("POST", verify, data)
	if result["factor"] != false || len(result["proof"].(string)) < 32 || len(b.cookies) != 0 {
		t.Fatal("invalid grant or premature session")
	}
	b.do("POST", verify, data, 401)
	final := map[string]string{"proof": result["proof"].(string), "email": "other@example.org", "password": testPassword}
	b.do("POST", register, final, 401)
	final["email"] = email
	b.do("POST", reset, final, 401)
	final["password"] = "short"
	b.do("POST", register, final, 400)
	final["password"] = testPassword
	b.do("POST", register, final, 200)
	b.do("POST", register, final, 401)
	if b.json("GET", "/account/info", nil)["label"] != email {
		t.Fatal("missing account")
	}
	data["purpose"] = "reset"
	grant := func() string {
		data["code"] = b.mail(email, "reset")
		return b.json("POST", verify, data)["proof"].(string)
	}
	final["proof"] = grant()
	now = now.Add(11 * time.Minute)
	b.do("POST", reset, final, 401)
	older := grant()
	final["proof"] = grant()
	b.do("POST", reset, final, 200)
	final["proof"] = older
	b.do("POST", reset, final, 401)
}

// One account can neither guess pairing codes for long nor use up the limit
// that everybody shares.
func TestAccountClaimLimit(t *testing.T) {
	s := accountServer(t, accountConfig(t))
	now := time.Now()
	s.now = func() time.Time { return now }
	mallory, alice := testBrowser{t: t, s: s}, testBrowser{t: t, s: s}
	mallory.register("mallory@example.org")
	alice.register("alice@example.org")
	guess := map[string]string{"code": "bad", "name": "x"}
	for range accountClaims {
		mallory.do("POST", "/api/pair/claim", guess, 404)
	}
	mallory.do("POST", "/api/pair/claim", guess, 429)
	alice.pair()
	tried := accountClaims
	for tried < accountClaimsDaily {
		now = now.Add(accountClaimWindow + time.Second)
		for i := 0; i < accountClaims && tried < accountClaimsDaily; i++ {
			mallory.do("POST", "/api/pair/claim", guess, 404)
			tried++
		}
	}
	now = now.Add(accountClaimWindow + time.Second)
	mallory.do("POST", "/api/pair/claim", guess, 429)
}

func TestPairStartLimitPerAddress(t *testing.T) {
	s := accountServer(t, accountConfig(t))
	b := testBrowser{t: t, s: s}
	for range ipPairStarts {
		b.do("POST", "/api/pair/start", nil, 200)
	}
	b.do("POST", "/api/pair/start", nil, 429)
}

// Knowing the password does not give endless guesses of the second factor.
func TestFactorGuessLimit(t *testing.T) {
	s := accountServer(t, accountConfig(t))
	now := time.Now()
	s.now = func() time.Time { return now }
	b := testBrowser{t: t, s: s}
	b.register("user@example.org")
	secret := b.json("POST", "/account/settings/factor-start", nil)["secret"].(string)
	code, _ := totp.GenerateCode(secret, now)
	b.json("POST", "/account/settings/factor-enable", map[string]string{"code": code})
	b.do("POST", "/account/auth/logout", nil, 200)
	login := map[string]string{"email": "user@example.org", "password": testPassword}
	for range 10 {
		now = now.Add(10 * time.Second)
		b.do("POST", "/account/auth/login", login, 200)
		b.do("POST", "/account/auth/factor", map[string]string{"code": "x"}, 401)
	}
	b.do("POST", "/account/auth/login", login, 200)
	code, _ = totp.GenerateCode(secret, now)
	b.do("POST", "/account/auth/factor", map[string]string{"code": code}, 401)
	now = now.Add(16 * time.Minute)
	b.do("POST", "/account/auth/login", login, 200)
	code, _ = totp.GenerateCode(secret, now)
	b.do("POST", "/account/auth/factor", map[string]string{"code": code}, 200)
}
