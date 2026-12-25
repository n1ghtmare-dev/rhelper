package relay

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestPasswordHash(t *testing.T) {
	h := HashPassword("correct horse")
	if !checkPassword(h, "correct horse") || checkPassword(h, "wrong") || checkPassword("garbage", "x") {
		t.Fatal("checkPassword mismatch")
	}
}

func TestAdminPage(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	tok, err := AddControllerToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	get := func(login, pass string) (int, string) {
		cfg, err := LoadConfig(dir)
		if err != nil {
			t.Fatal(err)
		}
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "/tokens", nil)
		if pass != "" {
			lr := httptest.NewRequest("POST", "/tokens", strings.NewReader(url.Values{"login": {login}, "password": {pass}}.Encode()))
			lr.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			lw := httptest.NewRecorder()
			s.Handler().ServeHTTP(lw, lr)
			for _, c := range lw.Result().Cookies() {
				r.AddCookie(c)
			}
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		b, _ := io.ReadAll(w.Result().Body)
		// The plaintext token must also authenticate API calls.
		ar := httptest.NewRequest("GET", "/api/devices", nil)
		ar.Header.Set("Authorization", "Bearer "+tok)
		aw := httptest.NewRecorder()
		s.Handler().ServeHTTP(aw, ar)
		if aw.Code != http.StatusOK {
			t.Fatalf("api with token: %d", aw.Code)
		}
		return w.Code, string(b)
	}
	if code, _ := get("admin", ""); code != http.StatusNotFound {
		t.Fatalf("no password configured: %d", code)
	}
	if err := SetAdminPassword(dir, "short"); err == nil {
		t.Fatal("short password accepted")
	}
	if err := SetAdminPassword(dir, "s3cret-pass"); err != nil {
		t.Fatal(err)
	}
	if code, _ := get("", "s3cret-pass"); code != http.StatusUnauthorized {
		t.Fatal("password alone opened tokens")
	}
	if code, body := get("admin", "wrong-pass"); code != http.StatusUnauthorized || strings.Contains(body, tok) {
		t.Fatalf("wrong password: %d", code)
	}
	if code, body := get("admin", ""); code != http.StatusUnauthorized || strings.Contains(body, tok) || !strings.Contains(body, `type="password"`) {
		t.Fatalf("login form: %d", code)
	}
	if code, body := get("admin", "s3cret-pass"); code != http.StatusOK || !strings.Contains(body, tok) {
		t.Fatalf("right password: %d %s", code, body)
	}
}

func TestPasswordLogin(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	tok, err := AddControllerToken(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := SetAdminPassword(dir, "s3cret-pass"); err != nil {
		t.Fatal(err)
	}
	cfg, _ := LoadConfig(dir)
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	try := func(login, pw string) (int, string) {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"login":"`+login+`","password":"`+pw+`"}`))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	if code, body := try("admin", "nope"); code != http.StatusUnauthorized || strings.Contains(body, tok) {
		t.Fatalf("wrong: %d %s", code, body)
	}
	if code, _ := try("", "s3cret-pass"); code != http.StatusUnauthorized {
		t.Fatal("password alone issued a token")
	}
	if code, body := try("admin", "s3cret-pass"); code != http.StatusOK || !strings.Contains(body, tok) {
		t.Fatalf("right: %d %s", code, body)
	}
}
