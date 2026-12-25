package relay

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// telegramInitMaxAge rejects stale Mini App sign-ins.
const telegramInitMaxAge = 24 * time.Hour

func hmacSHA256(key, msg []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(msg)
	return m.Sum(nil)
}

// verifyTelegram validates a Telegram Mini App initData string (per
// core.telegram.org/bots/webapps#validating-data-received-via-the-mini-app)
// and returns the authenticated Telegram user id.
func (s *Server) verifyTelegram(initData string) (int64, bool) {
	if s.cfg.TelegramBotToken == "" || initData == "" {
		return 0, false
	}
	vals, err := url.ParseQuery(initData)
	if err != nil {
		return 0, false
	}
	hash := strings.ToLower(vals.Get("hash"))
	if hash == "" {
		return 0, false
	}
	keys := make([]string, 0, len(vals))
	for k := range vals {
		if k != "hash" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(vals.Get(k))
	}
	secret := hmacSHA256([]byte("WebAppData"), []byte(s.cfg.TelegramBotToken))
	want := hex.EncodeToString(hmacSHA256(secret, []byte(b.String())))
	if subtle.ConstantTimeCompare([]byte(want), []byte(hash)) != 1 {
		return 0, false
	}
	sec, err := strconv.ParseInt(vals.Get("auth_date"), 10, 64)
	age := s.now().Sub(time.Unix(sec, 0))
	if err != nil || age < -time.Minute || age > telegramInitMaxAge {
		return 0, false
	}
	var u struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(vals.Get("user")), &u); err != nil || u.ID == 0 {
		return 0, false
	}
	return u.ID, true
}

// requireTelegram authenticates a Mini App request: initData (header
// X-Telegram-Init-Data) signed by the bot token, from the configured owner.
func (s *Server) requireTelegram(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.cfg.TelegramBotToken == "" {
			writeError(w, http.StatusServiceUnavailable, "telegram mini app not configured")
			return
		}
		id, ok := s.verifyTelegram(r.Header.Get("X-Telegram-Init-Data"))
		if !ok || (s.cfg.TelegramOwnerID == 0 || id != s.cfg.TelegramOwnerID) {
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		h(w, as(r, principal{Source: "Telegram Mini App"}))
	}
}
