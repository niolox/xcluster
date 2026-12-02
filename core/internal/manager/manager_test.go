package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niolox/xcluster/core/internal/catalog"
	"github.com/niolox/xcluster/core/internal/store"
	"github.com/niolox/xcluster/core/internal/testutil"
)

func newTest(t *testing.T) (*Manager, *testutil.FakeEngine, *testutil.FakeProxy) {
	t.Helper()
	dir := t.TempDir()
	cat, err := catalog.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	eng, px := testutil.NewFakeEngine(), &testutil.FakeProxy{}
	return &Manager{DataDir: dir, Engine: eng, Proxy: px, Catalog: cat, Store: st}, eng, px
}

func TestValidHost(t *testing.T) {
	for h, want := range map[string]bool{
		"blog.example.com": true, "a.b.example.co.uk": true, "localhost": true, "blog.localhost": true,
		"example": false, "-a.example.com": false, "a_b.example.com": false, "": false, "a..b.com": false,
	} {
		if ValidHost(h) != want {
			t.Errorf("%q: want %v", h, want)
		}
	}
}

func TestEnsureInfraStartsCaddy(t *testing.T) {
	m, eng, px := newTest(t)
	if err := m.EnsureInfra(context.Background()); err != nil {
		t.Fatal(err)
	}
	c := eng.ByName(CaddyName)
	if c == nil || c.State != "running" {
		t.Fatalf("caddy not running: %+v", c)
	}
	var admin, https bool
	for _, p := range c.Ports {
		if p.ContainerPort == 2019 && p.HostIP == "127.0.0.1" {
			admin = true
		}
		if p.ContainerPort == 443 && p.HostPort == 443 {
			https = true
		}
	}
	if !admin || !https {
		t.Fatalf("ports: %+v", c.Ports)
	}
	if _, err := os.Stat(filepath.Join(m.DataDir, "caddy", "bootstrap.json")); err != nil {
		t.Fatal(err)
	}
	if px.Loads != 1 {
		t.Fatalf("proxy loads = %d", px.Loads)
	}
	// Second run reuses the container.
	if err := m.EnsureInfra(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(eng.Containers); n != 1 {
		t.Fatalf("%d containers after second run", n)
	}
	if eng.ByName(CloudflaredName) != nil {
		t.Fatal("no tunnel token, but cloudflared started")
	}
}

func TestInstallWordPress(t *testing.T) {
	m, eng, px := newTest(t)
	ctx := context.Background()
	if err := m.EnsureInfra(ctx); err != nil {
		t.Fatal(err)
	}
	app, err := m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "Blog.Example.com.", WWWRedirect: true})
	if err != nil {
		t.Fatal(err)
	}
	if app.Host != "blog.example.com" || app.Secrets["db_password"] == "" {
		t.Fatalf("app: %+v", app)
	}
	db, wp := eng.ByName("mf-blog-db"), eng.ByName("mf-blog-wordpress")
	if db == nil || wp == nil || db.State != "running" || wp.State != "running" {
		t.Fatal("containers not running")
	}
	if db.Aliases[0] != "db" || db.Network != "mf-blog" {
		t.Fatalf("db network: %s %v", db.Network, db.Aliases)
	}
	wantBind := filepath.Join(m.DataDir, "apps", "blog", "data", "db") + ":/var/lib/mysql"
	if db.Binds[0] != wantBind {
		t.Fatalf("bind %s, want %s", db.Binds[0], wantBind)
	}
	if _, err := os.Stat(filepath.Join(m.DataDir, "apps", "blog", "data", "wordpress")); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, n := range eng.Networks["mf-blog"] {
		if n == CaddyName {
			found = true
		}
	}
	if !found {
		t.Fatal("caddy not connected to app network")
	}
	cfg := string(px.Last)
	if !strings.Contains(cfg, "mf-blog-wordpress:80") || !strings.Contains(cfg, "www.blog.example.com") {
		t.Fatalf("proxy config lacks route:\n%s", cfg)
	}
	if got := m.Store.Get().Apps; len(got) != 1 || got[0].ID != "blog" {
		t.Fatalf("store: %+v", got)
	}

	st, err := m.Status(ctx)
	if err != nil || len(st) != 1 || st[0].State != "running" || st[0].Secrets != nil || st[0].URL != "https://blog.example.com" {
		t.Fatalf("status: %+v err=%v", st, err)
	}
}

