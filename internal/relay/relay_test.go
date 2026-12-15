package relay

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// fakeClock is a manually advanced clock for Server.now.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type testEnv struct {
	srv   *Server
	http  *httptest.Server
	token string
	clock *fakeClock
	dir   string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	token, hash := NewToken()
	s, err := New(Config{DataDir: dir, ControllerTokenHashes: []string{hash}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	clock := &fakeClock{t: time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)}
	s.now = clock.Now
	hs := httptest.NewServer(s.Handler())
	t.Cleanup(hs.Close)
	return &testEnv{srv: s, http: hs, token: token, clock: clock, dir: dir}
}

// do performs a request; token "" means no Authorization header.
func (e *testEnv) do(t *testing.T, method, path, token string, body any) (int, []byte) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, e.http.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := e.http.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, buf.Bytes()
}

type startResp struct {
	PairID string `json:"pair_id"`
	Code   string `json:"code"`
}

type pairStatus struct {
	Status   string `json:"status"`
	DeviceID string `json:"device_id"`
	Secret   string `json:"secret"`
}

func (e *testEnv) start(t *testing.T) startResp {
	t.Helper()
	code, body := e.do(t, "POST", "/api/pair/start", "", nil)
	if code != http.StatusOK {
		t.Fatalf("pair/start: %d %s", code, body)
	}
	var sr startResp
	if err := json.Unmarshal(body, &sr); err != nil {
		t.Fatalf("decode start: %v (%s)", err, body)
	}
	return sr
}

func (e *testEnv) pairGet(t *testing.T, pairID string) pairStatus {
	t.Helper()
	code, body := e.do(t, "GET", "/api/pair/"+pairID, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET pair: %d %s", code, body)
	}
	var ps pairStatus
	if err := json.Unmarshal(body, &ps); err != nil {
		t.Fatalf("decode pair: %v (%s)", err, body)
	}
	return ps
}

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)

func TestPairFlow(t *testing.T) {
	e := newTestEnv(t)
	sr := e.start(t)
	if !sixDigits.MatchString(sr.Code) {
		t.Fatalf("code %q is not 6 digits", sr.Code)
	}
	if len(sr.PairID) < 32 {
		t.Fatalf("pair_id %q too short for 128 bits", sr.PairID)
	}

	if ps := e.pairGet(t, sr.PairID); ps.Status != "waiting" || ps.Secret != "" {
		t.Fatalf("before claim: %+v", ps)
	}

	// Claim without token is rejected.
	if code, _ := e.do(t, "POST", "/api/pair/claim", "", map[string]string{"code": sr.Code, "name": "laptop"}); code != http.StatusUnauthorized {
		t.Fatalf("claim without token: %d", code)
	}

	// Display form "482-913" is accepted too.
	shown := sr.Code[:3] + "-" + sr.Code[3:]
	code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": shown, "name": "Laptop"})
	if code != http.StatusOK {
		t.Fatalf("claim: %d %s", code, body)
	}
	var cr struct {
		DeviceID string `json:"device_id"`
		Name     string `json:"name"`
	}
	if err := json.Unmarshal(body, &cr); err != nil {
		t.Fatal(err)
	}
	if cr.DeviceID == "" || cr.Name != "Laptop" {
		t.Fatalf("claim resp: %+v", cr)
	}

	ps := e.pairGet(t, sr.PairID)
	if ps.Status != "claimed" || ps.Secret == "" || ps.DeviceID != cr.DeviceID {
		t.Fatalf("after claim: %+v", ps)
	}
	secret := ps.Secret

	ps2 := e.pairGet(t, sr.PairID)
	if ps2.Status != "claimed" || ps2.Secret != "" || ps2.DeviceID != cr.DeviceID {
		t.Fatalf("second GET must not reveal secret: %+v", ps2)
	}

	d, ok := e.srv.store.BySecret(secret)
	if !ok {
		t.Fatal("BySecret did not find device")
	}
	if d.Name != "Laptop" || d.ID != cr.DeviceID {
		t.Fatalf("device: %+v", d)
	}
	if _, ok := e.srv.store.BySecret(secret + "x"); ok {
		t.Fatal("BySecret matched wrong secret")
	}

	// Code is single-use.
	if code, _ := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr.Code, "name": "other"}); code != http.StatusNotFound {
		t.Fatalf("reused code: %d", code)
	}

	// Device list shows it.
	code, body = e.do(t, "GET", "/api/devices", e.token, nil)
	if code != http.StatusOK {
		t.Fatalf("devices: %d %s", code, body)
	}
	var list []map[string]any
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0]["id"] != cr.DeviceID || list[0]["name"] != "Laptop" || list[0]["online"] != false {
		t.Fatalf("devices list: %s", body)
	}
}

