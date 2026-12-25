package relay

import (
	"crypto/rand"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	pairCodeTTL      = 10 * time.Minute // code lifetime
	pairClaimedTTL   = 10 * time.Minute // uncollected claim result kept for the agent to fetch
	pairCollectedTTL = time.Minute      // collected result still answers "claimed" (no secret) this long
	pairExpiredTTL   = 10 * time.Minute // expired entries still answer "expired" this long
	pairMaxLive      = 100              // live (unclaimed, unexpired) pairings at once
	pairStartWindow  = time.Minute      // rate-limit window for pair/start
	pairMaxStarts    = 30               // pair/start calls allowed per window
	codeGenAttempts  = 20               // attempts to find a free code before giving up
	claimWindow      = time.Minute      // rate-limit window for failed claims
	claimMaxFails    = 10               // failed claims allowed per window
	maxNameLen       = 64

	// With open registration one stranger must be able neither to guess the
	// code on somebody else's screen nor to use up the shared limits above.
	accountClaims      = 8 // claims per account in accountClaimWindow, < claimMaxFails
	accountClaimWindow = 10 * time.Minute
	accountClaimsDaily = 40
	ipPairStarts       = 20 // pair/start calls per address in pairCodeTTL
)

// pairing is one pairing attempt started by an agent.
type pairing struct {
	id          string
	code        string
	expires     time.Time // code expiry
	claimed     bool
	claimedAt   time.Time
	deviceID    string
	secret      string // cleared after first delivery
	collectedAt time.Time
}

// pairs holds pairings in memory, plus the logs for rate limiting.
// Size is bounded: at most pairMaxLive live pairings, and at most
// pairMaxStarts new ones per minute, each kept ≤ ~20 minutes.
type pairs struct {
	mu     sync.Mutex
	byID   map[string]*pairing
	live   map[string]*pairing // code → unclaimed, unexpired pairing
	starts []time.Time
	fails  []time.Time
}

func newPairs() *pairs {
	return &pairs{byID: map[string]*pairing{}, live: map[string]*pairing{}}
}

// within keeps only timestamps newer than window.
func within(ts []time.Time, now time.Time, window time.Duration) []time.Time {
	keep := ts[:0]
	for _, t := range ts {
		if now.Sub(t) < window {
			keep = append(keep, t)
		}
	}
	return keep
}

// gc drops pairings that are no longer useful and expired codes. Caller holds p.mu.
func (p *pairs) gc(now time.Time) {
	for code, pr := range p.live {
		if !now.Before(pr.expires) {
			delete(p.live, code)
		}
	}
	for id, pr := range p.byID {
		var end time.Time
		switch {
		case !pr.claimed:
			end = pr.expires.Add(pairExpiredTTL)
		case pr.secret == "":
			end = pr.collectedAt.Add(pairCollectedTTL)
		default:
			end = pr.claimedAt.Add(pairClaimedTTL)
		}
		if now.After(end) {
			delete(p.byID, id)
		}
	}
	p.starts = within(p.starts, now, pairStartWindow)
	p.fails = within(p.fails, now, claimWindow)
}

func randomCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic("relay: crypto/rand: " + err.Error())
	}
	return fmt.Sprintf("%06d", n.Int64())
}

// normalizeCode accepts digits with optional '-' and spaces ("482-913",
// "482 913") and returns the bare digits; anything else yields "".
func normalizeCode(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-' || r == ' ':
		default:
			return ""
		}
	}
	return b.String()
}

// validName trims and validates a device name.
func validName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("name is required")
	}
	if utf8.RuneCountInString(name) > maxNameLen {
		return "", fmt.Errorf("name longer than %d characters", maxNameLen)
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", errors.New("name contains control characters")
		}
	}
	return name, nil
}

