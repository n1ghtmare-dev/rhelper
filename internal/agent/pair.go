package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrPairExpired: the code was not claimed in time; start pairing again.
var ErrPairExpired = errors.New("код привязки истёк, запустите привязку заново")

// pairPollInterval is how often Pair asks the relay whether the code was claimed.
var pairPollInterval = 2 * time.Second

// pairGiveUp bounds polling when the relay is unreachable (code TTL is 10 min).
const pairGiveUp = 11 * time.Minute

var httpClient = &http.Client{Timeout: 30 * time.Second}

// Pair starts pairing at relayURL, calls show with the code formatted as
// "482-913" and polls until the code is claimed (returns the new Config) or
// expires (ErrPairExpired). Transient relay errors while polling are retried.
func Pair(ctx context.Context, relayURL string, show func(code string)) (Config, error) {
	base := strings.TrimRight(relayURL, "/")
	if _, err := parseRelayURL(base); err != nil {
		return Config{}, err
	}
	var start struct {
		PairID string `json:"pair_id"`
		Code   string `json:"code"`
	}
	if err := pairRequest(ctx, http.MethodPost, base+"/api/pair/start", &start); err != nil {
		return Config{}, fmt.Errorf("pair start: %w", err)
	}
	if start.PairID == "" || len(start.Code) != 6 {
		return Config{}, errors.New("pair start: bad reply from relay")
	}
	show(start.Code[:3] + "-" + start.Code[3:])

	deadline := time.Now().Add(pairGiveUp)
	t := time.NewTicker(pairPollInterval)
	defer t.Stop()
	var lastErr error
	for {
		select {
		case <-ctx.Done():
			return Config{}, ctx.Err()
		case <-t.C:
		}
		if time.Now().After(deadline) {
			if lastErr != nil {
				return Config{}, fmt.Errorf("pair: relay unreachable: %w", lastErr)
			}
			return Config{}, ErrPairExpired
		}
		var st struct {
			Status   string `json:"status"`
			DeviceID string `json:"device_id"`
			Secret   string `json:"secret"`
		}
		err := pairRequest(ctx, http.MethodGet, base+"/api/pair/"+url.PathEscape(start.PairID), &st)
		var he *httpError
		switch {
		case errors.As(err, &he) && he.status == http.StatusNotFound:
			return Config{}, ErrPairExpired // relay forgot the pairing (restart or GC)
		case err != nil:
			if ctx.Err() != nil {
				return Config{}, ctx.Err()
			}
			lastErr = err
			continue
		}
		switch st.Status {
		case "waiting":
		case "expired":
			return Config{}, ErrPairExpired
		case "claimed":
			if st.DeviceID == "" || st.Secret == "" {
				return Config{}, errors.New("pair: relay did not return the device secret (already collected)")
			}
			return Config{RelayURL: base, DeviceID: st.DeviceID, Secret: st.Secret}, nil
		default:
			return Config{}, fmt.Errorf("pair: unexpected status %q", st.Status)
		}
	}
}

type httpError struct {
	status int
	body   string
}

func (e *httpError) Error() string { return fmt.Sprintf("HTTP %d: %s", e.status, e.body) }

func pairRequest(ctx context.Context, method, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return err
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return &httpError{status: resp.StatusCode, body: strings.TrimSpace(string(b))}
	}
	if err := json.Unmarshal(b, out); err != nil {
		return fmt.Errorf("decode reply: %w", err)
	}
	return nil
}
