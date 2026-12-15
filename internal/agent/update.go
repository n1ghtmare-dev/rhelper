package agent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Self-update. The release puts /dl/manifest.json (cmd/rh-manifest,
// internal/release) on the relay:
//
//	{"version":"1.2.3","files":{"windows-amd64":{"url":"/dl/rh-agent-windows-amd64.exe","sha256":"..."}, ...}}
//
// The agent fetches it over the same (TLS) relay connection it is paired
// with, downloads its "<goos>-<goarch>" build next to its own exe, checks the
// sha256 and swaps the file (replaceExe), then the process exits non-zero so
// the service manager restarts it on the new binary.

const (
	manifestPath     = "/dl/manifest.json"
	manifestMaxBytes = 1 << 20
	// downloadMaxBytes bounds the agent binary (a Go build is ~10-20 MB).
	downloadMaxBytes  = 256 << 20
	manifestTimeout   = 30 * time.Second
	downloadTimeout   = 10 * time.Minute
	selfTestTimeout   = 10 * time.Second
	UpdateCheckPeriod = 6 * time.Hour
)

// selfTest runs "<path> version" (hidden, ≤ selfTestTimeout) and requires
// it to print exactly want: a build that does not even start on this device
// (wrong arch, broken, blocked by an antivirus) or reports another version
// (it would update again at every start) never replaces the working one.
// A variable so tests with fake payloads can stub it.
var selfTest = func(ctx context.Context, path, want string) error {
	ctx, cancel := context.WithTimeout(ctx, selfTestTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	hideWindow(cmd)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return fmt.Errorf("self-test of the new binary: %q version did not finish within %s", path, selfTestTimeout)
	}
	if err != nil {
		return fmt.Errorf("self-test of the new binary: %q version: %w", path, err)
	}
	if got := strings.TrimSpace(string(out)); got != want {
		return fmt.Errorf("self-test of the new binary: it reports version %q, the manifest says %q", got, want)
	}
	return nil
}

// updateExitDelay is how long the Updater waits after a successful update
// before calling OnUpdated, so the update op's response reaches the relay
// first (a variable so tests can shorten it).
var updateExitDelay = 2 * time.Second

// Release is a newer agent build for this platform.
type Release struct {
	Version string // as in the manifest, e.g. "1.2.3"
	URL     string // absolute, on the relay
	SHA256  string // lower-case hex
}

type manifest struct {
	Version string                  `json:"version"`
	Files   map[string]manifestFile `json:"files"`
}

type manifestFile struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// platformKey is this build's key in manifest.files.
func platformKey() string { return runtime.GOOS + "-" + runtime.GOARCH }

// parseVersion parses MAJOR.MINOR.PATCH with an optional leading "v"
// (anything else, e.g. "dev" or "1.0.0-rc1", is not a release version).
func parseVersion(s string) (v [3]uint64, ok bool) {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		if p == "" || strings.TrimLeft(p, "0123456789") != "" {
			return v, false
		}
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

// compareVersions returns -1, 0 or 1 as a is older, equal or newer than b;
// ok is false if either is not a release version (e.g. "dev").
func compareVersions(a, b string) (int, bool) {
	va, ok1 := parseVersion(a)
	vb, ok2 := parseVersion(b)
	if !ok1 || !ok2 {
		return 0, false
	}
	for i := range va {
		switch {
		case va[i] < vb[i]:
			return -1, true
		case va[i] > vb[i]:
			return 1, true
		}
	}
	return 0, true
}

func parseManifest(data []byte) (*manifest, error) {
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("bad update manifest: %w", err)
	}
	if _, ok := parseVersion(m.Version); !ok {
		return nil, fmt.Errorf("bad update manifest: version %q is not MAJOR.MINOR.PATCH", m.Version)
	}
	return &m, nil
}

// release picks this platform's file and resolves its URL against the relay
// base URL. The binary must come from the relay itself (same scheme and
// host), like the manifest that vouches for it.
func (m *manifest) release(relayURL string) (*Release, error) {
	f, ok := m.Files[platformKey()]
	if !ok {
		return nil, fmt.Errorf("update manifest %s has no build for %s", m.Version, platformKey())
	}
	sha := strings.ToLower(strings.TrimSpace(f.SHA256))
	if b, err := hex.DecodeString(sha); err != nil || len(b) != sha256.Size {
		return nil, fmt.Errorf("update manifest: bad sha256 %q for %s", f.SHA256, platformKey())
	}
	if f.URL == "" {
		return nil, fmt.Errorf("update manifest: no url for %s", platformKey())
	}
	base, err := parseRelayURL(relayURL)
	if err != nil {
		return nil, err
	}
	ref, err := url.Parse(f.URL)
	if err != nil {
		return nil, fmt.Errorf("update manifest: bad url %q: %w", f.URL, err)
	}
	u := base.ResolveReference(ref)
	if u.Scheme != base.Scheme || !strings.EqualFold(u.Host, base.Host) {
		return nil, fmt.Errorf("update manifest: url %q is not on the relay %s", f.URL, base.Host)
	}
	return &Release{Version: m.Version, URL: u.String(), SHA256: sha}, nil
}

// CheckUpdate fetches the relay's update manifest and returns the release
// for this platform if it is newer than cur, or nil if there is nothing to
// do. A "dev" (or otherwise non-release) cur never updates.
func CheckUpdate(ctx context.Context, relayURL, cur string) (*Release, error) {
	if _, ok := parseVersion(cur); !ok {
		return nil, nil
	}
	base, err := parseRelayURL(relayURL)
	if err != nil {
		return nil, err
	}
	mu := base.JoinPath(manifestPath)
	mu.RawQuery, mu.Fragment = "", ""
	ctx, cancel := context.WithTimeout(ctx, manifestTimeout)
	defer cancel()
	body, err := httpGet(ctx, mu.String(), manifestMaxBytes)
	if err != nil {
		return nil, fmt.Errorf("update manifest: %w", err)
	}
	m, err := parseManifest(body)
	if err != nil {
		return nil, err
	}
	if c, _ := compareVersions(m.Version, cur); c <= 0 {
		return nil, nil
	}
	return m.release(relayURL)
}

func httpGet(ctx context.Context, u string, limit int64) ([]byte, error) {
	resp, err := doGet(ctx, u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s: larger than %d bytes", u, limit)
	}
	return b, nil
}

func doGet(ctx context.Context, u string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	// A redirect could leave the relay; the files are always served directly.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GET %s: %s", u, resp.Status)
	}
	return resp, nil
}

