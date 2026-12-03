// Package store keeps the core's state (settings and installed apps) in one
// JSON file. The file holds secrets, so it is written with mode 0600.
//
// A JSON file instead of SQLite keeps the binary free of cgo and external
// modules; the state is small (a handful of apps).
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Settings are the device-wide options.
type Settings struct {
	// Email for Let's Encrypt.
	Email string `json:"email,omitempty"`
	// Staging uses Let's Encrypt test certificates.
	Staging bool `json:"staging,omitempty"`
	// LocalCerts uses Caddy's internal CA (LAN or localhost testing).
	LocalCerts bool `json:"localCerts,omitempty"`
	// HTTPPort and HTTPSPort are the host ports Caddy is published on.
	HTTPPort  int `json:"httpPort,omitempty"`
	HTTPSPort int `json:"httpsPort,omitempty"`
	// CloudflareToken is an API token with Zone.DNS edit rights. When set,
	// the core creates and updates A/AAAA records for every app host.
	CloudflareToken string `json:"cloudflareToken,omitempty"`
	// TunnelToken, when set, runs cloudflared so apps are reachable without
	// open ports (CGNAT, DS-Lite). Hostnames are configured in Cloudflare.
	TunnelToken string `json:"tunnelToken,omitempty"`
	// AutoBackup backs up every app once a day at BackupHour (local time)
	// and keeps the newest BackupKeep backups per app.
	AutoBackup bool `json:"autoBackup,omitempty"`
	BackupHour int  `json:"backupHour,omitempty"`
	BackupKeep int  `json:"backupKeep,omitempty"`
	// UPnPForward lets the core forward 80/443 in the router via UPnP and
	// renew the mapping periodically.
	UPnPForward bool `json:"upnpForward,omitempty"`
}

// WithDefaults fills unset ports.
func (s Settings) WithDefaults() Settings {
	if s.HTTPPort == 0 {
		s.HTTPPort = 80
	}
	if s.HTTPSPort == 0 {
		s.HTTPSPort = 443
	}
	if s.BackupKeep <= 0 {
		s.BackupKeep = 7
	}
	return s
}

// App is one installed app.
type App struct {
	ID          string            `json:"id"`
	Template    string            `json:"template"`
	Host        string            `json:"host"`
	WWWRedirect bool              `json:"wwwRedirect,omitempty"`
	Secrets     map[string]string `json:"secrets,omitempty"`
	Params      map[string]string `json:"params,omitempty"`
	CreatedAt   time.Time         `json:"createdAt"`
	LastBackup  time.Time         `json:"lastBackup,omitzero"`
	UpdatedAt   time.Time         `json:"updatedAt,omitzero"`
}

// State is everything the store persists.
type State struct {
	Settings Settings `json:"settings"`
	Apps     []App    `json:"apps"`
}

// FindApp returns the index of the app with id, or -1.
func (s *State) FindApp(id string) int {
	for i, a := range s.Apps {
		if a.ID == id {
			return i
		}
	}
	return -1
}

// Store guards the state file.
type Store struct {
	mu    sync.Mutex
	path  string
	state State
}

// Open loads path, or starts empty when it does not exist.
func Open(path string) (*Store, error) {
	s := &Store{path: path}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, &s.state); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// Get returns a deep copy of the state.
func (s *Store) Get() State {
	s.mu.Lock()
	defer s.mu.Unlock()
	return clone(s.state)
}

// Update applies fn to a copy of the state and saves it when fn succeeds.
func (s *Store) Update(fn func(*State) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := clone(s.state)
	if err := fn(&next); err != nil {
		return err
	}
	if err := write(s.path, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func clone(st State) State {
	b, _ := json.Marshal(st)
	var out State
	_ = json.Unmarshal(b, &out)
	return out
}

func write(path string, st State) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
