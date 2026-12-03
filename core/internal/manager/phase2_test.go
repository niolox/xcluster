package manager

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/niolox/xcluster/core/internal/store"
)

func init() { HealthWait = 0 }

func TestInstallNextcloud(t *testing.T) {
	m, eng, px := newTest(t)
	ctx := context.Background()
	if _, err := m.Install(ctx, InstallRequest{Template: "nextcloud", ID: "cloud", Host: "cloud.example.com"}); err != nil {
		t.Fatal(err)
	}
	nc, cron := eng.ByName("mf-cloud-nextcloud"), eng.ByName("mf-cloud-cron")
	if nc == nil || cron == nil || eng.ByName("mf-cloud-redis") == nil {
		t.Fatal("containers missing")
	}
	if nc.Env["NEXTCLOUD_TRUSTED_DOMAINS"] != "cloud.example.com" || nc.Env["NEXTCLOUD_ADMIN_PASSWORD"] == "" {
		t.Fatalf("env: %v", nc.Env)
	}
	if strings.Join(cron.Entrypoint, " ") != "/cron.sh" || cron.Binds[0] != nc.Binds[0] {
		t.Fatalf("cron: %v %v", cron.Entrypoint, cron.Binds)
	}
	if !strings.Contains(string(px.Last), "mf-cloud-nextcloud:80") {
		t.Fatal("route missing")
	}
	creds, err := m.Credentials("cloud")
	if err != nil || len(creds) != 2 || creds[1].Value != nc.Env["NEXTCLOUD_ADMIN_PASSWORD"] {
		t.Fatalf("creds %v err %v", creds, err)
	}
}

func TestInstallImmich(t *testing.T) {
	m, eng, px := newTest(t)
	if _, err := m.Install(context.Background(), InstallRequest{Template: "immich", ID: "fotos", Host: "fotos.example.com"}); err != nil {
		t.Fatal(err)
	}
	db := eng.ByName("mf-fotos-database")
	if db == nil || db.ShmSize != 128<<20 {
		t.Fatalf("database: %+v", db)
	}
	srv := eng.ByName("mf-fotos-immich-server")
	if srv.Env["DB_PASSWORD"] != db.Env["POSTGRES_PASSWORD"] || srv.Env["DB_HOSTNAME"] != "database" {
		t.Fatalf("server env %v", srv.Env)
	}
	if ml := eng.ByName("mf-fotos-immich-machine-learning"); ml == nil || ml.Aliases[0] != "immich-machine-learning" {
		t.Fatal("ML service must be reachable as immich-machine-learning")
	}
	if !strings.Contains(string(px.Last), "mf-fotos-immich-server:2283") {
		t.Fatal("route missing")
	}
	if creds, _ := m.Credentials("fotos"); len(creds) != 0 {
		t.Fatalf("immich has no preset login: %v", creds)
	}
}

func TestInstallJellyfinParams(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	media := t.TempDir()
	for name, params := range map[string]map[string]string{
		"missing":  nil,
		"relative": {"media": "videos"},
		"absent":   {"media": filepath.Join(media, "nope")},
		"unknown":  {"media": media, "x": "y"},
		"colon":    {"media": media + ":/etc"},
	} {
		if _, err := m.Install(ctx, InstallRequest{Template: "jellyfin", ID: "kino", Host: "kino.example.com", Params: params}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if _, err := m.Install(ctx, InstallRequest{Template: "jellyfin", ID: "kino", Host: "kino.example.com", Params: map[string]string{"media": media + "/"}}); err != nil {
		t.Fatal(err)
	}
	c := eng.ByName("mf-kino-jellyfin")
	want := media + ":/media:ro"
	if c.Binds[len(c.Binds)-1] != want {
		t.Fatalf("binds %v, want %s", c.Binds, want)
	}
	if m.Store.Get().Apps[0].Params["media"] != media {
		t.Fatal("params not stored")
	}
}

func TestUpdateSuccess(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"})
	before := eng.ByName("mf-blog-wordpress").ID
	res, err := m.Update(ctx, "blog")
	if err != nil || res.RolledBack || res.Backup == nil || len(res.Backup.Files) != 2 {
		t.Fatalf("res %+v err %v", res, err)
	}
	after := eng.ByName("mf-blog-wordpress")
	if after == nil || after.ID == before || after.State != "running" {
		t.Fatal("container not recreated")
	}
	a := m.Store.Get().Apps[0]
	if a.UpdatedAt.IsZero() || a.LastBackup.IsZero() {
		t.Fatalf("timestamps not set: %+v", a)
	}
}

func TestUpdateRollsBack(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"})
	eng.Crash = map[string]bool{"wordpress:6-apache": true} // the "new" image crashes
	res, err := m.Update(ctx, "blog")
	if err != nil || !res.RolledBack {
		t.Fatalf("res %+v err %v", res, err)
	}
	wp := eng.ByName("mf-blog-wordpress")
	if wp == nil || wp.Image != "sha256:wordpress:6-apache" || wp.State != "running" {
		t.Fatalf("not rolled back to old image ID: %+v", wp)
	}
}

func TestUpdateStopsWhenBackupFails(t *testing.T) {
	m, eng, _ := newTest(t)
	ctx := context.Background()
	m.Install(ctx, InstallRequest{Template: "wordpress", ID: "blog", Host: "blog.example.com"})
	id := eng.ByName("mf-blog-wordpress").ID
	eng.ExecErr = errors.New("boom")
	if _, err := m.Update(ctx, "blog"); err == nil || !strings.Contains(err.Error(), "backup failed") {
		t.Fatalf("got %v", err)
	}
	if eng.ByName("mf-blog-wordpress").ID != id {
		t.Fatal("containers touched although backup failed")
	}
}

func TestPruneAndSchedule(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	m.Install(ctx, InstallRequest{Template: "static", ID: "site", Host: "site.example.com"})
	m.Store.Update(func(s *store.State) error { s.Settings.BackupKeep = 2; return nil })
	for i := 0; i < 4; i++ {
		if _, err := m.Backup(ctx, "site"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond)
	}
	entries, _ := os.ReadDir(filepath.Join(m.DataDir, "backups", "site"))
	if len(entries) != 2 {
		t.Fatalf("%d backups kept, want 2", len(entries))
	}

	// Scheduler: off → nothing; on but before the hour → nothing; after → backup.
	m.Store.Update(func(s *store.State) error {
		s.Apps[0].LastBackup = time.Time{}
		return nil
	})
	logs := 0
	logf := func(string, ...any) { logs++ }
	at := func(h int) time.Time { return time.Date(2026, 12, 3, h, 0, 0, 0, time.Local) }
	m.runDueBackups(ctx, at(4), logf)
	if logs != 0 {
		t.Fatal("backup ran although AutoBackup is off")
	}
	m.Store.Update(func(s *store.State) error { s.Settings.AutoBackup, s.Settings.BackupHour = true, 3; return nil })
	m.runDueBackups(ctx, at(2), logf)
	if logs != 0 {
		t.Fatal("backup ran before the hour")
	}
	m.runDueBackups(ctx, at(4), logf)
	if logs != 1 || m.Store.Get().Apps[0].LastBackup.IsZero() {
		t.Fatalf("scheduled backup did not run (logs=%d)", logs)
	}
	m.runDueBackups(ctx, at(5), logf)
	if logs != 1 {
		t.Fatal("backup ran twice on one day")
	}
}