// ApplyUpdate downloads rel into a new file next to exe (same directory, so
// the swap is a rename), checks its sha256, runs it once ("version", see
// selfTest) and puts it in place of exe (see replaceExe). On any error the
// temporary file is removed and exe is left as it was.
func ApplyUpdate(ctx context.Context, rel *Release, exe string) (err error) {
	ctx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	fi, err := os.Stat(exe)
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	var rnd [8]byte
	rand.Read(rnd[:])
	tmp := filepath.Join(filepath.Dir(exe), "."+filepath.Base(exe)+".new-"+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fi.Mode().Perm()|0o700)
	if err != nil {
		return fmt.Errorf("update: create temp file: %w", err)
	}
	defer func() {
		if f != nil {
			f.Close()
		}
		if err != nil {
			os.Remove(tmp)
		}
	}()

	resp, err := doGet(ctx, rel.URL)
	if err != nil {
		return fmt.Errorf("update: download: %w", err)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, downloadMaxBytes+1))
	resp.Body.Close()
	if err != nil {
		return fmt.Errorf("update: download: %w", err)
	}
	if n > downloadMaxBytes {
		return fmt.Errorf("update: download larger than %d bytes", downloadMaxBytes)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != rel.SHA256 {
		return fmt.Errorf("update: sha256 mismatch for %s: got %s, manifest says %s", rel.URL, got, rel.SHA256)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("update: %w", err)
	}
	err = f.Close()
	f = nil
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}
	// O_CREATE's mode is filtered by the umask; keep the old exe's mode.
	if err = os.Chmod(tmp, fi.Mode().Perm()); err != nil {
		return fmt.Errorf("update: %w", err)
	}
	if err = selfTest(ctx, tmp, rel.Version); err != nil {
		return fmt.Errorf("update to %s refused: %w", rel.Version, err)
	}
	if err = replaceExe(exe, tmp); err != nil {
		return fmt.Errorf("update: replace %s: %w", exe, err)
	}
	return nil
}

// Update is CheckUpdate followed by ApplyUpdate: it returns the release
// installed over exe, or nil if cur is up to date (or "dev").
func Update(ctx context.Context, relayURL, cur, exe string) (*Release, error) {
	rel, err := CheckUpdate(ctx, relayURL, cur)
	if err != nil || rel == nil {
		return nil, err
	}
	if err := ApplyUpdate(ctx, rel, exe); err != nil {
		return nil, err
	}
	return rel, nil
}

// oldSuffix marks the previous image kept by replaceExe on Windows
// ("rh-agent.exe.old", or "rh-agent.exe.old-<n>" if that one was still busy).
const oldSuffix = ".old"