func TestPairCodeExpires(t *testing.T) {
	e := newTestEnv(t)
	sr := e.start(t)
	e.clock.Advance(10*time.Minute + time.Second)

	code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr.Code, "name": "pc"})
	if code != http.StatusNotFound {
		t.Fatalf("claim expired: %d %s", code, body)
	}
	if ps := e.pairGet(t, sr.PairID); ps.Status != "expired" || ps.Secret != "" {
		t.Fatalf("expired status: %+v", ps)
	}
	if code, _ := e.do(t, "GET", "/api/pair/nonexistent", "", nil); code != http.StatusNotFound {
		t.Fatalf("unknown pair id: %d", code)
	}
}

func TestClaimRateLimit(t *testing.T) {
	e := newTestEnv(t)
	sr := e.start(t)
	wrong := "000000"
	if sr.Code == wrong {
		wrong = "000001"
	}
	for i := 1; i <= 10; i++ {
		code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": wrong, "name": "x"})
		if code != http.StatusNotFound {
			t.Fatalf("attempt %d: %d %s", i, code, body)
		}
	}
	code, _ := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": wrong, "name": "x"})
	if code != http.StatusTooManyRequests {
		t.Fatalf("11th wrong claim: %d, want 429", code)
	}
	// Even the right code is blocked while limited.
	if code, _ := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr.Code, "name": "x"}); code != http.StatusTooManyRequests {
		t.Fatalf("right code while limited: %d, want 429", code)
	}
	// After the window passes, claims work again.
	e.clock.Advance(61 * time.Second)
	sr2 := e.start(t)
	if code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr2.Code, "name": "x"}); code != http.StatusOK {
		t.Fatalf("after window: %d %s", code, body)
	}
}

func TestPairStartRateLimit(t *testing.T) {
	e := newTestEnv(t)
	for i := 1; i <= 30; i++ {
		e.start(t)
	}
	if code, _ := e.do(t, "POST", "/api/pair/start", "", nil); code != http.StatusTooManyRequests {
		t.Fatalf("31st start in a minute: %d, want 429", code)
	}
	e.clock.Advance(61 * time.Second)
	e.start(t)
}

func TestPairStartLiveCap(t *testing.T) {
	e := newTestEnv(t)
	for i := 1; i <= 100; i++ {
		if i%30 == 1 && i > 1 {
			e.clock.Advance(61 * time.Second) // stay under the start rate limit
		}
		e.start(t)
	}
	e.clock.Advance(61 * time.Second)
	if code, _ := e.do(t, "POST", "/api/pair/start", "", nil); code != http.StatusTooManyRequests {
		t.Fatalf("101st live pairing: %d, want 429", code)
	}
	// Once codes expire, starting works again.
	e.clock.Advance(10 * time.Minute)
	e.start(t)
}

