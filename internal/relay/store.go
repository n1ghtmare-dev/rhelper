package relay

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/n1ghtmare-dev/rhelper/internal/proto"
)

// Store errors.
var (
	ErrNotFound  = errors.New("device not found")
	ErrNameTaken = errors.New("device name already taken")
	ErrIDTaken   = errors.New("device id already taken")
)

// Device is a paired device. Only the SHA-256 of its secret is kept.
type Device struct {
	Owner      string    `json:"owner,omitempty"`
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	SecretHash string    `json:"secret_hash"`
	OS         string    `json:"os,omitempty"`
	Arch       string    `json:"arch,omitempty"`
	Hostname   string    `json:"hostname,omitempty"`
	Version    string    `json:"version,omitempty"`
	Created    time.Time `json:"created"`
	LastSeen   time.Time `json:"last_seen"`
	Paused     bool      `json:"paused,omitempty"`
}

// Store is the device registry persisted as a JSON file (devices.json).
// Every mutation is written atomically (temp file + rename).
type Store struct {
	path string
	now  func() time.Time

	mu      sync.Mutex
	devices []Device
}

// Load opens the store at path. A missing file means an empty store.
func Load(path string) (*Store, error) {
	s := &Store{path: path, now: time.Now}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if len(strings.TrimSpace(string(b))) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(b, &s.devices); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return s, nil
}

// save writes the devices atomically. Caller holds s.mu.
func (s *Store) save() error {
	b, err := json.MarshalIndent(s.devices, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".devices-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr == nil {
		werr = cerr
	}
	if werr == nil {
		werr = os.Chmod(tmp, 0o600)
	}
	if werr == nil {
		werr = os.Rename(tmp, s.path)
	}
	if werr != nil {
		os.Remove(tmp)
		return werr
	}
	return nil
}

func (s *Store) indexByID(id string) int {
	for i := range s.devices {
		if s.devices[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *Store) indexByName(name, owner string) int {
	for i := range s.devices {
		if s.devices[i].Owner == owner && strings.EqualFold(s.devices[i].Name, name) {
			return i
		}
	}
	return -1
}

// mutate applies fn to the device with id and persists; rolls back on save failure.
func (s *Store) mutate(id string, fn func(d *Device) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexByID(id)
	if i < 0 {
		return ErrNotFound
	}
	old := s.devices[i]
	if err := fn(&s.devices[i]); err != nil {
		s.devices[i] = old
		return err
	}
	if err := s.save(); err != nil {
		s.devices[i] = old
		return err
	}
	return nil
}

// Add registers a new device. ID and name (case-insensitive) must be unique.
func (s *Store) Add(d Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.indexByID(d.ID) >= 0 {
		return ErrIDTaken
	}
	if s.indexByName(d.Name, d.Owner) >= 0 {
		return ErrNameTaken
	}
	if d.Created.IsZero() {
		d.Created = s.now()
	}
	s.devices = append(s.devices, d)
	if err := s.save(); err != nil {
		s.devices = s.devices[:len(s.devices)-1]
		return err
	}
	return nil
}

// ByID returns a copy of the device with id.
func (s *Store) ByID(id string) (*Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.indexByID(id); i >= 0 {
		d := s.devices[i]
		return &d, true
	}
	return nil, false
}

// ByName returns a copy of the device with name (case-insensitive).
func (s *Store) ByName(name string) (*Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := s.indexByName(name, ""); i >= 0 {
		d := s.devices[i]
		return &d, true
	}
	return nil, false
}

// BySecret finds the device whose secret hashes to its SecretHash.
// Comparison is constant-time and scans all devices.
func (s *Store) BySecret(secret string) (*Device, bool) {
	if secret == "" {
		return nil, false
	}
	h := []byte(HashSecret(secret))
	s.mu.Lock()
	defer s.mu.Unlock()
	found := -1
	for i := range s.devices {
		if subtle.ConstantTimeCompare(h, []byte(s.devices[i].SecretHash)) == 1 {
			found = i
		}
	}
	if found < 0 {
		return nil, false
	}
	d := s.devices[found]
	return &d, true
}

// Rename sets a new name; it must be unique (case-insensitive) among other devices.
func (s *Store) Rename(id, name string) error {
	return s.mutate(id, func(d *Device) error {
		if j := s.indexByName(name, d.Owner); j >= 0 && s.devices[j].ID != id {
			return ErrNameTaken
		}
		d.Name = name
		return nil
	})
}

// Remove deletes the device with id.
func (s *Store) Remove(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.indexByID(id)
	if i < 0 {
		return ErrNotFound
	}
	old := s.devices
	next := make([]Device, 0, len(old)-1)
	next = append(next, old[:i]...)
	next = append(next, old[i+1:]...)
	s.devices = next
	if err := s.save(); err != nil {
		s.devices = old
		return err
	}
	return nil
}

// SetPaused records the device's paused flag.
func (s *Store) SetPaused(id string, paused bool) error {
	return s.mutate(id, func(d *Device) error {
		d.Paused = paused
		return nil
	})
}

// Touch updates the device's reported info from its Hello and sets LastSeen.
func (s *Store) Touch(id string, hello proto.Hello) error {
	return s.mutate(id, func(d *Device) error {
		d.OS = hello.OS
		d.Arch = hello.Arch
		d.Hostname = hello.Hostname
		d.Version = hello.Version
		d.LastSeen = s.now()
		return nil
	})
}

// List returns copies of all devices sorted by name.
func (s *Store) List() []Device {
	s.mu.Lock()
	out := make([]Device, len(s.devices))
	copy(out, s.devices)
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name)
	})
	return out
}