// CleanupOld removes the previous images left next to exe by an update
// (exe.old*). A file still in use (the old desktop helper may not have
// exited yet) is retried every retry, up to tries attempts in total. Run it
// at startup, in a goroutine.
func CleanupOld(ctx context.Context, exe string, retry time.Duration, tries int) {
	for i := 0; i < tries; i++ {
		left := 0
		olds, _ := filepath.Glob(globEscape(exe) + oldSuffix + "*")
		for _, p := range olds {
			if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
				left++
				if i == tries-1 {
					slog.Warn("cannot remove the previous agent binary", "path", p, "err", err)
				}
			} else if err == nil {
				slog.Info("removed the previous agent binary", "path", p)
			}
		}
		if left == 0 {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// globEscape escapes the pattern metacharacters of filepath.Match in p.
func globEscape(p string) string {
	r := strings.NewReplacer("[", "[[]", "*", "[*]", "?", "[?]")
	if runtime.GOOS != "windows" {
		r = strings.NewReplacer("\\", "\\\\", "[", "\\[", "*", "\\*", "?", "\\?")
	}
	return r.Replace(p)
}

// errUpdateBusy: Check found another update check running.
var errUpdateBusy = errors.New("an update check is already running")

// Updater runs the self-update for a running agent: Check at every connect
// and every UpdateCheckPeriod (Loop), and the update op (Handler). Checks
// never overlap. After a successful update it calls OnUpdated (after
// updateExitDelay, so the op's response gets out) — the caller makes the
// process exit non-zero there so the service manager starts the new binary.
type Updater struct {
	RelayURL  string
	Current   string // version.Version
	Exe       string // path of the running binary
	OnUpdated func(from, to string)
	// Busy, if set, reports calls in flight: the automatic checks (Loop,
	// CheckLogged) wait until it is false, so an update restart never cuts
	// a running command. The update op itself does not wait.
	Busy func() bool

	mu      sync.Mutex // held during a check/update
	updated string     // version installed; the process is about to exit
	waiting atomic.Bool
}

// idleRetry is how often a deferred automatic check looks for the calls in
// flight to end (a variable so tests can shorten it).
var idleRetry = 30 * time.Second

// Check updates the binary if the relay has a newer version and returns
// the version installed ("" if none). If another check is running it
// returns errUpdateBusy at once.
func (u *Updater) Check(ctx context.Context) (string, error) {
	if !u.mu.TryLock() {
		return "", errUpdateBusy
	}
	defer u.mu.Unlock()
	return u.checkLocked(ctx)
}

func (u *Updater) checkLocked(ctx context.Context) (string, error) {
	if u.updated != "" {
		return u.updated, nil
	}
	rel, err := Update(ctx, u.RelayURL, u.Current, u.Exe)
	if err != nil || rel == nil {
		return "", err
	}
	u.updated = rel.Version
	slog.Info("agent updated, restarting", "from", u.Current, "to", rel.Version, "exe", u.Exe)
	if u.OnUpdated != nil {
		from, to := u.Current, rel.Version
		time.AfterFunc(updateExitDelay, func() { u.OnUpdated(from, to) })
	}
	return rel.Version, nil
}

// Handler is the proto.OpUpdate handler: update now (waiting for a check
// already running) and answer {from, to}; to == from if up to date.
func (u *Updater) Handler(ctx context.Context, _ json.RawMessage) (any, error) {
	if _, ok := parseVersion(u.Current); !ok {
		return nil, fmt.Errorf("this agent is a %q build: self-update is disabled", u.Current)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	to, err := u.checkLocked(ctx)
	if err != nil {
		return nil, err
	}
	if to == "" {
		to = u.Current
	}
	return proto.UpdateResult{From: u.Current, To: to}, nil
}

// Loop runs Check every UpdateCheckPeriod until ctx is done (the check at
// connect is the caller's: CheckLogged from Options.OnOnline). Errors are
// logged.
func (u *Updater) Loop(ctx context.Context) {
	t := time.NewTicker(UpdateCheckPeriod)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			u.CheckLogged(ctx)
		}
	}
}

// CheckLogged is Check with the error logged, for the periodic and
// on-connect checks: it first waits until no call is in flight (Busy).
// Only one such wait runs at a time; a second CheckLogged meanwhile returns.
func (u *Updater) CheckLogged(ctx context.Context) {
	if u.Busy != nil && u.Busy() {
		if !u.waiting.CompareAndSwap(false, true) {
			return // already deferred
		}
		slog.Info("update check deferred: calls in flight")
		for u.Busy() {
			select {
			case <-ctx.Done():
				u.waiting.Store(false)
				return
			case <-time.After(idleRetry):
			}
		}
		u.waiting.Store(false)
	}
	if _, err := u.Check(ctx); err != nil && !errors.Is(err, errUpdateBusy) && ctx.Err() == nil {
		slog.Warn("update check failed", "err", err)
	}
}
