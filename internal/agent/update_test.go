package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// fakeVersionEnv: when set, the test binary run as "<bin> version" prints
// its value and exits, so a copy of it is a real "new agent build" for the
// self-test (selfTest).
const fakeVersionEnv = "RHELPER_TEST_FAKE_VERSION"

func TestMain(m *testing.M) {
	if v := os.Getenv(fakeVersionEnv); v != "" && len(os.Args) > 1 && os.Args[1] == "version" {
		if v == "hang" {
			time.Sleep(time.Hour)
		}
		fmt.Println(v)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// noSelfTest stubs the self-test for fake payloads that are not programs.
func noSelfTest(t *testing.T) {
	t.Helper()
	old := selfTest
	selfTest = func(context.Context, string, string) error { return nil }
	t.Cleanup(func() { selfTest = old })
}

// testBinary is this test executable: a payload that passes the self-test
// when fakeVersionEnv is set.
func testBinary(t *testing.T) []byte {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The new build is started once ("version") before it replaces the old one.
func TestUpdateSelfTest(t *testing.T) {
	payload := testBinary(t)
	for _, tc := range []struct {
		name, reports string
		ok            bool
	}{
		{"matching version", "1.0.1", true},
		{"other version", "1.0.0", false},
		{"v prefix", "v1.0.1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(fakeVersionEnv, tc.reports)
			rel := &updateRelay{version: "1.0.1", payload: payload}
			srv := rel.start(t)
			exe := fakeExe(t)
			r, err := Update(context.Background(), srv.URL, "1.0.0", exe)
			if tc.ok {
				if err != nil || r == nil {
					t.Fatalf("Update = %+v, %v", r, err)
				}
				if b, _ := os.ReadFile(exe); len(b) != len(payload) {
					t.Fatal("exe not replaced")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "self-test") || !strings.Contains(err.Error(), tc.reports) {
				t.Fatalf("err = %v, want a self-test failure naming %q", err, tc.reports)
			}
			if got := readFile(t, exe); got != "old binary" {
				t.Fatal("exe replaced despite a failed self-test")
			}
			if names := dirNames(t, exe); len(names) != 1 {
				t.Fatalf("files next to the exe = %v, want only the exe", names)
			}
		})
	}
}

// Not a program at all (or one that hangs): refused, nothing replaced.
func TestUpdateSelfTestNotRunnable(t *testing.T) {
	rel := &updateRelay{version: "1.0.1", payload: []byte("this is not an executable")}
	srv := rel.start(t)
	exe := fakeExe(t)
	if _, err := Update(context.Background(), srv.URL, "1.0.0", exe); err == nil || !strings.Contains(err.Error(), "self-test") {
		t.Fatalf("err = %v, want a self-test failure", err)
	}
	if got := readFile(t, exe); got != "old binary" {
		t.Fatal("exe replaced by a non-executable")
	}
	if names := dirNames(t, exe); len(names) != 1 {
		t.Fatalf("files next to the exe = %v", names)
	}
}

func TestSelfTestTimeout(t *testing.T) {
	t.Setenv(fakeVersionEnv, "hang")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := selfTest(ctx, exe, "1.0.1"); err == nil || !strings.Contains(err.Error(), "did not finish") {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("took %v", took)
	}
}

// The relay waits longer for the update op than the agent may spend on it.
func TestUpdateCallTimeoutCoversAgentLimits(t *testing.T) {
	// ApplyUpdate's downloadTimeout covers the download and the self-test.
	agentMax := manifestTimeout + downloadTimeout
	if relay := time.Duration(proto.UpdateCallTimeoutSec) * time.Second; relay < agentMax+30*time.Second {
		t.Fatalf("UpdateCallTimeoutSec %v < agent limits %v + 30 s margin", relay, agentMax)
	}
}

// Automatic checks wait for the calls in flight; the explicit op does not.
func TestCheckLoggedDefersWhileBusy(t *testing.T) {
	noSelfTest(t)
	old := idleRetry
	idleRetry = 20 * time.Millisecond
	defer func() { idleRetry = old }()
	rel := &updateRelay{version: "1.0.1", payload: []byte("new")}
	srv := rel.start(t)
	var busy atomic.Bool
	busy.Store(true)
	u := &Updater{RelayURL: srv.URL, Current: "1.0.0", Exe: fakeExe(t), OnUpdated: func(string, string) {}, Busy: busy.Load}
	done := make(chan struct{})
	go func() { u.CheckLogged(context.Background()); close(done) }()
	time.Sleep(200 * time.Millisecond)
	if n := rel.downloads.Load(); n != 0 {
		t.Fatalf("downloaded %d times while busy", n)
	}
	u.CheckLogged(context.Background()) // a second deferred check just returns
	busy.Store(false)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("deferred check never ran")
	}
	if n := rel.downloads.Load(); n != 1 {
		t.Fatalf("downloads = %d, want 1", n)
	}
}

// updateRelay serves /dl/manifest.json announcing version with sha (of the
// payload unless sha is set) and the payload at /dl/rh-agent-new.
type updateRelay struct {
	version   string
	payload   []byte
	sha       string
	downloads atomic.Int32
}

func (u *updateRelay) start(t *testing.T) *httptest.Server {
	t.Helper()
	sum := sha256.Sum256(u.payload)
	sha := hex.EncodeToString(sum[:])
	if u.sha != "" {
		sha = u.sha
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /dl/manifest.json", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"version": u.version,
			"files": map[string]any{
				platformKey(): map[string]string{"url": "/dl/rh-agent-new", "sha256": sha},
				"plan9-mips":  map[string]string{"url": "/dl/other", "sha256": strings.Repeat("0", 64)},
			},
		})
	})
	mux.HandleFunc("GET /dl/rh-agent-new", func(w http.ResponseWriter, r *http.Request) {
		u.downloads.Add(1)
		w.Write(u.payload)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// fakeExe creates an "installed agent" in a temp dir.
func fakeExe(t *testing.T) string {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "rh-agent.exe")
	if err := os.WriteFile(exe, []byte("old binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// dirNames lists the files next to exe.
func dirNames(t *testing.T, exe string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Dir(exe))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func TestUpdateNewer(t *testing.T) {
	noSelfTest(t)
	rel := &updateRelay{version: "1.0.1", payload: []byte("new binary v1.0.1")}
	srv := rel.start(t)
	exe := fakeExe(t)

	r, err := Update(context.Background(), srv.URL, "1.0.0", exe)
	if err != nil {
		t.Fatal(err)
	}
	if r == nil || r.Version != "1.0.1" {
		t.Fatalf("release = %+v, want 1.0.1", r)
	}
	if got := readFile(t, exe); got != "new binary v1.0.1" {
		t.Fatalf("exe = %q, want the new binary", got)
	}
	for _, n := range dirNames(t, exe) {
		if n != "rh-agent.exe" && !strings.HasPrefix(n, "rh-agent.exe.old") {
			t.Errorf("leftover file %q next to the exe", n)
		}
	}
	if fi, err := os.Stat(exe); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o755 {
		t.Errorf("new exe mode = %v, want the old one (0755)", fi.Mode())
	}
	// The old image is kept as .old (Windows) and removed by CleanupOld.
	CleanupOld(context.Background(), exe, time.Millisecond, 3)
	for _, n := range dirNames(t, exe) {
		if n != "rh-agent.exe" {
			t.Errorf("CleanupOld left %q", n)
		}
	}
}

func TestUpdateBadHash(t *testing.T) {
	rel := &updateRelay{version: "1.0.1", payload: []byte("evil binary"), sha: strings.Repeat("ab", 32)}
	srv := rel.start(t)
	exe := fakeExe(t)

	r, err := Update(context.Background(), srv.URL, "1.0.0", exe)
	if err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("err = %v, want a sha256 mismatch (release %+v)", err, r)
	}
	if rel.downloads.Load() != 1 {
		t.Fatalf("downloads = %d, want 1", rel.downloads.Load())
	}
	if got := readFile(t, exe); got != "old binary" {
		t.Fatalf("exe = %q, the original must stay untouched", got)
	}
	if names := dirNames(t, exe); len(names) != 1 {
		t.Fatalf("files next to the exe = %v, want only the exe", names)
	}
}

func TestUpdateSameVersion(t *testing.T) {
	for _, tc := range []struct{ manifest, cur string }{
		{"1.0.0", "1.0.0"},
		{"1.0.0", "v1.0.0"},
		{"1.0.0", "1.0.1"}, // older on the relay: never downgrade
		{"2.0.0", "dev"},   // dev builds never update
	} {
		rel := &updateRelay{version: tc.manifest, payload: []byte("other binary")}
		srv := rel.start(t)
		exe := fakeExe(t)
		r, err := Update(context.Background(), srv.URL, tc.cur, exe)
		if err != nil || r != nil {
			t.Errorf("%s→%s: release %+v, err %v; want nothing", tc.cur, tc.manifest, r, err)
		}
		if rel.downloads.Load() != 0 {
			t.Errorf("%s→%s: downloaded %d times", tc.cur, tc.manifest, rel.downloads.Load())
		}
		if got := readFile(t, exe); got != "old binary" {
			t.Errorf("%s→%s: exe changed to %q", tc.cur, tc.manifest, got)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
		ok   bool
	}{
		{"1.0.0", "1.0.1", -1, true},
		{"v1.2.3", "1.2.3", 0, true},
		{"1.10.0", "1.9.9", 1, true},
		{"2.0.0", "10.0.0", -1, true},
		{"v0.0.1", "v0.0.0", 1, true},
		{"dev", "1.0.0", 0, false},
		{"1.0", "1.0.0", 0, false},
		{"1.0.0-rc1", "1.0.0", 0, false},
		{"1.0.x", "1.0.0", 0, false},
		{"", "1.0.0", 0, false},
		{"1.0.0", "v", 0, false},
	} {
		got, ok := compareVersions(tc.a, tc.b)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("compareVersions(%q, %q) = %d, %v; want %d, %v", tc.a, tc.b, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseManifest(t *testing.T) {
	const relayURL = "https://rh.example.com"
	good := `{"version":"1.2.3","files":{"` + platformKey() + `":{"url":"/dl/rh-agent","sha256":"` + strings.Repeat("AB", 32) + `"}}}`
	m, err := parseManifest([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.release(relayURL)
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != "1.2.3" || r.URL != "https://rh.example.com/dl/rh-agent" || r.SHA256 != strings.Repeat("ab", 32) {
		t.Fatalf("release = %+v", r)
	}

	for name, body := range map[string]string{
		"not json":    `{`,
		"no version":  `{"files":{}}`,
		"dev version": `{"version":"dev","files":{}}`,
	} {
		if _, err := parseManifest([]byte(body)); err == nil {
			t.Errorf("%s: parsed without error", name)
		}
	}
	for name, file := range map[string]string{
		"bad sha":      `{"url":"/dl/x","sha256":"xyz"}`,
		"short sha":    `{"url":"/dl/x","sha256":"abcd"}`,
		"no url":       `{"sha256":"` + strings.Repeat("0", 64) + `"}`,
		"foreign host": `{"url":"https://evil.example.com/x","sha256":"` + strings.Repeat("0", 64) + `"}`,
		"plain http":   `{"url":"http://rh.example.com/x","sha256":"` + strings.Repeat("0", 64) + `"}`,
	} {
		m, err := parseManifest([]byte(`{"version":"1.2.3","files":{"` + platformKey() + `":` + file + `}}`))
		if err == nil {
			_, err = m.release(relayURL)
		}
		if err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// No build for this platform: an error, not a silent "up to date".
	m, err = parseManifest([]byte(`{"version":"1.2.3","files":{"plan9-mips":{"url":"/x","sha256":"` + strings.Repeat("0", 64) + `"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.release(relayURL); err == nil {
		t.Error("missing platform accepted")
	}
}

func TestCheckUpdate(t *testing.T) {
	rel := &updateRelay{version: "1.0.1", payload: []byte("x")}
	srv := rel.start(t)
	r, err := CheckUpdate(context.Background(), srv.URL, "1.0.0")
	if err != nil || r == nil || r.Version != "1.0.1" || !strings.HasPrefix(r.URL, srv.URL+"/dl/") {
		t.Fatalf("CheckUpdate = %+v, %v", r, err)
	}
	if r, err := CheckUpdate(context.Background(), srv.URL, "dev"); r != nil || err != nil {
		t.Fatalf("dev: %+v, %v", r, err)
	}
	if _, err := CheckUpdate(context.Background(), "http://example.com", "1.0.0"); err == nil {
		t.Fatal("plain http to a non-loopback relay accepted")
	}
	if rel.downloads.Load() != 0 {
		t.Fatal("CheckUpdate downloaded the binary")
	}
}

// The update op answers {from,to} and only then the exit hook runs; a
// second check after an update does nothing; dev refuses.
func TestUpdaterOp(t *testing.T) {
	noSelfTest(t)
	old := updateExitDelay
	updateExitDelay = 50 * time.Millisecond
	defer func() { updateExitDelay = old }()

	rel := &updateRelay{version: "1.0.1", payload: []byte("new")}
	srv := rel.start(t)
	exe := fakeExe(t)
	var exited atomic.Int32
	done := make(chan struct{})
	u := &Updater{RelayURL: srv.URL, Current: "1.0.0", Exe: exe, OnUpdated: func(from, to string) {
		if from != "1.0.0" || to != "1.0.1" {
			t.Errorf("OnUpdated(%q, %q)", from, to)
		}
		exited.Add(1)
		close(done)
	}}
	d := NewDispatcher()
	d.Register(proto.OpUpdate, u.Handler)
	resp := d.Handle(context.Background(), proto.Request{ID: "1", Op: proto.OpUpdate})
	if !resp.OK {
		t.Fatalf("update failed: %s", resp.Error)
	}
	if exited.Load() != 0 {
		t.Fatal("exit hook ran before the response was returned")
	}
	var res proto.UpdateResult
	if err := json.Unmarshal(resp.Result, &res); err != nil || res.From != "1.0.0" || res.To != "1.0.1" {
		t.Fatalf("result %s, %v", resp.Result, err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("exit hook never ran")
	}
	// Already updated: the periodic check does not download again.
	if _, err := u.Check(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rel.downloads.Load() != 1 || exited.Load() != 1 {
		t.Fatalf("downloads %d, exits %d; want 1, 1", rel.downloads.Load(), exited.Load())
	}

	// Up to date: {from,to} equal, no exit.
	u2 := &Updater{RelayURL: srv.URL, Current: "1.0.1", Exe: fakeExe(t), OnUpdated: func(string, string) { t.Error("exit hook on no-op") }}
	r, err := u2.Handler(context.Background(), nil)
	if err != nil || r.(proto.UpdateResult) != (proto.UpdateResult{From: "1.0.1", To: "1.0.1"}) {
		t.Fatalf("up to date: %+v, %v", r, err)
	}

	// dev: refused with an explanation.
	u3 := &Updater{RelayURL: srv.URL, Current: "dev", Exe: fakeExe(t)}
	if _, err := u3.Handler(context.Background(), nil); err == nil {
		t.Fatal("dev build updated")
	}
}

// Concurrent checks are single-flight: one download.
func TestUpdaterSingleFlight(t *testing.T) {
	noSelfTest(t)
	rel := &updateRelay{version: "1.0.1", payload: []byte("new")}
	srv := rel.start(t)
	u := &Updater{RelayURL: srv.URL, Current: "1.0.0", Exe: fakeExe(t), OnUpdated: func(string, string) {}}
	errs := make(chan error, 8)
	for range 8 {
		go func() { _, err := u.Check(context.Background()); errs <- err }()
	}
	for range 8 {
		if err := <-errs; err != nil && !errors.Is(err, errUpdateBusy) {
			t.Error(err)
		}
	}
	if n := rel.downloads.Load(); n != 1 {
		t.Fatalf("downloads = %d, want 1", n)
	}
}
