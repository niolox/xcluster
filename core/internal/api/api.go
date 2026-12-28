// Package api is the core's local REST API, used by the web UI and later by
// the desktop and Android shells.
//
// It listens on 127.0.0.1 by default. Every state-changing request must carry
// the header "X-Metaflare-Request: 1": browsers cannot send custom headers
// cross-site without a CORS preflight, which this API never grants, so other
// web pages cannot drive it. Host headers are checked against loopback names
// to block DNS rebinding.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/niolox/xcluster/core/internal/catalog"
	"github.com/niolox/xcluster/core/internal/manager"
	"github.com/niolox/xcluster/core/internal/store"
)

// RequestHeader must be present on POST, PUT and DELETE requests.
const RequestHeader = "X-Metaflare-Request"

// Server serves the API and the UI.
type Server struct {
	M  *manager.Manager
	UI http.Handler
	// AllowAnyHost disables the loopback Host check (when listening on a LAN
	// address on purpose).
	AllowAnyHost bool
}

// Handler returns the HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", s.health)
	mux.HandleFunc("GET /api/catalog", s.catalog)
	mux.HandleFunc("GET /api/apps", s.listApps)
	mux.HandleFunc("POST /api/apps", s.install)
	mux.HandleFunc("DELETE /api/apps/{id}", s.remove)
	mux.HandleFunc("POST /api/apps/{id}/backup", s.backup)
	mux.HandleFunc("POST /api/apps/{id}/update", s.update)
	mux.HandleFunc("GET /api/apps/{id}/credentials", s.credentials)
	mux.HandleFunc("GET /api/doctor", s.doctor)
	mux.HandleFunc("GET /api/reachability", s.reachability)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("PUT /api/settings", s.putSettings)
	mux.HandleFunc("POST /api/dns/sync", s.syncDNS)
	mux.HandleFunc("POST /api/proxy/apply", s.applyProxy)
	if s.UI != nil {
		mux.Handle("/", s.UI)
	}
	return s.guard(mux)
}

func (s *Server) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.AllowAnyHost && !loopbackHost(r.Host) {
			writeErr(w, http.StatusForbidden, "host not allowed")
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get(RequestHeader) != "1" {
			writeErr(w, http.StatusForbidden, "missing "+RequestHeader+" header")
			return
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		next.ServeHTTP(w, r)
	})
}

func loopbackHost(hostport string) bool {
	h := hostport
	if host, _, err := net.SplitHostPort(hostport); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

func fail(w http.ResponseWriter, err error) {
	if errors.Is(err, manager.ErrInvalid) {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeErr(w, http.StatusInternalServerError, err.Error())
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errors.Join(manager.ErrInvalid, err)
	}
	return nil
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	engineOK := s.M.Engine.Ping(ctx) == nil
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "engine": engineOK})
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	type item struct {
		ID          string          `json:"id"`
		Name        string          `json:"name"`
		Description string          `json:"description"`
		MinRAMMB    int             `json:"minRamMB"`
		Params      []catalog.Param `json:"params"`
		Notes       string          `json:"notes,omitempty"`
	}
	var out []item
	for _, t := range s.M.Catalog.List() {
		params := t.Params
		if params == nil {
			params = []catalog.Param{}
		}
		out = append(out, item{t.ID, t.Name, t.Description, t.MinRAMMB, params, t.Notes})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) listApps(w http.ResponseWriter, r *http.Request) {
	apps, err := s.M.Status(r.Context())
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, apps)
}

