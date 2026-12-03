// Package manager ties everything together: it installs catalog apps as
// containers, runs the shared Caddy (and optionally cloudflared), keeps the
// proxy routes in sync and updates DNS records.
package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/niolox/xcluster/core/internal/catalog"
	"github.com/niolox/xcluster/core/internal/dns"
	"github.com/niolox/xcluster/core/internal/engine"
	"github.com/niolox/xcluster/core/internal/proxy"
	"github.com/niolox/xcluster/core/internal/store"
)

// Images for the infrastructure containers, pinned to major versions like the
// app templates.
const (
	CaddyImage       = "caddy:2"
	CloudflaredImage = "cloudflare/cloudflared:latest"
)

// Names and labels of the containers and networks the core owns.
const (
	EdgeNetwork     = "mf-edge"
	CaddyName       = "mf-caddy"
	CloudflaredName = "mf-cloudflared"
	LabelApp        = "metaflare.app"
	LabelService    = "metaflare.service"
	LabelRole       = "metaflare.role"
	labelPorts      = "metaflare.ports"
	caddySitesDir   = "/srv/sites"
	caddyBootstrap  = "/etc/metaflare/bootstrap.json"
	adminHostPort   = 2019
)

// Engine is the subset of the container engine the manager uses.
type Engine interface {
	Ping(ctx context.Context) error
	EnsureNetwork(ctx context.Context, name string, labels map[string]string) error
	ConnectNetwork(ctx context.Context, network, container string) error
	DisconnectNetwork(ctx context.Context, network, container string) error
	RemoveNetwork(ctx context.Context, name string) error
	PullImage(ctx context.Context, image string) error
	CreateContainer(ctx context.Context, s engine.ContainerSpec) (string, error)
	StartContainer(ctx context.Context, id string) error
	RemoveContainer(ctx context.Context, id string) error
	ListContainers(ctx context.Context, key, value string) ([]engine.Container, error)
	Exec(ctx context.Context, container string, cmd []string, stdout io.Writer) error
}

// ProxyLoader pushes a config to Caddy.
type ProxyLoader interface {
	Load(ctx context.Context, cfg []byte) error
}

// DNSProvider updates DNS records.
type DNSProvider interface {
	ZoneFor(ctx context.Context, host string) (id, name string, err error)
	Upsert(ctx context.Context, zoneID, host, typ, content string) (bool, error)
}

// IPSource finds the public IPs.
type IPSource interface {
	PublicIPs(ctx context.Context) (v4, v6 string, err error)
}

// Manager is safe for concurrent use; mutating operations are serialised.
type Manager struct {
	DataDir string
	Engine  Engine
	Proxy   ProxyLoader
	Catalog *catalog.Catalog
	Store   *store.Store
	IPs     IPSource
	// NewDNS returns a DNS provider for a Cloudflare token. Tests replace it.
	NewDNS func(token string) DNSProvider
	// Resolver for the DNS checks of Doctor (default: the system resolver).
	Resolver Resolver
	// FindRouter looks up the home router (default in main: FindUPnP).
	// nil means no router lookup.
	FindRouter func(ctx context.Context) (Router, error)

	mu  sync.Mutex
	fwd forwardState
}

