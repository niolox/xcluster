package manager

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niolox/xcluster/core/internal/store"
)

func TestBackupWordPress(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	if _, err := m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Backup(ctx, "blog")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 2 || filepath.Base(res.Files[0]) != "db.sql" || filepath.Base(res.Files[1]) != "wordpress.tar.gz" {
		t.Fatalf("files: %v", res.Files)
	}
	b, _ := os.ReadFile(res.Files[0])
	if !strings.HasPrefix(string(b), "exec mf-blog-db: sh -c mariadb-dump") {
		t.Fatalf("dump content: %q", b)
	}
	fi, _ := os.Stat(res.Files[0])
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	if len(eng.Execs) != 2 {
		t.Fatalf("execs: %v", eng.Execs)
	}
}

func TestBackupFailureCleansUp(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"})
	eng.ExecErr = errors.New("container not running")
	if _, err := m.Backup(ctx, "blog"); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("got %v", err)
	}
	entries, _ := os.ReadDir(filepath.Join(m.DataDir, "backups", "blog"))
	if len(entries) != 0 {
		t.Fatal("half-written backup left behind")
	}
	if _, err := m.Backup(ctx, "nope"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown app: %v", err)
	}
}

func TestBackupStaticSite(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	m.Install(ctx, InstallRequest{Template: "static", ID: "site", Host: "site.example.com"})
	res, err := m.Backup(ctx, "site")
	if err != nil {
		t.Fatal(err)
	}
	f, _ := os.Open(res.Files[0])
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	hdr, err := tar.NewReader(gz).Next()
	if err != nil || hdr.Name != "index.html" {
		t.Fatalf("archive: %v %v", hdr, err)
	}
}

type fakeResolver map[string][]string

func (f fakeResolver) LookupHost(_ context.Context, h string) ([]string, error) {
	if a, ok := f[h]; ok {
		return a, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: h, IsNotFound: true}
}

func statusOf(checks []Check, name string) string {
	for _, c := range checks {
		if c.Name == name {
			return c.Status
		}
	}
	return "missing"
}

func TestDoctor(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	m.EnsureInfra(ctx)
	m.IPs = fakeIPs{v4: "203.0.113.7"}
	m.Resolver = fakeResolver{"good.example.com": {"203.0.113.7"}, "wrong.example.com": {"198.51.100.1"}}
	for _, h := range []string{"good", "wrong", "missing"} {
		if _, err := m.Install(ctx, InstallRequest{Template: "static", ID: h, Host: h + ".example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	c := m.Doctor(ctx)
	want := map[string]string{
		"Container-Engine": "ok", "Datenordner": "ok", "Caddy": "ok", "Öffentliche IP": "ok",
		"DNS good.example.com": "ok", "DNS wrong.example.com": "fail", "DNS missing.example.com": "fail",
	}
	for name, st := range want {
		if got := statusOf(c, name); got != st {
			t.Errorf("%s: got %s, want %s", name, got, st)
		}
	}
}

func TestDoctorCGNATAndNoEngine(t *testing.T) {
	m, eng, _ := newTest(t)
	eng.PingErr = errors.New("no socket")
	m.IPs = fakeIPs{v4: "100.70.1.1"}
	m.Store.Update(func(s *store.State) error { s.Settings.HTTPPort, s.Settings.HTTPSPort = 18080, 18443; return nil })
	c := m.Doctor(context.Background())
	if statusOf(c, "Container-Engine") != "fail" || statusOf(c, "Erreichbarkeit") != "fail" || statusOf(c, "Port 18080") != "ok" {
		t.Fatalf("checks: %+v", c)
	}
}