func (s *Server) install(w http.ResponseWriter, r *http.Request) {
	var req manager.InstallRequest
	if err := decode(r, &req); err != nil {
		fail(w, err)
		return
	}
	app, err := s.M.Install(r.Context(), req)
	if err != nil && app.ID == "" {
		fail(w, err)
		return
	}
	app.Secrets = nil
	resp := map[string]any{"app": app}
	if err != nil {
		resp["warning"] = err.Error()
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) remove(w http.ResponseWriter, r *http.Request) {
	if err := s.M.Remove(r.Context(), r.PathValue("id")); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) backup(w http.ResponseWriter, r *http.Request) {
	res, err := s.M.Backup(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) update(w http.ResponseWriter, r *http.Request) {
	res, err := s.M.Update(r.Context(), r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// credentials returns secrets on purpose; the guard keeps it to loopback.
func (s *Server) credentials(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	creds, err := s.M.Credentials(r.PathValue("id"))
	if err != nil {
		fail(w, err)
		return
	}
	if creds == nil {
		creds = []catalog.Credential{}
	}
	writeJSON(w, http.StatusOK, creds)
}

func (s *Server) doctor(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.M.Doctor(ctx))
}

func (s *Server) reachability(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.M.Reachability(ctx))
}

// settingsView hides tokens; it only says whether they are set.
type settingsView struct {
	Email              string `json:"email"`
	Staging            bool   `json:"staging"`
	LocalCerts         bool   `json:"localCerts"`
	HTTPPort           int    `json:"httpPort"`
	HTTPSPort          int    `json:"httpsPort"`
	HasCloudflareToken bool   `json:"hasCloudflareToken"`
	HasTunnelToken     bool   `json:"hasTunnelToken"`
	AutoBackup         bool   `json:"autoBackup"`
	BackupHour         int    `json:"backupHour"`
	BackupKeep         int    `json:"backupKeep"`
	UPnPForward        bool   `json:"upnpForward"`
}

func (s *Server) getSettings(w http.ResponseWriter, r *http.Request) {
	st := s.M.Store.Get().Settings.WithDefaults()
	writeJSON(w, http.StatusOK, settingsView{
		Email: st.Email, Staging: st.Staging, LocalCerts: st.LocalCerts,
		HTTPPort: st.HTTPPort, HTTPSPort: st.HTTPSPort,
		HasCloudflareToken: st.CloudflareToken != "", HasTunnelToken: st.TunnelToken != "",
		AutoBackup: st.AutoBackup, BackupHour: st.BackupHour, BackupKeep: st.BackupKeep,
		UPnPForward: st.UPnPForward,
	})
}

// settingsUpdate: an empty token keeps the stored one; Clear* removes it.
type settingsUpdate struct {
	Email                *string `json:"email"`
	Staging              *bool   `json:"staging"`
	LocalCerts           *bool   `json:"localCerts"`
	HTTPPort             *int    `json:"httpPort"`
	HTTPSPort            *int    `json:"httpsPort"`
	CloudflareToken      string  `json:"cloudflareToken"`
	ClearCloudflareToken bool    `json:"clearCloudflareToken"`
	TunnelToken          string  `json:"tunnelToken"`
	ClearTunnelToken     bool    `json:"clearTunnelToken"`
	AutoBackup           *bool   `json:"autoBackup"`
	BackupHour           *int    `json:"backupHour"`
	BackupKeep           *int    `json:"backupKeep"`
	UPnPForward          *bool   `json:"upnpForward"`
}

func (s *Server) putSettings(w http.ResponseWriter, r *http.Request) {
	var u settingsUpdate
	if err := decode(r, &u); err != nil {
		fail(w, err)
		return
	}
	next := s.M.Store.Get().Settings
	apply(&next, u)
	if err := s.M.UpdateSettings(r.Context(), next); err != nil {
		fail(w, err)
		return
	}
	s.getSettings(w, r)
}

func apply(st *store.Settings, u settingsUpdate) {
	if u.Email != nil {
		st.Email = strings.TrimSpace(*u.Email)
	}
	if u.Staging != nil {
		st.Staging = *u.Staging
	}
	if u.LocalCerts != nil {
		st.LocalCerts = *u.LocalCerts
	}
	if u.HTTPPort != nil {
		st.HTTPPort = *u.HTTPPort
	}
	if u.HTTPSPort != nil {
		st.HTTPSPort = *u.HTTPSPort
	}
	if u.CloudflareToken != "" {
		st.CloudflareToken = strings.TrimSpace(u.CloudflareToken)
	}
	if u.ClearCloudflareToken {
		st.CloudflareToken = ""
	}
	if u.TunnelToken != "" {
		st.TunnelToken = strings.TrimSpace(u.TunnelToken)
	}
	if u.ClearTunnelToken {
		st.TunnelToken = ""
	}
	if u.AutoBackup != nil {
		st.AutoBackup = *u.AutoBackup
	}
	if u.BackupHour != nil {
		st.BackupHour = *u.BackupHour
	}
	if u.BackupKeep != nil {
		st.BackupKeep = *u.BackupKeep
	}
	if u.UPnPForward != nil {
		st.UPnPForward = *u.UPnPForward
	}
}

func (s *Server) syncDNS(w http.ResponseWriter, r *http.Request) {
	report, err := s.M.SyncDNS(r.Context())
	resp := map[string]any{"report": report}
	if err != nil {
		if errors.Is(err, manager.ErrInvalid) && report == nil {
			fail(w, err)
			return
		}
		resp["error"] = err.Error()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) applyProxy(w http.ResponseWriter, r *http.Request) {
	if err := s.M.ApplyProxy(r.Context()); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
