// Package proxy builds the Caddy configuration for all installed apps and
// pushes it to Caddy's admin API. One shared Caddy serves every app, each
// under its own host name, with automatic HTTPS.
package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// LetsEncryptStaging is the ACME directory for test certificates.
const LetsEncryptStaging = "https://acme-staging-v02.api.letsencrypt.org/directory"

// AdminListen is where Caddy's admin API listens inside its container. The
// core publishes it on 127.0.0.1 only.
const AdminListen = "0.0.0.0:2019"

// Route sends one host name to an app.
type Route struct {
	Host string `json:"host"`
	// Exactly one of Upstream ("container:port") or Root (a folder inside
	// the Caddy container) is set.
	Upstream    string `json:"upstream,omitempty"`
	Root        string `json:"root,omitempty"`
	WWWRedirect bool   `json:"wwwRedirect,omitempty"`
}

// Settings are global TLS options.
type Settings struct {
	Email string
	// Staging uses Let's Encrypt's staging CA (no rate limits, untrusted certs).
	Staging bool
	// LocalCerts makes Caddy issue certificates from its own internal CA.
	// For trying things out on a LAN or on localhost.
	LocalCerts bool
}

// Build returns the full Caddy JSON config.
func Build(routes []Route, s Settings) ([]byte, error) {
	sorted := append([]Route(nil), routes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Host < sorted[j].Host })

	var caddyRoutes []any
	for _, r := range sorted {
		if r.Host == "" || (r.Upstream == "") == (r.Root == "") {
			return nil, fmt.Errorf("route %q: need a host and exactly one of upstream or root", r.Host)
		}
		var final map[string]any
		if r.Upstream != "" {
			final = map[string]any{"handler": "reverse_proxy", "upstreams": []any{map[string]any{"dial": r.Upstream}}}
		} else {
			final = map[string]any{"handler": "file_server", "root": r.Root}
		}
		headers := map[string]any{
			"X-Content-Type-Options": []string{"nosniff"},
			"Referrer-Policy":        []string{"strict-origin-when-cross-origin"},
		}
		if !s.LocalCerts && !isLocal(r.Host) {
			headers["Strict-Transport-Security"] = []string{"max-age=31536000"}
		}
		caddyRoutes = append(caddyRoutes, map[string]any{
			"match": []any{map[string]any{"host": []string{r.Host}}},
			"handle": []any{
				map[string]any{"handler": "headers", "response": map[string]any{"set": headers, "delete": []string{"Server"}}},
				map[string]any{"handler": "encode", "encodings": map[string]any{"zstd": map[string]any{}, "gzip": map[string]any{}}},
				final,
			},
			"terminal": true,
		})
		if r.WWWRedirect {
			caddyRoutes = append(caddyRoutes, map[string]any{
				"match": []any{map[string]any{"host": []string{"www." + r.Host}}},
				"handle": []any{map[string]any{
					"handler":     "static_response",
					"status_code": 308,
					"headers":     map[string]any{"Location": []string{"https://" + r.Host + "{http.request.uri}"}},
				}},
				"terminal": true,
			})
		}
	}

	cfg := map[string]any{"admin": map[string]any{"listen": AdminListen}}
	apps := map[string]any{}
	if len(caddyRoutes) > 0 {
		apps["http"] = map[string]any{"servers": map[string]any{
			"metaflare": map[string]any{"listen": []string{":443"}, "routes": caddyRoutes},
		}}
	}
	var issuer map[string]any
	switch {
	case s.LocalCerts:
		issuer = map[string]any{"module": "internal"}
	case s.Email != "" || s.Staging:
		issuer = map[string]any{"module": "acme"}
		if s.Email != "" {
			issuer["email"] = s.Email
		}
		if s.Staging {
			issuer["ca"] = LetsEncryptStaging
		}
	}
	if issuer != nil {
		apps["tls"] = map[string]any{"automation": map[string]any{
			"policies": []any{map[string]any{"issuers": []any{issuer}}},
		}}
	}
	if len(apps) > 0 {
		cfg["apps"] = apps
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func isLocal(host string) bool {
	return host == "localhost" || strings.HasSuffix(host, ".localhost")
}

// Admin pushes configs to a running Caddy.
type Admin struct {
	URL string // e.g. http://127.0.0.1:2019
	HC  *http.Client
}

// Load replaces Caddy's running config. Caddy retries briefly while it is
// still starting.
func (a *Admin) Load(ctx context.Context, cfg []byte) error {
	hc := a.HC
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	var last error
	for attempt := 0; attempt < 10; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(a.URL, "/")+"/load", bytes.NewReader(cfg))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := hc.Do(req)
		if err == nil {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if resp.StatusCode < 300 {
				return nil
			}
			// A rejected config will not get better by retrying.
			return fmt.Errorf("caddy rejected config: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}
		last = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 300 * time.Millisecond):
		}
	}
	return fmt.Errorf("caddy admin API not reachable at %s: %w", a.URL, last)
}
