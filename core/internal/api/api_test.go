package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/niolox/xcluster/core/internal/catalog"
	"github.com/niolox/xcluster/core/internal/manager"
	"github.com/niolox/xcluster/core/internal/store"
	"github.com/niolox/xcluster/core/internal/testutil"
	"github.com/niolox/xcluster/core/internal/webui"
)

func newServer(t *testing.T) (http.Handler, *manager.Manager) {
	t.Helper()
	dir := t.TempDir()
	cat, _ := catalog.Builtin()
	st, _ := store.Open(filepath.Join(dir, "state.json"))
	m := &manager.Manager{DataDir: dir, Engine: testutil.NewFakeEngine(), Proxy: &testutil.FakeProxy{}, Catalog: cat, Store: st}
	return (&Server{M: m, UI: webui.Handler()}).Handler(), m
}

func do(h http.Handler, method, path, body string, header bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://127.0.0.1:8470"+path, strings.NewReader(body))
	if header {
		req.Header.Set(RequestHeader, "1")
	}
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestGuards(t *testing.T) {
	h, _ := newServer(t)
	if rec := do(h, "POST", "/api/apps", `{}`, false); rec.Code != http.StatusForbidden {
		t.Fatalf("missing header: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "http://evil.example.com/api/apps", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("rebinding host: %d", rec.Code)
	}
	if rec := do(h, "GET", "/api/health", "", false); rec.Code != 200 {
		t.Fatalf("health: %d", rec.Code)
	}
}

func TestUIServed(t *testing.T) {
	h, _ := newServer(t)
	rec := do(h, "GET", "/", "", false)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Metaflare") {
		t.Fatalf("ui: %d", rec.Code)
	}
}

func TestInstallListRemove(t *testing.T) {
	h, _ := newServer(t)
	rec := do(h, "POST", "/api/apps", `{"template":"wordpress","id":"blog","host":"blog.example.com"}`, true)
	if rec.Code != http.StatusCreated {
		t.Fatalf("install: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "db_password") {
		t.Fatal("secrets leaked in install response")
	}
	rec = do(h, "GET", "/api/apps", "", false)
	var apps []map[string]any
	json.Unmarshal(rec.Body.Bytes(), &apps)
	if len(apps) != 1 || apps[0]["state"] != "running" || strings.Contains(rec.Body.String(), "secrets") {
		t.Fatalf("list: %s", rec.Body)
	}
	if rec := do(h, "POST", "/api/apps", `{"template":"wordpress","id":"blog","host":"x.example.com"}`, true); rec.Code != 400 {
		t.Fatalf("duplicate: %d", rec.Code)
	}
	if rec := do(h, "DELETE", "/api/apps/blog", "", true); rec.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", rec.Code, rec.Body)
	}
}

func TestSettingsHideTokens(t *testing.T) {
	h, m := newServer(t)
	rec := do(h, "PUT", "/api/settings", `{"email":"me@example.com","cloudflareToken":"secret-token","httpsPort":8443}`, true)
	if rec.Code != 200 {
		t.Fatalf("put: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret-token") || !strings.Contains(rec.Body.String(), `"hasCloudflareToken":true`) {
		t.Fatalf("settings view: %s", rec.Body)
	}
	// Empty token keeps the stored one.
	do(h, "PUT", "/api/settings", `{"cloudflareToken":""}`, true)
	if m.Store.Get().Settings.CloudflareToken != "secret-token" {
		t.Fatal("token lost")
	}
	do(h, "PUT", "/api/settings", `{"clearCloudflareToken":true}`, true)
	if m.Store.Get().Settings.CloudflareToken != "" {
		t.Fatal("token not cleared")
	}
	if rec := do(h, "PUT", "/api/settings", `{"email":"nope"}`, true); rec.Code != 400 {
		t.Fatalf("bad email: %d", rec.Code)
	}
}

func TestBackupAndDoctor(t *testing.T) {
	h, _ := newServer(t)
	do(h, "POST", "/api/apps", `{"template":"static","id":"site","host":"site.localhost"}`, true)
	rec := do(h, "POST", "/api/apps/site/backup", "", true)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "site.tar.gz") {
		t.Fatalf("backup: %d %s", rec.Code, rec.Body)
	}
	if rec := do(h, "POST", "/api/apps/nope/backup", "", true); rec.Code != 400 {
		t.Fatalf("unknown app: %d", rec.Code)
	}
	rec = do(h, "GET", "/api/doctor", "", false)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "Container-Engine") {
		t.Fatalf("doctor: %d %s", rec.Code, rec.Body)
	}
}

func TestCatalogAndCredentials(t *testing.T) {
	h, _ := newServer(t)
	rec := do(h, "GET", "/api/catalog", "", false)
	if !strings.Contains(rec.Body.String(), `"id":"media"`) || !strings.Contains(rec.Body.String(), "Nextcloud") {
		t.Fatalf("catalog: %s", rec.Body)
	}
	do(h, "POST", "/api/apps", `{"template":"nextcloud","id":"cloud","host":"cloud.localhost"}`, true)
	rec = do(h, "GET", "/api/apps/cloud/credentials", "", false)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"value":"admin"`) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("credentials: %d %s", rec.Code, rec.Body)
	}
	rec = do(h, "GET", "/api/apps", "", false)
	if strings.Contains(rec.Body.String(), "admin_password") || !strings.Contains(rec.Body.String(), `"hasLogin":true`) {
		t.Fatalf("apps: %s", rec.Body)
	}
	if rec := do(h, "PUT", "/api/settings", `{"backupHour":25}`, true); rec.Code != 400 {
		t.Fatalf("bad hour: %d", rec.Code)
	}
}

func TestReachabilityAndUPnPSetting(t *testing.T) {
	h, m := newServer(t)
	rec := do(h, "GET", "/api/reachability", "", false)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"mode":"unknown"`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = do(h, "PUT", "/api/settings", `{"upnpForward":true}`, true)
	if rec.Code != 200 || !m.Store.Get().Settings.UPnPForward || !strings.Contains(rec.Body.String(), `"upnpForward":true`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
