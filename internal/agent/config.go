// Package agent is rh-agent: it pairs the device with the relay, keeps a
// WebSocket connection to it and runs the requested operations.
package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Config is the agent configuration (config.json). It holds the device secret,
// so the file is readable only by SYSTEM/Administrators (Windows) or root (0600).
type Config struct {
	RelayURL string `json:"relay_url"`
	DeviceID string `json:"device_id"`
	Secret   string `json:"secret"`
	Paused   bool   `json:"paused"`
	// PausedUntil is the deadline of a saved pause («на 1 час»); zero with
	// Paused means no deadline. See State.
	PausedUntil time.Time `json:"paused_until,omitzero"`
}

// ConfigPath returns the system-wide config location for this OS.
func ConfigPath() string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("ProgramData")
		if base == "" {
			base = `C:\ProgramData`
		}
		return filepath.Join(base, "RHelper", "config.json")
	case "darwin":
		return "/Library/Application Support/RHelper/config.json"
	default:
		return "/etc/rhelper/config.json"
	}
}

// LoadConfig reads and validates the config at path.
func LoadConfig(path string) (Config, error) {
	var cfg Config
	b, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if cfg.RelayURL == "" || cfg.DeviceID == "" || cfg.Secret == "" {
		return cfg, fmt.Errorf("%s: relay_url, device_id and secret are required", path)
	}
	return cfg, nil
}

// SaveConfig writes cfg atomically (temp file + rename), creating the parent
// directory. The temp file is created already private (Windows: protected
// DACL set at CreateFile time; Unix: 0600), so the secret is never readable by
// others, not even through a handle opened while it is being written. The
// default config directory (filepath.Dir(ConfigPath())) is hardened too, see
// secureConfigDir.
func SaveConfig(path string, cfg Config) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	dir, err := prepareConfigDir(path)
	if err != nil {
		return err
	}
	tmp, err := createPrivateTemp(dir)
	if err != nil {
		return err
	}
	name := tmp.Name()
	_, werr := tmp.Write(append(b, '\n'))
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Rename(name, path)
	}
	if werr != nil {
		os.Remove(name)
		return errors.Join(errors.New("save config"), werr)
	}
	return nil
}

// CheckConfigWritable verifies that SaveConfig(path, ...) can succeed
// (directory created and hardened, private file created and removed). Call it
// before Pair: the device secret is handed out only once.
func CheckConfigWritable(path string) error {
	dir, err := prepareConfigDir(path)
	if err != nil {
		return err
	}
	f, err := createPrivateTemp(dir)
	if err != nil {
		return fmt.Errorf("config dir %s is not writable: %w", dir, err)
	}
	name := f.Name()
	f.Close()
	return os.Remove(name)
}

// prepareConfigDir creates the parent directory of path and, if it is the
// default config directory, hardens it.
func prepareConfigDir(path string) (string, error) {
	dir := filepath.Dir(path)
	if sameDir(dir, filepath.Dir(ConfigPath())) {
		// The parent (C:\ProgramData, /etc, ...) normally exists already.
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return "", err
		}
		// secureConfigDir creates the directory itself, already protected.
		if err := secureConfigDir(dir); err != nil {
			return "", fmt.Errorf("secure %s: %w", dir, err)
		}
		return dir, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

// IsDefaultConfigDir reports whether the config at path lives in the default
// config directory (the one SaveConfig hardens).
func IsDefaultConfigDir(path string) bool {
	return sameDir(filepath.Dir(path), filepath.Dir(ConfigPath()))
}

func sameDir(a, b string) bool {
	a, errA := filepath.Abs(a)
	b, errB := filepath.Abs(b)
	if errA != nil || errB != nil {
		return false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}
