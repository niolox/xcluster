package dns

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIsCGNAT(t *testing.T) {
	for ip, want := range map[string]bool{"100.64.0.1": true, "100.127.255.254": true, "100.128.0.1": false, "203.0.113.5": false, "": false} {
		if IsCGNAT(ip) != want {
			t.Errorf("%s: want %v", ip, want)
		}
	}
}

func TestPublicIPs(t *testing.T) {
	v4 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "203.0.113.7\n") }))
	defer v4.Close()
	v6 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "down", 503) }))
	defer v6.Close()
	a, b, err := (&IPFinder{V4URL: v4.URL, V6URL: v6.URL}).PublicIPs(context.Background())
	if err != nil || a != "203.0.113.7" || b != "" {
		t.Fatalf("a=%q b=%q err=%v", a, b, err)
	}
}

// fakeCF is a tiny Cloudflare API with one zone.
type fakeCF struct {
	records map[string]map[string]string // name → type → content
	calls   []string
}

func (f *fakeCF) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	ok := func(result any) {
		json.NewEncoder(w).Encode(map[string]any{"success": true, "result": result})
	}
	if r.Header.Get("Authorization") != "Bearer tok" {
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []map[string]string{{"message": "Invalid token"}}})
		return
	}
	switch {
	case r.URL.Path == "/zones":
		if r.URL.Query().Get("name") == "example.com" {
			ok([]map[string]string{{"id": "z1", "name": "example.com"}})
		} else {
			ok([]any{})
		}
	case r.URL.Path == "/zones/z1/dns_records" && r.Method == http.MethodGet:
		name, typ := r.URL.Query().Get("name"), r.URL.Query().Get("type")
		if c, found := f.records[name][typ]; found {
			ok([]map[string]string{{"id": "r1", "content": c}})
		} else {
			ok([]any{})
		}
	case strings.HasPrefix(r.URL.Path, "/zones/z1/dns_records"):
		var b struct{ Type, Name, Content string }
		json.NewDecoder(r.Body).Decode(&b)
		if f.records[b.Name] == nil {
			f.records[b.Name] = map[string]string{}
		}
		f.records[b.Name][b.Type] = b.Content
		ok(map[string]string{"id": "r1"})
	default:
		http.NotFound(w, r)
	}
}

func TestCloudflareUpsert(t *testing.T) {
	f := &fakeCF{records: map[string]map[string]string{}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	cf := &Cloudflare{Token: "tok", BaseURL: srv.URL}
	ctx := context.Background()

	zone, name, err := cf.ZoneFor(ctx, "blog.example.com")
	if err != nil || zone != "z1" || name != "example.com" {
		t.Fatalf("zone=%q name=%q err=%v", zone, name, err)
	}
	if changed, err := cf.Upsert(ctx, zone, "blog.example.com", "A", "203.0.113.7"); err != nil || !changed {
		t.Fatalf("create: changed=%v err=%v", changed, err)
	}
	if changed, err := cf.Upsert(ctx, zone, "blog.example.com", "A", "203.0.113.7"); err != nil || changed {
		t.Fatalf("same: changed=%v err=%v", changed, err)
	}
	if changed, err := cf.Upsert(ctx, zone, "blog.example.com", "A", "203.0.113.8"); err != nil || !changed {
		t.Fatalf("update: changed=%v err=%v", changed, err)
	}
	if f.records["blog.example.com"]["A"] != "203.0.113.8" {
		t.Fatalf("records: %v", f.records)
	}
	if f.calls[len(f.calls)-1] != "PUT /zones/z1/dns_records/r1" {
		t.Fatalf("last call %s", f.calls[len(f.calls)-1])
	}
}

func TestCloudflareErrors(t *testing.T) {
	srv := httptest.NewServer(&fakeCF{records: map[string]map[string]string{}})
	defer srv.Close()
	_, _, err := (&Cloudflare{Token: "wrong", BaseURL: srv.URL}).ZoneFor(context.Background(), "a.example.com")
	if err == nil || !strings.Contains(err.Error(), "Invalid token") {
		t.Fatalf("got %v", err)
	}
	_, _, err = (&Cloudflare{Token: "tok", BaseURL: srv.URL}).ZoneFor(context.Background(), "a.other.org")
	if err == nil || !strings.Contains(err.Error(), "no Cloudflare zone") {
		t.Fatalf("got %v", err)
	}
}
