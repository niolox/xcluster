// Package dns finds the device's public IP addresses and keeps A/AAAA records
// at Cloudflare pointing at them (DynDNS).
package dns

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// IPFinder asks public "what is my IP" services.
type IPFinder struct {
	V4URL string // default https://api.ipify.org
	V6URL string // default https://api6.ipify.org
	HC    *http.Client
}

// PublicIPs returns the public IPv4 and IPv6 address. Either may be empty
// when the device has no such connectivity; an error only when both fail.
func (f *IPFinder) PublicIPs(ctx context.Context) (v4, v6 string, err error) {
	hc := f.HC
	if hc == nil {
		hc = &http.Client{Timeout: 8 * time.Second}
	}
	v4u, v6u := f.V4URL, f.V6URL
	if v4u == "" {
		v4u = "https://api.ipify.org"
	}
	if v6u == "" {
		v6u = "https://api6.ipify.org"
	}
	v4, err4 := fetchIP(ctx, hc, v4u, false)
	v6, err6 := fetchIP(ctx, hc, v6u, true)
	if err4 != nil && err6 != nil {
		return "", "", fmt.Errorf("no public IP found: %v; %v", err4, err6)
	}
	return v4, v6, nil
}

func fetchIP(ctx context.Context, hc *http.Client, u string, want6 bool) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 128))
	ip := net.ParseIP(strings.TrimSpace(string(b)))
	if ip == nil || (ip.To4() == nil) != want6 {
		return "", fmt.Errorf("%s returned %q", u, strings.TrimSpace(string(b)))
	}
	return ip.String(), nil
}

// IsCGNAT reports whether ip lies in the shared address space 100.64.0.0/10
// that carriers use for CGNAT. Seeing it on the router's WAN side means port
// forwarding cannot work and a tunnel is needed.
func IsCGNAT(ip string) bool {
	p := net.ParseIP(ip)
	_, cgnat, _ := net.ParseCIDR("100.64.0.0/10")
	return p != nil && cgnat.Contains(p)
}

// Cloudflare manages DNS records through the Cloudflare v4 API.
type Cloudflare struct {
	Token   string
	BaseURL string // default https://api.cloudflare.com/client/v4
	HC      *http.Client
}

type cfResponse struct {
	Success bool                       `json:"success"`
	Errors  []struct{ Message string } `json:"errors"`
	Result  json.RawMessage            `json:"result"`
}

func (c *Cloudflare) call(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	base := c.BaseURL
	if base == "" {
		base = "https://api.cloudflare.com/client/v4"
	}
	hc := c.HC
	if hc == nil {
		hc = &http.Client{Timeout: 15 * time.Second}
	}
	u := strings.TrimRight(base, "/") + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("cloudflare %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	var r cfResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return fmt.Errorf("cloudflare %s %s: HTTP %d, unreadable answer", method, path, resp.StatusCode)
	}
	if !r.Success {
		msgs := make([]string, 0, len(r.Errors))
		for _, e := range r.Errors {
			msgs = append(msgs, e.Message)
		}
		return fmt.Errorf("cloudflare %s %s: %s", method, path, strings.Join(msgs, "; "))
	}
	if out != nil {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

// ZoneFor finds the zone that contains host by trying its parent domains,
// longest first (blog.example.co.uk → example.co.uk → co.uk).
func (c *Cloudflare) ZoneFor(ctx context.Context, host string) (id, name string, err error) {
	labels := strings.Split(strings.TrimSuffix(host, "."), ".")
	for i := 0; i < len(labels)-1; i++ {
		candidate := strings.Join(labels[i:], ".")
		var zones []struct{ ID, Name string }
		if err := c.call(ctx, http.MethodGet, "/zones", url.Values{"name": {candidate}}, nil, &zones); err != nil {
			return "", "", err
		}
		if len(zones) > 0 {
			return zones[0].ID, zones[0].Name, nil
		}
	}
	return "", "", fmt.Errorf("no Cloudflare zone found for %s (is the domain in this Cloudflare account, and may the token read it?)", host)
}

// Upsert makes sure host has exactly the given record content for typ
// ("A" or "AAAA"). It creates the record or updates the first existing one.
// Records are not proxied: Caddy at home terminates TLS.
func (c *Cloudflare) Upsert(ctx context.Context, zoneID, host, typ, content string) (changed bool, err error) {
	var recs []struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	path := "/zones/" + url.PathEscape(zoneID) + "/dns_records"
	if err := c.call(ctx, http.MethodGet, path, url.Values{"type": {typ}, "name": {host}}, nil, &recs); err != nil {
		return false, err
	}
	body := map[string]any{"type": typ, "name": host, "content": content, "ttl": 300, "proxied": false}
	if len(recs) == 0 {
		return true, c.call(ctx, http.MethodPost, path, nil, body, nil)
	}
	if recs[0].Content == content {
		return false, nil
	}
	return true, c.call(ctx, http.MethodPut, path+"/"+url.PathEscape(recs[0].ID), nil, body, nil)
}
