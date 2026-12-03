package manager

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/niolox/xcluster/core/internal/catalog"
	"github.com/niolox/xcluster/core/internal/store"
)

// BackupResult lists the files one backup wrote.
type BackupResult struct {
	Dir   string   `json:"dir"`
	Files []string `json:"files"`
}

// Backup saves an app into <data>/backups/<id>/<timestamp>/. Container apps
// run the template's backup steps (database dump, tar of the files) inside
// their containers; static sites are archived directly. Files are 0600
// because dumps contain password hashes and private content.
func (m *Manager) Backup(ctx context.Context, id string) (BackupResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.backupLocked(ctx, id)
}

func (m *Manager) backupLocked(ctx context.Context, id string) (res BackupResult, err error) {
	defer func() {
		if err != nil {
			return
		}
		now := time.Now().UTC()
		_ = m.Store.Update(func(s *store.State) error {
			if i := s.FindApp(id); i >= 0 {
				s.Apps[i].LastBackup = now
			}
			return nil
		})
		m.pruneBackups(id, m.Store.Get().Settings.WithDefaults().BackupKeep)
	}()
	st := m.Store.Get()
	i := st.FindApp(id)
	if i < 0 {
		return BackupResult{}, invalid("no app named %q", id)
	}
	app := st.Apps[i]
	t, ok := m.Catalog.Get(app.Template)
	if !ok {
		return BackupResult{}, fmt.Errorf("template %s of app %s is gone", app.Template, id)
	}
	dir := filepath.Join(m.DataDir, "backups", id, time.Now().Format("20060102-150405.000"))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return BackupResult{}, err
	}
	res = BackupResult{Dir: dir}
	fail := func(err error) (BackupResult, error) {
		os.RemoveAll(dir)
		return BackupResult{}, err
	}

	if t.Static {
		path := filepath.Join(dir, "site.tar.gz")
		if err := writeFile(path, func(w io.Writer) error { return tarGz(w, filepath.Join(m.sitesDir(), id)) }); err != nil {
			return fail(err)
		}
		res.Files = append(res.Files, path)
		return res, nil
	}
	if len(t.Backup) == 0 {
		return fail(invalid("template %s has no backup steps", t.ID))
	}
	for _, step := range t.Backup {
		path := filepath.Join(dir, step.File)
		err := writeFile(path, func(w io.Writer) error {
			return m.Engine.Exec(ctx, containerName(id, step.Service), step.Cmd, w)
		})
		if err != nil {
			return fail(fmt.Errorf("backup of %s/%s failed (is the app running?): %w", id, step.Service, err))
		}
		res.Files = append(res.Files, path)
	}
	return res, nil
}

// pruneBackups keeps the newest keep backup folders of an app. Folder names
// are timestamps, so lexical order is chronological.
func (m *Manager) pruneBackups(id string, keep int) {
	root := filepath.Join(m.DataDir, "backups", id)
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	for len(dirs) > keep {
		os.RemoveAll(filepath.Join(root, dirs[0]))
		dirs = dirs[1:]
	}
}

// Credentials returns the logins of an app (e.g. the Nextcloud admin).
func (m *Manager) Credentials(id string) ([]catalog.Credential, error) {
	st := m.Store.Get()
	i := st.FindApp(id)
	if i < 0 {
		return nil, invalid("no app named %q", id)
	}
	t, ok := m.Catalog.Get(st.Apps[i].Template)
	if !ok {
		return nil, fmt.Errorf("template %s is gone", st.Apps[i].Template)
	}
	return catalog.RenderCredentials(t, vars(st.Apps[i]))
}

// UpdateResult reports what Update did.
type UpdateResult struct {
	Backup     *BackupResult `json:"backup,omitempty"`
	RolledBack bool          `json:"rolledBack"`
	Message    string        `json:"message"`
}

// HealthWait is how long Update waits before checking that every container
// still runs. Tests shorten it.
var HealthWait = 20 * time.Second

