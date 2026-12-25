package relay

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strings"
)

// HashSecret returns the lowercase hex SHA-256 of a secret or token.
func HashSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// randomToken returns n random bytes encoded as unpadded base64url.
func randomToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("relay: crypto/rand: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// randomHex returns n random bytes as hex.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("relay: crypto/rand: " + err.Error())
	}
	return hex.EncodeToString(b)
}

// NewToken creates a controller token (32 random bytes, base64url) and the
// hash to put into relay.json's controller_token_hashes.
func NewToken() (token, hash string) {
	token = randomToken(32)
	return token, HashSecret(token)
}

// controllerOK reports whether the request carries a valid controller token.
// All configured hashes are compared in constant time.
func (s *Server) controllerOK(r *http.Request) bool {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := []byte(HashSecret(strings.TrimSpace(h[len(prefix):])))
	ok := 0
	for _, want := range s.tokenHashes {
		ok |= subtle.ConstantTimeCompare(got, []byte(want))
	}
	return ok == 1
}

// requireController wraps a handler with controller authentication.
func (s *Server) requireController(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.accounts != nil {
			s.authorize(h, w, r)
			return
		}
		if !s.controllerOK(r) {
			w.Header().Set("WWW-Authenticate", `Bearer realm="rhelper"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		h(w, r)
	}
}