func TestClaimConflictKeepsCode(t *testing.T) {
	e := newTestEnv(t)
	sr := e.start(t)
	if code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr.Code, "name": "pc"}); code != http.StatusOK {
		t.Fatalf("first claim: %d %s", code, body)
	}
	sr2 := e.start(t)
	if code, _ := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr2.Code, "name": "PC"}); code != http.StatusConflict {
		t.Fatalf("duplicate name: %d, want 409", code)
	}
	if code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr2.Code, "name": "pc2"}); code != http.StatusOK {
		t.Fatalf("code unusable after 409: %d %s", code, body)
	}
	if ps := e.pairGet(t, sr2.PairID); ps.Status != "claimed" || ps.Secret == "" {
		t.Fatalf("after retry: %+v", ps)
	}
}

func TestNormalizeCode(t *testing.T) {
	for in, want := range map[string]string{"482-913": "482913", "482 913": "482913", "482913": "482913", "48a913": "", "482.913": ""} {
		if got := normalizeCode(in); got != want {
			t.Errorf("normalizeCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewRejectsBadHash(t *testing.T) {
	if _, err := New(Config{DataDir: t.TempDir(), ControllerTokenHashes: []string{"not-a-hash"}}); err == nil {
		t.Fatal("New accepted a non-hex token hash")
	}
}

func TestControllerAuth(t *testing.T) {
	e := newTestEnv(t)
	if code, _ := e.do(t, "GET", "/api/devices", "", nil); code != http.StatusUnauthorized {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := e.do(t, "GET", "/api/devices", "wrong-token", nil); code != http.StatusUnauthorized {
		t.Fatalf("wrong token: %d", code)
	}
	if code, _ := e.do(t, "GET", "/api/devices", e.token, nil); code != http.StatusOK {
		t.Fatalf("right token: %d", code)
	}
}

func TestDeviceRenameDelete(t *testing.T) {
	e := newTestEnv(t)
	var disconnected []string
	e.srv.disconnect = func(id string) { disconnected = append(disconnected, id) }

	sr := e.start(t)
	code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr.Code, "name": "a"})
	if code != http.StatusOK {
		t.Fatalf("claim: %d %s", code, body)
	}
	var cr struct {
		DeviceID string `json:"device_id"`
	}
	_ = json.Unmarshal(body, &cr)

	// Duplicate name (case-insensitive) on claim is rejected.
	sr2 := e.start(t)
	if code, _ := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr2.Code, "name": "A"}); code != http.StatusConflict {
		t.Fatalf("duplicate name: %d", code)
	}

	if code, _ := e.do(t, "PATCH", "/api/devices/"+cr.DeviceID, "", map[string]string{"name": "b"}); code != http.StatusUnauthorized {
		t.Fatalf("patch no token: %d", code)
	}
	if code, body := e.do(t, "PATCH", "/api/devices/"+cr.DeviceID, e.token, map[string]string{"name": "Office"}); code != http.StatusOK {
		t.Fatalf("patch: %d %s", code, body)
	}
	if d, ok := e.srv.store.ByName("office"); !ok || d.ID != cr.DeviceID {
		t.Fatalf("ByName after rename: %+v %v", d, ok)
	}
	if code, _ := e.do(t, "PATCH", "/api/devices/nope", e.token, map[string]string{"name": "z"}); code != http.StatusNotFound {
		t.Fatalf("patch unknown: %d", code)
	}

	if code, _ := e.do(t, "DELETE", "/api/devices/"+cr.DeviceID, e.token, nil); code != http.StatusNoContent {
		t.Fatalf("delete: %d", code)
	}
	if _, ok := e.srv.store.ByID(cr.DeviceID); ok {
		t.Fatal("device still present after delete")
	}
	if len(disconnected) != 1 || disconnected[0] != cr.DeviceID {
		t.Fatalf("disconnect hook: %v", disconnected)
	}
	if code, _ := e.do(t, "DELETE", "/api/devices/"+cr.DeviceID, e.token, nil); code != http.StatusNotFound {
		t.Fatalf("delete again: %d", code)
	}
}