// Update backs the app up, pulls the template's images and recreates the
// containers. If a container is not running after HealthWait, the old images
// are restored (data folders are untouched either way; a database that was
// already migrated by the new version is restored from the backup by hand).
func (m *Manager) Update(ctx context.Context, id string) (UpdateResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.Store.Get()
	i := st.FindApp(id)
	if i < 0 {
		return UpdateResult{}, invalid("no app named %q", id)
	}
	app := st.Apps[i]
	t, ok := m.Catalog.Get(app.Template)
	if !ok {
		return UpdateResult{}, fmt.Errorf("template %s is gone", app.Template)
	}
	if t.Static {
		return UpdateResult{Message: "Statische Seiten haben nichts zu aktualisieren."}, nil
	}
	var res UpdateResult
	if len(t.Backup) > 0 {
		b, err := m.backupLocked(ctx, id)
		if err != nil {
			return UpdateResult{}, fmt.Errorf("update cancelled, backup failed: %w", err)
		}
		res.Backup = &b
	}
	services, err := catalog.Render(t, vars(app))
	if err != nil {
		return UpdateResult{}, err
	}
	for _, s := range services {
		if err := m.Engine.PullImage(ctx, s.Image); err != nil {
			return UpdateResult{}, err
		}
	}
	old, err := m.Engine.ListContainers(ctx, LabelApp, id)
	if err != nil {
		return UpdateResult{}, err
	}
	oldImages := map[string]string{}
	for _, c := range old {
		oldImages[c.Labels[LabelService]] = c.ImageID
		if err := m.Engine.RemoveContainer(ctx, c.ID); err != nil {
			return UpdateResult{}, err
		}
	}
	err = m.createServices(ctx, app, services, nil)
	if err == nil {
		err = m.waitHealthy(ctx, id, len(services))
	}
	if err == nil {
		now := time.Now().UTC()
		_ = m.Store.Update(func(s *store.State) error {
			if i := s.FindApp(id); i >= 0 {
				s.Apps[i].UpdatedAt = now
			}
			return nil
		})
		res.Message = "Aktualisiert."
		return res, nil
	}
	// Roll back to the images that ran before.
	cs, _ := m.Engine.ListContainers(ctx, LabelApp, id)
	for _, c := range cs {
		_ = m.Engine.RemoveContainer(ctx, c.ID)
	}
	if rbErr := m.createServices(ctx, app, services, oldImages); rbErr != nil {
		return res, fmt.Errorf("update failed (%v) and rollback failed: %w", err, rbErr)
	}
	res.RolledBack = true
	res.Message = "Update fehlgeschlagen, alte Version wiederhergestellt: " + err.Error()
	return res, nil
}

func (m *Manager) waitHealthy(ctx context.Context, id string, want int) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(HealthWait):
	}
	cs, err := m.Engine.ListContainers(ctx, LabelApp, id)
	if err != nil {
		return err
	}
	running := 0
	var down []string
	for _, c := range cs {
		if c.State == "running" {
			running++
		} else {
			down = append(down, c.Labels[LabelService]+" ("+c.State+")")
		}
	}
	if running < want {
		return fmt.Errorf("not running after %s: %s", HealthWait, strings.Join(down, ", "))
	}
	return nil
}

// RunScheduler backs up every app once a day at the configured hour when
// AutoBackup is on. It checks every few minutes, so a device that was off at
// that hour catches up when it comes back.
func (m *Manager) RunScheduler(ctx context.Context, logf func(string, ...any)) {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			m.runDueBackups(ctx, now, logf)
		}
	}
}

func (m *Manager) runDueBackups(ctx context.Context, now time.Time, logf func(string, ...any)) {
	st := m.Store.Get()
	s := st.Settings.WithDefaults()
	if !s.AutoBackup || now.Hour() < s.BackupHour {
		return
	}
	for _, a := range st.Apps {
		if now.Sub(a.LastBackup) < 20*time.Hour {
			continue
		}
		if res, err := m.Backup(ctx, a.ID); err != nil {
			logf("backup %s: %v", a.ID, err)
		} else {
			logf("backup %s: %s", a.ID, res.Dir)
		}
	}
}

