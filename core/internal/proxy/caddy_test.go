package proxy

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBuildRoutes(t *testing.T) {
	cfg, err := Build([]Route{
		{Host: "blog.example.com", Upstream: "mf-blog-wordpress:80", WWWRedirect: true},
		{Host: "site.example.com", Root: "/srv/sites/site"},
	}, Settings{Email: "me@example.com", Staging: true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	for _, want := range []string{
		`"dial": "mf-blog-wordpress:80"`,
		`"root": "/srv/sites/site"`,
		`"www.blog.example.com"`,
		`"https://blog.example.com{http.request.uri}"`,
		`"email": "me@example.com"`,
		LetsEncryptStaging,
		`Strict-Transport-Security`,
		`"listen": "0.0.0.0:2019"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("config lacks %s", want)
		}
	}
	var parsed map[string]any
	if err := json.Unmarshal(cfg, &parsed); err != nil {
		t.Fatal(err)
	}
}

func TestBuildLocal(t *testing.T) {
	cfg, err := Build([]Route{{Host: "blog.localhost", Upstream: "x:80"}}, Settings{LocalCerts: true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(cfg)
	if !strings.Contains(s, `"module": "internal"`) || strings.Contains(s, "Strict-Transport-Security") {
		t.Fatalf("local config wrong:\n%s", s)
	}
}

func TestBuildEmptyHasOnlyAdmin(t *testing.T) {
	cfg, _ := Build(nil, Settings{})
	if strings.Contains(string(cfg), `"http"`) {
		t.Fatalf("empty config should not define servers: %s", cfg)
	}
}

func TestBuildRejectsBadRoute(t *testing.T) {
	if _, err := Build([]Route{{Host: "a.example.com", Upstream: "x:1", Root: "/y"}}, Settings{}); err == nil {
		t.Fatal("expected error")
	}
}

func TestAdminLoad(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/load" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	}))
	defer srv.Close()
	if err := (&Admin{URL: srv.URL}).Load(context.Background(), []byte(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if got != `{"a":1}` {
		t.Fatalf("got %q", got)
	}
}

func TestAdminLoadRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"bad"}`, http.StatusBadRequest)
	}))
	defer srv.Close()
	err := (&Admin{URL: srv.URL}).Load(context.Background(), []byte(`{}`))
	if err == nil || !strings.Contains(err.Error(), "rejected") {
		t.Fatalf("got %v", err)
	}
}