func TestStorePersists(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "devices.json")
	st, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	const secret = "super-secret-value-0123456789"
	if err := st.Add(Device{ID: "abc123", Name: "Home-PC", SecretHash: HashSecret(secret)}); err != nil {
		t.Fatal(err)
	}
	if err := st.Touch("abc123", proto.Hello{DeviceID: "abc123", OS: "windows", Arch: "amd64", Hostname: "HOME", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPaused("abc123", true); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatal("plaintext secret stored in devices.json")
	}

	st2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := st2.ByID("abc123")
	if !ok {
		t.Fatal("device not persisted")
	}
	if d.Name != "Home-PC" || d.OS != "windows" || d.Hostname != "HOME" || !d.Paused || d.LastSeen.IsZero() {
		t.Fatalf("persisted device: %+v", d)
	}
	if _, ok := st2.BySecret(secret); !ok {
		t.Fatal("BySecret after reload")
	}
	if _, ok := st2.ByName("home-pc"); !ok {
		t.Fatal("ByName case-insensitive")
	}
	if len(st2.List()) != 1 {
		t.Fatal("List")
	}
	if err := st2.Remove("abc123"); err != nil {
		t.Fatal(err)
	}
	st3, _ := Load(path)
	if len(st3.List()) != 0 {
		t.Fatal("Remove not persisted")
	}
}

func TestLoadConfig(t *testing.T) {
	dir := t.TempDir()
	_, hash := NewToken()
	b, _ := json.Marshal(map[string]any{"controller_token_hashes": []string{hash}, "download_dir": "/srv/dl"})
	if err := os.WriteFile(filepath.Join(dir, "relay.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DataDir != dir || cfg.Listen != "127.0.0.1:8790" || cfg.DownloadDir != "/srv/dl" || len(cfg.ControllerTokenHashes) != 1 {
		t.Fatalf("cfg: %+v", cfg)
	}
}

func TestNewToken(t *testing.T) {
	tok, hash := NewToken()
	tok2, _ := NewToken()
	if tok == tok2 || len(tok) != 43 {
		t.Fatalf("token %q", tok)
	}
	if hash != HashSecret(tok) {
		t.Fatal("hash mismatch")
	}
}

func TestSelfUnpair(t *testing.T) {
	e := newTestEnv(t)
	var disconnected []string
	e.srv.disconnect = func(id string) { disconnected = append(disconnected, id) }

	pair := func(name string) (id, secret string) {
		sr := e.start(t)
		if code, body := e.do(t, "POST", "/api/pair/claim", e.token, map[string]string{"code": sr.Code, "name": name}); code != http.StatusOK {
			t.Fatalf("claim %s: %d %s", name, code, body)
		}
		ps := e.pairGet(t, sr.PairID)
		return ps.DeviceID, ps.Secret
	}
	id, secret := pair("self")
	otherID, _ := pair("other")

	// No secret, wrong secret and a controller token are all rejected.
	for _, tok := range []string{"", "wrong-secret", e.token} {
		if code, _ := e.do(t, "DELETE", "/api/self", tok, nil); code != http.StatusUnauthorized {
			t.Fatalf("DELETE /api/self with %q: %d, want 401", tok, code)
		}
	}
	if len(disconnected) != 0 {
		t.Fatalf("disconnect on rejected request: %v", disconnected)
	}

	if code, body := e.do(t, "DELETE", "/api/self", secret, nil); code != http.StatusNoContent {
		t.Fatalf("DELETE /api/self: %d %s", code, body)
	}
	if _, ok := e.srv.store.ByID(id); ok {
		t.Fatal("device still present after self-unpair")
	}
	if _, ok := e.srv.store.ByID(otherID); !ok {
		t.Fatal("other device removed too")
	}
	if len(disconnected) != 1 || disconnected[0] != id {
		t.Fatalf("disconnect hook: %v", disconnected)
	}
	// The secret no longer works.
	if code, _ := e.do(t, "DELETE", "/api/self", secret, nil); code != http.StatusUnauthorized {
		t.Fatalf("DELETE /api/self again: %d, want 401", code)
	}
}