// POST /api/pair/start (no auth) → {pair_id, code}
func (s *Server) handlePairStart(w http.ResponseWriter, r *http.Request) {
	if s.accounts != nil && !s.allow("pair:"+clientIP(r), ipPairStarts, pairCodeTTL) {
		writeError(w, http.StatusTooManyRequests, "too many pairing requests, retry later")
		return
	}
	now := s.now()
	p := s.pairs
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gc(now)
	if len(p.starts) >= pairMaxStarts {
		writeError(w, http.StatusTooManyRequests, "too many pairing requests, retry in a minute")
		return
	}
	if len(p.live) >= pairMaxLive {
		writeError(w, http.StatusTooManyRequests, "too many pending pairings, retry later")
		return
	}
	p.starts = append(p.starts, now)
	code := ""
	for i := 0; i < codeGenAttempts; i++ {
		if c := randomCode(); p.live[c] == nil {
			code = c
			break
		}
	}
	if code == "" {
		writeError(w, http.StatusServiceUnavailable, "no free pairing code, retry later")
		return
	}
	pr := &pairing{id: randomHex(16), code: code, expires: now.Add(pairCodeTTL)}
	p.byID[pr.id] = pr
	p.live[code] = pr
	writeJSON(w, http.StatusOK, map[string]string{"pair_id": pr.id, "code": pr.code})
}

// GET /api/pair/{pair_id} (no auth; pair_id is the capability) →
// {status, device_id?, secret?}. The secret is returned only once.
func (s *Server) handlePairGet(w http.ResponseWriter, r *http.Request) {
	now := s.now()
	p := s.pairs
	p.mu.Lock()
	p.gc(now)
	pr, ok := p.byID[r.PathValue("pair_id")]
	if !ok {
		p.mu.Unlock()
		writeError(w, http.StatusNotFound, "unknown pairing")
		return
	}
	resp := map[string]string{}
	switch {
	case pr.claimed:
		resp["status"] = "claimed"
		resp["device_id"] = pr.deviceID
		if pr.secret != "" {
			resp["secret"] = pr.secret
			pr.secret = ""
			pr.collectedAt = now
		}
	case now.Before(pr.expires):
		resp["status"] = "waiting"
	default:
		resp["status"] = "expired"
	}
	p.mu.Unlock()
	writeJSON(w, http.StatusOK, resp)
}

// POST /api/pair/claim (controller) {code, name} → {device_id, name}
func (s *Server) handlePairClaim(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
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
	if owner := actor(r).Owner; owner != "" &&
		(!s.allow("claim:"+owner, accountClaims, accountClaimWindow) || !s.allow("claims:"+owner, accountClaimsDaily, 24*time.Hour)) {
		writeError(w, http.StatusTooManyRequests, "too many claims, retry later")
		return
	}

	now := s.now()
	p := s.pairs
	p.mu.Lock()
	defer p.mu.Unlock()
	p.gc(now)
	if len(p.fails) >= claimMaxFails {
		writeError(w, http.StatusTooManyRequests, "too many failed claims, retry in a minute")
		return
	}
	pr := p.live[normalizeCode(req.Code)] // gc above dropped expired codes
	if pr == nil {
		p.fails = append(p.fails, now)
		writeError(w, http.StatusNotFound, "unknown or expired code")
		return
	}

	secret := randomToken(32)
	dev := Device{Owner: actor(r).Owner, ID: randomHex(8), Name: name, SecretHash: HashSecret(secret), Created: now}
	for {
		err = s.store.Add(dev)
		if !errors.Is(err, ErrIDTaken) {
			break
		}
		dev.ID = randomHex(8)
	}
	switch {
	case errors.Is(err, ErrNameTaken):
		writeError(w, http.StatusConflict, "device name already taken")
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "store: "+err.Error())
		return
	}
	s.audit(dev.Owner, "device.added", dev.ID)
	delete(p.live, pr.code)
	pr.claimed = true
	pr.claimedAt = now
	pr.deviceID = dev.ID
	pr.secret = secret
	writeJSON(w, http.StatusOK, map[string]string{"device_id": dev.ID, "name": dev.Name})
}