func TestInstallRejectsDuplicatesAndBadInput(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	if _, err := m.Install(ctx, InstallRequest{Template: "static", ID: "site", Host: "site.example.com"}); err != nil {
		t.Fatal(err)
	}
	for name, req := range map[string]InstallRequest{
		"same id":      {Template: "static", ID: "site", Host: "other.example.com"},
		"same host":    {Template: "static", ID: "other", Host: "site.example.com"},
		"bad id":       {Template: "static", ID: "Bad Name", Host: "x.example.com"},
		"bad host":     {Template: "static", ID: "x1", Host: "not a host"},
		"bad template": {Template: "nope", ID: "x2", Host: "y.example.com"},
	} {
		if _, err := m.Install(ctx, req); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestInstallRollsBackOnFailure(t *testing.T) {
	m, eng, px := newTest(t)
	eng.FailCreate = "mf-blog-wordpress"
	if _, err := m.Install(context.Background(), InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"}); err == nil {
		t.Fatal("expected error")
	}
	if len(eng.Containers) != 0 {
		t.Fatalf("containers left behind: %d", len(eng.Containers))
	}
	if _, ok := eng.Networks["mf-blog"]; ok {
		t.Fatal("network left behind")
	}
	if len(m.Store.Get().Apps) != 0 || px.Loads != 0 {
		t.Fatal("failed install was saved or routed")
	}
}

func TestStaticSite(t *testing.T) {
	m, eng, px := newTest(t)
	if _, err := m.Install(context.Background(), InstallRequest{Template: "static", ID: "site", Host: "site.example.com"}); err != nil {
		t.Fatal(err)
	}
	if len(eng.Containers) != 0 {
		t.Fatal("static site should not create containers")
	}
	if _, err := os.Stat(filepath.Join(m.DataDir, "sites", "site", "index.html")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(px.Last), `"root": "/srv/sites/site"`) {
		t.Fatalf("config: %s", px.Last)
	}
}

func TestRemoveKeepsData(t *testing.T) {
	m, eng, px := newTest(t)
	ctx := context.Background()
	m.EnsureInfra(ctx)
	if _, err := m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"}); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove(ctx, "blog"); err != nil {
		t.Fatal(err)
	}
	if eng.ByName("mf-blog-db") != nil || eng.ByName(CaddyName) == nil {
		t.Fatal("wrong containers removed")
	}
	if _, ok := eng.Networks["mf-blog"]; ok {
		t.Fatal("app network not removed")
	}
	if strings.Contains(string(px.Last), "blog.example.com") {
		t.Fatal("route not removed")
	}
	if _, err := os.Stat(filepath.Join(m.DataDir, "apps", "blog", "data", "db")); err != nil {
		t.Fatal("data folder deleted")
	}
	if err := m.Remove(ctx, "blog"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("second remove: %v", err)
	}
}

func TestTunnelLifecycle(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	if err := m.UpdateSettings(ctx, store.Settings{TunnelToken: "t1"}); err != nil {
		t.Fatal(err)
	}
	c := eng.ByName(CloudflaredName)
	if c == nil || c.Env["TUNNEL_TOKEN"] != "t1" {
		t.Fatalf("cloudflared: %+v", c)
	}
	if _, err := m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"}); err != nil {
		t.Fatal(err)
	}
	connected := 0
	for _, n := range eng.Networks["mf-blog"] {
		if n == CloudflaredName || n == CaddyName {
			connected++
		}
	}
	if connected != 2 {
		t.Fatalf("edge containers on app network: %v", eng.Networks["mf-blog"])
	}
	st, _ := m.Status(ctx)
	if st[0].TunnelTarget != "http://mf-blog-wordpress:80" {
		t.Fatalf("tunnel target %q", st[0].TunnelTarget)
	}
	if err := m.UpdateSettings(ctx, store.Settings{}); err != nil {
		t.Fatal(err)
	}
	if eng.ByName(CloudflaredName) != nil {
		t.Fatal("cloudflared not removed after clearing token")
	}
}

type fakeIPs struct{ v4, v6 string }

func (f fakeIPs) PublicIPs(context.Context) (string, string, error) { return f.v4, f.v6, nil }

type fakeDNS struct{ set map[string]string }

func (f *fakeDNS) ZoneFor(_ context.Context, host string) (string, string, error) {
	return "z", "example.com", nil
}
func (f *fakeDNS) Upsert(_ context.Context, _, host, typ, content string) (bool, error) {
	key := host + " " + typ
	changed := f.set[key] != content
	f.set[key] = content
	return changed, nil
}

func TestSyncDNS(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	if _, err := m.SyncDNS(ctx); !errors.Is(err, ErrInvalid) {
		t.Fatalf("without token: %v", err)
	}
	d := &fakeDNS{set: map[string]string{}}
	m.IPs = fakeIPs{v4: "100.64.1.2", v6: "2001:db8::1"}
	m.NewDNS = func(string) DNSProvider { return d }
	m.Store.Update(func(s *store.State) error { s.Settings.CloudflareToken = "tok"; return nil })
	m.Install(ctx, InstallRequest{Template: "static", ID: "site", Host: "site.example.com", WWWRedirect: true})
	m.Install(ctx, InstallRequest{Template: "static", ID: "loc", Host: "loc.localhost"})

	report, err := m.SyncDNS(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if d.set["site.example.com A"] != "100.64.1.2" || d.set["www.site.example.com AAAA"] != "2001:db8::1" {
		t.Fatalf("records: %v", d.set)
	}
	if _, ok := d.set["loc.localhost A"]; ok {
		t.Fatal("localhost host sent to DNS")
	}
	if !strings.Contains(strings.Join(report, "\n"), "CGNAT") {
		t.Fatalf("no CGNAT warning: %v", report)
	}
}

func TestCaddyRecreatedWhenPortsChange(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	m.EnsureInfra(ctx)
	m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"})
	if err := m.UpdateSettings(ctx, store.Settings{HTTPPort: 8080, HTTPSPort: 8443}); err != nil {
		t.Fatal(err)
	}
	c := eng.ByName(CaddyName)
	if c == nil || c.Labels["metaflare.ports"] != "8080,8443" {
		t.Fatalf("caddy not recreated: %+v", c)
	}
	found := false
	for _, n := range eng.Networks["mf-blog"] {
		found = found || n == CaddyName
	}
	if !found {
		t.Fatal("recreated caddy not reconnected to app network")
	}
}