func writeFile(path string, fill func(io.Writer) error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := fill(f); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func tarGz(w io.Writer, root string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil || rel == "." {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return nil // skip symlinks, sockets
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// Check is one line of the system check.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, fail
	Detail string `json:"detail"`
}

// Resolver looks up host names; tests replace it.
type Resolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// Doctor checks what a working setup needs: the container engine, the data
// folder, Caddy and its ports, the public IP (CGNAT) and each app's DNS.
func (m *Manager) Doctor(ctx context.Context) []Check {
	var out []Check
	add := func(name, status, detail string) { out = append(out, Check{name, status, detail}) }
	st := m.Store.Get()
	s := st.Settings.WithDefaults()

	engineOK := m.Engine.Ping(ctx) == nil
	if !engineOK {
		add("Container-Engine", "fail", "Weder Podman noch Docker erreichbar. Installieren und starten, z. B. `systemctl --user enable --now podman.socket`.")
	} else {
		detail := "erreichbar"
		if v, ok := m.Engine.(interface {
			Version(context.Context) (string, error)
		}); ok {
			if ver, err := v.Version(ctx); err == nil {
				detail = ver
			}
		}
		add("Container-Engine", "ok", detail)
	}

	probe := filepath.Join(m.DataDir, ".write-test")
	if err := os.WriteFile(probe, nil, 0o600); err != nil {
		add("Datenordner", "fail", m.DataDir+" ist nicht beschreibbar: "+err.Error())
	} else {
		os.Remove(probe)
		add("Datenordner", "ok", m.DataDir)
	}

	caddyRunning := false
	if engineOK {
		if cs, err := m.Engine.ListContainers(ctx, LabelRole, "proxy"); err == nil {
			for _, c := range cs {
				caddyRunning = caddyRunning || c.State == "running"
			}
		}
	}
	if caddyRunning {
		add("Caddy", "ok", fmt.Sprintf("läuft auf den Ports %d und %d", s.HTTPPort, s.HTTPSPort))
	} else {
		add("Caddy", "warn", "läuft nicht; der Kern startet ihn automatisch, sobald die Engine erreichbar ist")
		for _, p := range []int{s.HTTPPort, s.HTTPSPort} {
			if l, err := net.Listen("tcp", fmt.Sprintf(":%d", p)); err != nil {
				hint := "Port ist belegt (anderer Webserver?) oder erfordert Rechte."
				if p < 1024 {
					hint += " Rootless Podman: `sysctl net.ipv4.ip_unprivileged_port_start=80` oder andere Ports wählen."
				}
				add(fmt.Sprintf("Port %d", p), "fail", hint)
			} else {
				l.Close()
				add(fmt.Sprintf("Port %d", p), "ok", "frei")
			}
		}
	}

	r := m.Reachability(ctx)
	v4, v6 := r.PublicIPv4, r.PublicIPv6
	if v4 != "" || v6 != "" {
		add("Öffentliche IP", "ok", strings.TrimSpace(v4+" "+v6))
	}
	switch {
	case r.TunnelActive:
		add("Erreichbarkeit", "ok", "Tunnel-Modus: Hostnamen werden in Cloudflare dem Tunnel zugeordnet")
	case r.Mode == ModeDirect:
		add("Erreichbarkeit", "ok", r.Message)
	case r.Mode == ModeTunnel:
		add("Erreichbarkeit", "fail", r.Message+" Anleitung: docs/CGNAT-Tunnel.md")
	default:
		add("Erreichbarkeit", "warn", r.Message)
	}
	if !r.TunnelActive {
		switch {
		case st.Settings.UPnPForward && r.Forwarded:
			add("Portfreigabe", "ok", fmt.Sprintf("per UPnP: 80 → %d, 443 → %d", s.HTTPPort, s.HTTPSPort))
		case st.Settings.UPnPForward:
			add("Portfreigabe", "fail", "UPnP-Freigabe fehlgeschlagen: "+orText(r.ForwardErr, "noch nicht versucht")+". Ports 80 und 443 im Router von Hand auf dieses Gerät weiterleiten.")
		case r.Mode == ModeDirect && r.UPnP:
			add("Portfreigabe", "warn", "Ports 80 und 443 müssen auf dieses Gerät weitergeleitet sein. Der Kern kann das per UPnP übernehmen (Einstellungen).")
		case r.Mode != ModeTunnel:
			add("Portfreigabe", "warn", "Ports 80 und 443 müssen im Router auf dieses Gerät weitergeleitet sein.")
		}
	}
	if r.TunnelActive {
		return out
	}
	res := m.Resolver
	if res == nil {
		res = net.DefaultResolver
	}
	for _, a := range st.Apps {
		if strings.HasSuffix(a.Host, "localhost") {
			continue
		}
		addrs, err := res.LookupHost(ctx, a.Host)
		name := "DNS " + a.Host
		var dnsErr *net.DNSError
		switch {
		case errors.As(err, &dnsErr) && dnsErr.IsNotFound, err == nil && len(addrs) == 0:
			add(name, "fail", "kein DNS-Eintrag. A-Eintrag auf "+orUnknown(v4)+" setzen oder Cloudflare-Token eintragen.")
		case err != nil:
			add(name, "warn", err.Error())
		case contains(addrs, v4) || (v6 != "" && contains(addrs, v6)):
			add(name, "ok", "zeigt auf dieses Gerät ("+strings.Join(addrs, ", ")+")")
		case v4 == "" && v6 == "":
			add(name, "warn", "zeigt auf "+strings.Join(addrs, ", ")+"; öffentliche IP unbekannt")
		default:
			add(name, "fail", "zeigt auf "+strings.Join(addrs, ", ")+", dieses Gerät ist aber "+orUnknown(strings.TrimSpace(v4+" "+v6)))
		}
	}
	return out
}

func contains(list []string, s string) bool {
	if s == "" {
		return false
	}
	for _, x := range list {
		if net.ParseIP(x).Equal(net.ParseIP(s)) {
			return true
		}
	}
	return false
}

func orText(s, alt string) string {
	if s == "" {
		return alt
	}
	return s
}

func orUnknown(s string) string {
	if s == "" {
		return "deine öffentliche IP"
	}
	return s
}
