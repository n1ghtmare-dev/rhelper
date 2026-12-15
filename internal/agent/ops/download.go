package ops

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// downloadClient allows big files over slow links; the call's ctx (relay
// disconnect) still aborts earlier.
var downloadClient = &http.Client{Timeout: 30 * time.Minute}

func download(ctx context.Context, raw json.RawMessage) (any, error) {
	var a proto.DownloadArgs
	if err := decodeArgs(raw, &a); err != nil {
		return nil, err
	}
	if a.Path == "" {
		return nil, errors.New("path is required")
	}
	u, err := url.Parse(a.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("bad url %q: need http(s)", a.URL)
	}
	dir := filepath.Dir(a.Path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("download: HTTP %s", resp.Status)
	}

	// Stream into a temp file next to the target so the final rename is
	// atomic and a failed download never leaves a half-written target.
	tmp, err := os.CreateTemp(dir, ".rh-download-*")
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	if err != nil {
		return nil, fmt.Errorf("download: %w", err)
	}
	// CreateTemp makes 0600 files; the result should look like any written file.
	if err := tmp.Chmod(0o644); err != nil {
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp.Name(), a.Path); err != nil {
		return nil, err
	}
	ok = true
	return proto.DownloadResult{Size: n, SHA256: hex.EncodeToString(h.Sum(nil))}, nil
}