var (
	idRE     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,29}[a-z0-9]$`)
	domainRE = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)
)

// ValidHost accepts public domain names, plus localhost and *.localhost for
// local testing.
func ValidHost(h string) bool {
	return len(h) <= 253 && (h == "localhost" || domainRE.MatchString(h))
}

func appNetwork(id string) string              { return "mf-" + id }
func containerName(id, svc string) string      { return "mf-" + id + "-" + svc }
func (m *Manager) appDataDir(id string) string { return filepath.Join(m.DataDir, "apps", id) }
func (m *Manager) sitesDir() string            { return filepath.Join(m.DataDir, "sites") }

// InstallRequest asks for a new app.
type InstallRequest struct {
	Template    string `json:"template"`
	ID          string `json:"id"`
	Host        string `json:"host"`
	WWWRedirect bool   `json:"wwwRedirect,omitempty"`
	// Params are the template's install-time values (e.g. the media folder).
	Params map[string]string `json:"params,omitempty"`
}

// checkParams validates the user's values against the template.
func checkParams(t *catalog.Template, in map[string]string) (map[string]string, error) {
	out := map[string]string{}
	known := map[string]bool{}
	for _, p := range t.Params {
		known[p.ID] = true
		v := strings.TrimSpace(in[p.ID])
		if v == "" {
			if p.Required {
				return nil, invalid("%s is required", p.Label)
			}
			out[p.ID] = ""
			continue
		}
		switch p.Type {
		case "path":
			if !filepath.IsAbs(v) || strings.ContainsAny(v, ":,\n") {
				return nil, invalid("%s: %q must be an absolute folder path without ':'", p.Label, v)
			}
			v = filepath.Clean(v)
			fi, err := os.Stat(v)
			if err != nil || !fi.IsDir() {
				return nil, invalid("%s: folder %s does not exist", p.Label, v)
			}
		case "text":
			if len(v) > 200 || strings.ContainsAny(v, "\n\r") {
				return nil, invalid("%s: value too long or contains line breaks", p.Label)
			}
		}
		out[p.ID] = v
	}
	for k := range in {
		if !known[k] {
			return nil, invalid("unknown parameter %q", k)
		}
	}
	return out, nil
}

// ErrInvalid marks errors caused by bad input.
var ErrInvalid = errors.New("invalid request")

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}

// Install creates and starts an app, then routes its host to it.
func (m *Manager) Install(ctx context.Context, req InstallRequest) (store.App, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	req.Host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(req.Host)), ".")
	req.ID = strings.ToLower(strings.TrimSpace(req.ID))
	t, ok := m.Catalog.Get(req.Template)
	if !ok {
		return store.App{}, invalid("unknown template %q", req.Template)
	}
	if !idRE.MatchString(req.ID) {
		return store.App{}, invalid("name %q: use 2-31 lowercase letters, digits or dashes, starting with a letter", req.ID)
	}
	if !ValidHost(req.Host) {
		return store.App{}, invalid("%q is not a valid host name (e.g. blog.example.com)", req.Host)
	}
	st := m.Store.Get()
	for _, a := range st.Apps {
		if a.ID == req.ID {
			return store.App{}, invalid("an app named %q already exists", req.ID)
		}
		if a.Host == req.Host {
			return store.App{}, invalid("host %s is already used by %q", req.Host, a.ID)
		}
	}

	params, err := checkParams(t, req.Params)
	if err != nil {
		return store.App{}, err
	}
	secrets, err := catalog.GenerateSecrets(t, nil)
	if err != nil {
		return store.App{}, err
	}
	app := store.App{ID: req.ID, Template: t.ID, Host: req.Host, WWWRedirect: req.WWWRedirect, Secrets: secrets, Params: params, CreatedAt: time.Now().UTC()}

	if t.Static {
		if err := m.prepareStatic(app); err != nil {
			return store.App{}, err
		}
	} else if err := m.startApp(ctx, t, app); err != nil {
		m.removeContainers(context.WithoutCancel(ctx), app.ID)
		return store.App{}, err
	}

	if err := m.Store.Update(func(s *store.State) error {
		s.Apps = append(s.Apps, app)
		return nil
	}); err != nil {
		return store.App{}, err
	}
	if err := m.applyProxyLocked(ctx); err != nil {
		return app, fmt.Errorf("app installed, but proxy update failed: %w", err)
	}
	return app, nil
}

func (m *Manager) prepareStatic(app store.App) error {
	dir := filepath.Join(m.sitesDir(), app.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	index := filepath.Join(dir, "index.html")
	if _, err := os.Stat(index); errors.Is(err, os.ErrNotExist) {
		page := "<!doctype html><meta charset=\"utf-8\"><title>" + app.Host + "</title>" +
			"<h1>" + app.Host + "</h1><p>Diese Seite wird von Metaflare ausgeliefert. Lege deine Dateien in " + dir + " ab.</p>\n"
		return os.WriteFile(index, []byte(page), 0o644)
	}
	return nil
}

func vars(app store.App) catalog.Vars {
	params := app.Params
	if params == nil {
		params = map[string]string{}
	}
	return catalog.Vars{AppID: app.ID, Host: app.Host, Secrets: app.Secrets, Params: params}
}

// startApp pulls the images, then creates and starts the app's containers.
func (m *Manager) startApp(ctx context.Context, t *catalog.Template, app store.App) error {
	services, err := catalog.Render(t, vars(app))
	if err != nil {
		return err
	}
	for _, s := range services {
		if err := m.Engine.PullImage(ctx, s.Image); err != nil {
			return err
		}
	}
	return m.createServices(ctx, app, services, nil)
}

// createServices creates and starts one container per service, in template
// order. images overrides the image per service name (used for rollback).
func (m *Manager) createServices(ctx context.Context, app store.App, services []catalog.Service, images map[string]string) error {
	net := appNetwork(app.ID)
	if err := m.Engine.EnsureNetwork(ctx, net, map[string]string{LabelApp: app.ID}); err != nil {
		return err
	}
	for _, s := range services {
		var binds []string
		for _, d := range s.Data {
			sub, target, _ := strings.Cut(d, ":")
			host := filepath.Join(m.appDataDir(app.ID), "data", sub)
			if err := os.MkdirAll(host, 0o755); err != nil {
				return err
			}
			binds = append(binds, host+":"+target)
		}
		for _, mnt := range s.Mounts {
			// An optional parameter left empty renders as ":/target"; skip it.
			if strings.HasPrefix(mnt, ":") {
				continue
			}
			binds = append(binds, mnt)
		}
		image := s.Image
		if img := images[s.Name]; img != "" {
			image = img
		}
		id, err := m.Engine.CreateContainer(ctx, engine.ContainerSpec{
			Name:       containerName(app.ID, s.Name),
			Image:      image,
			Cmd:        s.Cmd,
			Entrypoint: s.Entrypoint,
			ShmSize:    int64(s.ShmSizeMB) << 20,
			Env:        s.Env,
			Labels:     map[string]string{LabelApp: app.ID, LabelService: s.Name},
			Binds:      binds,
			Network:    net,
			Aliases:    []string{s.Name},
		})
		if err != nil {
			return err
		}
		if err := m.Engine.StartContainer(ctx, id); err != nil {
			return err
		}
	}
	// The proxy (and tunnel) reach the entry service over the app network.
	for _, edge := range m.edgeContainers(ctx) {
		if err := m.Engine.ConnectNetwork(ctx, net, edge); err != nil {
			return err
		}
	}
	return nil
}

// edgeContainers returns the names of the running proxy/tunnel containers.
func (m *Manager) edgeContainers(ctx context.Context) []string {
	var out []string
	for _, role := range []string{"proxy", "tunnel"} {
		cs, err := m.Engine.ListContainers(ctx, LabelRole, role)
		if err != nil {
			continue
		}
		for _, c := range cs {
			out = append(out, c.Name())
		}
	}
	return out
}

func (m *Manager) removeContainers(ctx context.Context, id string) error {
	cs, err := m.Engine.ListContainers(ctx, LabelApp, id)
	if err != nil {
		return err
	}
	var errs []error
	for _, c := range cs {
		errs = append(errs, m.Engine.RemoveContainer(ctx, c.ID))
	}
	for _, edge := range m.edgeContainers(ctx) {
		errs = append(errs, m.Engine.DisconnectNetwork(ctx, appNetwork(id), edge))
	}
	errs = append(errs, m.Engine.RemoveNetwork(ctx, appNetwork(id)))
	return errors.Join(errs...)
}

// Remove stops and deletes an app's containers. Its data folder stays on
// disk so nothing is lost by accident.
func (m *Manager) Remove(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.Store.Get()
	if st.FindApp(id) < 0 {
		return invalid("no app named %q", id)
	}
	if err := m.removeContainers(ctx, id); err != nil {
		return err
	}
	if err := m.Store.Update(func(s *store.State) error {
		if i := s.FindApp(id); i >= 0 {
			s.Apps = append(s.Apps[:i], s.Apps[i+1:]...)
		}
		return nil
	}); err != nil {
		return err
	}
	return m.applyProxyLocked(ctx)
}

// Routes returns the proxy routes for the current apps.
func (m *Manager) Routes() []proxy.Route {
	st := m.Store.Get()
	var routes []proxy.Route
	for _, a := range st.Apps {
		t, ok := m.Catalog.Get(a.Template)
		if !ok {
			continue
		}
		r := proxy.Route{Host: a.Host, WWWRedirect: a.WWWRedirect}
		if t.Static {
			r.Root = caddySitesDir + "/" + a.ID
		} else {
			r.Upstream = fmt.Sprintf("%s:%d", containerName(a.ID, t.Entry.Service), t.Entry.Port)
		}
		routes = append(routes, r)
	}
	return routes
}

// TunnelTarget is the service URL to enter in Cloudflare's tunnel settings
// for an app (public hostname → this URL).
func (m *Manager) TunnelTarget(a store.App) string {
	t, ok := m.Catalog.Get(a.Template)
	if !ok {
		return ""
	}
	if t.Static {
		// Static sites are served by Caddy itself. In Cloudflare, enable
		// "No TLS Verify" for this hostname, since Caddy's certificate is
		// issued for the public name, not for the container name.
		return "https://" + CaddyName + ":443"
	}
	return fmt.Sprintf("http://%s:%d", containerName(a.ID, t.Entry.Service), t.Entry.Port)
}

func (m *Manager) proxyConfig() ([]byte, error) {
	s := m.Store.Get().Settings
	return proxy.Build(m.Routes(), proxy.Settings{Email: s.Email, Staging: s.Staging, LocalCerts: s.LocalCerts})
}

// ApplyProxy pushes the current routes to Caddy.
func (m *Manager) ApplyProxy(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.applyProxyLocked(ctx)
}

func (m *Manager) applyProxyLocked(ctx context.Context) error {
	cfg, err := m.proxyConfig()
	if err != nil {
		return err
	}
	return m.Proxy.Load(ctx, cfg)
}

// EnsureInfra starts the shared Caddy (and cloudflared when a tunnel token is
// set), connects them to every app network and loads the routes. It is
// called at start-up and after settings change.
func (m *Manager) EnsureInfra(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.Engine.Ping(ctx); err != nil {
		return fmt.Errorf("container engine not reachable: %w", err)
	}
	if err := m.Engine.EnsureNetwork(ctx, EdgeNetwork, map[string]string{LabelRole: "edge"}); err != nil {
		return err
	}
	st := m.Store.Get()
	s := st.Settings.WithDefaults()

	if err := m.ensureCaddy(ctx, s); err != nil {
		return err
	}
	if err := m.ensureTunnel(ctx, s); err != nil {
		return err
	}
	for _, a := range st.Apps {
		t, ok := m.Catalog.Get(a.Template)
		if !ok || t.Static {
			continue
		}
		for _, edge := range m.edgeContainers(ctx) {
			if err := m.Engine.ConnectNetwork(ctx, appNetwork(a.ID), edge); err != nil && !errors.Is(err, engine.ErrNotFound) {
				return err
			}
		}
	}
	return m.applyProxyLocked(ctx)
}

func (m *Manager) ensureCaddy(ctx context.Context, s store.Settings) error {
	existing, err := m.Engine.ListContainers(ctx, LabelRole, "proxy")
	if err != nil {
		return err
	}
	ports := fmt.Sprintf("%d,%d", s.HTTPPort, s.HTTPSPort)
	if len(existing) > 0 {
		if existing[0].Labels[labelPorts] == ports {
			return m.Engine.StartContainer(ctx, existing[0].ID)
		}
		// Ports changed: recreate. Certificates live in the data folder.
		if err := m.Engine.RemoveContainer(ctx, existing[0].ID); err != nil {
			return err
		}
	}
	caddyDir := filepath.Join(m.DataDir, "caddy")
	for _, d := range []string{filepath.Join(caddyDir, "data"), filepath.Join(caddyDir, "config"), m.sitesDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	// Bootstrap config: only opens the admin API; routes follow via /load.
	boot, err := proxy.Build(nil, proxy.Settings{})
	if err != nil {
		return err
	}
	bootPath := filepath.Join(caddyDir, "bootstrap.json")
	if err := os.WriteFile(bootPath, boot, 0o644); err != nil {
		return err
	}
	if err := m.Engine.PullImage(ctx, CaddyImage); err != nil {
		return err
	}
	id, err := m.Engine.CreateContainer(ctx, engine.ContainerSpec{
		Name:   CaddyName,
		Image:  CaddyImage,
		Cmd:    []string{"caddy", "run", "--config", caddyBootstrap},
		Labels: map[string]string{LabelRole: "proxy", labelPorts: ports},
		Binds: []string{
			bootPath + ":" + caddyBootstrap + ":ro",
			filepath.Join(caddyDir, "data") + ":/data",
			filepath.Join(caddyDir, "config") + ":/config",
			m.sitesDir() + ":" + caddySitesDir + ":ro",
		},
		Ports: []engine.PortMapping{
			{HostPort: s.HTTPPort, ContainerPort: 80},
			{HostPort: s.HTTPSPort, ContainerPort: 443},
			{HostPort: s.HTTPSPort, ContainerPort: 443, Protocol: "udp"},
			{HostIP: "127.0.0.1", HostPort: adminHostPort, ContainerPort: 2019},
		},
		Network: EdgeNetwork,
	})
	if err != nil {
		return err
	}
	return m.Engine.StartContainer(ctx, id)
}

func (m *Manager) ensureTunnel(ctx context.Context, s store.Settings) error {
	existing, err := m.Engine.ListContainers(ctx, LabelRole, "tunnel")
	if err != nil {
		return err
	}
	if s.TunnelToken == "" {
		for _, c := range existing {
			if err := m.Engine.RemoveContainer(ctx, c.ID); err != nil {
				return err
			}
		}
		return nil
	}
	if len(existing) > 0 {
		// Recreate so a changed token takes effect.
		if err := m.Engine.RemoveContainer(ctx, existing[0].ID); err != nil {
			return err
		}
	}
	if err := m.Engine.PullImage(ctx, CloudflaredImage); err != nil {
		return err
	}
	id, err := m.Engine.CreateContainer(ctx, engine.ContainerSpec{
		Name:    CloudflaredName,
		Image:   CloudflaredImage,
		Cmd:     []string{"tunnel", "--no-autoupdate", "run"},
		Env:     map[string]string{"TUNNEL_TOKEN": s.TunnelToken},
		Labels:  map[string]string{LabelRole: "tunnel"},
		Network: EdgeNetwork,
	})
	if err != nil {
		return err
	}
	return m.Engine.StartContainer(ctx, id)
}

// UpdateSettings validates and saves new settings, then re-applies infra.
func (m *Manager) UpdateSettings(ctx context.Context, s store.Settings) error {
	if s.Email != "" && !strings.Contains(s.Email, "@") {
		return invalid("%q is not an email address", s.Email)
	}
	for _, p := range []int{s.HTTPPort, s.HTTPSPort} {
		if p < 0 || p > 65535 {
			return invalid("port %d out of range", p)
		}
	}
	if s.BackupHour < 0 || s.BackupHour > 23 {
		return invalid("backup hour must be 0-23")
	}
	if s.BackupKeep < 0 || s.BackupKeep > 365 {
		return invalid("keep between 1 and 365 backups")
	}
	old := m.Store.Get().Settings
	if err := m.Store.Update(func(st *store.State) error {
		st.Settings = s
		return nil
	}); err != nil {
		return err
	}
	// Router errors are reported by Reachability/Doctor, not here: saving
	// settings must not fail because UPnP is off in the router.
	forward := s.UPnPForward && s.TunnelToken == ""
	wasForward := old.UPnPForward && old.TunnelToken == ""
	switch {
	case forward:
		_ = m.ForwardPorts(ctx)
	case wasForward:
		_ = m.RemoveForwards(ctx)
	}
	return m.EnsureInfra(ctx)
}

// AppStatus is an app with the state of its containers.
type AppStatus struct {
	store.App
	TemplateName string            `json:"templateName"`
	Notes        string            `json:"notes,omitempty"`
	HasLogin     bool              `json:"hasLogin,omitempty"`
	URL          string            `json:"url"`
	TunnelTarget string            `json:"tunnelTarget,omitempty"`
	Containers   map[string]string `json:"containers"` // service → state
	State        string            `json:"state"`      // running, partial, stopped, static
}

// Status lists apps with their container states. Secrets are left out.
func (m *Manager) Status(ctx context.Context) ([]AppStatus, error) {
	st := m.Store.Get()
	cs, err := m.Engine.ListContainers(ctx, LabelApp, "")
	if err != nil {
		return nil, err
	}
	byApp := map[string]map[string]string{}
	for _, c := range cs {
		app := c.Labels[LabelApp]
		if byApp[app] == nil {
			byApp[app] = map[string]string{}
		}
		byApp[app][c.Labels[LabelService]] = c.State
	}
	port := st.Settings.WithDefaults().HTTPSPort
	out := make([]AppStatus, 0, len(st.Apps))
	for _, a := range st.Apps {
		as := AppStatus{App: a, Containers: byApp[a.ID]}
		as.Secrets = nil
		if as.Containers == nil {
			as.Containers = map[string]string{}
		}
		as.URL = "https://" + a.Host
		if port != 443 {
			as.URL += fmt.Sprintf(":%d", port)
		}
		if st.Settings.TunnelToken != "" {
			as.TunnelTarget = m.TunnelTarget(a)
		}
		t, ok := m.Catalog.Get(a.Template)
		if ok {
			as.TemplateName = t.Name
			as.Notes = t.Notes
			as.HasLogin = len(t.Credentials) > 0
		}
		switch {
		case ok && t.Static:
			as.State = "static"
		default:
			running, total := 0, 0
			if ok {
				total = len(t.Services)
			}
			for _, state := range as.Containers {
				if state == "running" {
					running++
				}
			}
			switch {
			case total > 0 && running == total:
				as.State = "running"
			case running > 0:
				as.State = "partial"
			default:
				as.State = "stopped"
			}
		}
		out = append(out, as)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// SyncDNS points every app host at this device's public IPs via Cloudflare.
// It returns one line per record for the user.
func (m *Manager) SyncDNS(ctx context.Context) ([]string, error) {
	st := m.Store.Get()
	if st.Settings.CloudflareToken == "" {
		return nil, invalid("no Cloudflare API token configured")
	}
	if st.Settings.TunnelToken != "" {
		return []string{"Tunnel-Modus: DNS-Einträge verwaltet Cloudflare über die Tunnel-Hostnamen, nichts zu tun."}, nil
	}
	v4, v6, err := m.IPs.PublicIPs(ctx)
	if err != nil {
		return nil, err
	}
	var report []string
	if dns.IsCGNAT(v4) {
		report = append(report, "Warnung: öffentliche IPv4 "+v4+" liegt im CGNAT-Bereich, Portfreigaben funktionieren nicht. Nutze den Tunnel.")
	}
	p := m.NewDNS(st.Settings.CloudflareToken)
	var errs []error
	for _, a := range st.Apps {
		if strings.HasSuffix(a.Host, "localhost") {
			continue
		}
		zone, _, err := p.ZoneFor(ctx, a.Host)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		hosts := []string{a.Host}
		if a.WWWRedirect {
			hosts = append(hosts, "www."+a.Host)
		}
		for _, h := range hosts {
			for _, rec := range []struct{ typ, ip string }{{"A", v4}, {"AAAA", v6}} {
				if rec.ip == "" {
					continue
				}
				changed, err := p.Upsert(ctx, zone, h, rec.typ, rec.ip)
				if err != nil {
					errs = append(errs, err)
					continue
				}
				verb := "unverändert"
				if changed {
					verb = "gesetzt"
				}
				report = append(report, fmt.Sprintf("%s %s → %s (%s)", h, rec.typ, rec.ip, verb))
			}
		}
	}
	return report, errors.Join(errs...)
}

// RunDynDNS calls SyncDNS every interval until ctx ends. Errors are passed
// to logf so a flaky connection does not stop the loop.
func (m *Manager) RunDynDNS(ctx context.Context, interval time.Duration, logf func(string, ...any)) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if m.Store.Get().Settings.CloudflareToken == "" {
				continue
			}
			if _, err := m.SyncDNS(ctx); err != nil {
				logf("dyndns: %v", err)
			}
		}
	}
}
