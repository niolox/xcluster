// Package upnp talks to the home router through UPnP IGD: it finds the
// router, asks for its WAN (internet-side) address and can forward ports.
//
// Comparing the router's WAN address with the public address seen from the
// internet is the most reliable way a device can tell whether it sits behind
// carrier-grade NAT, in which case port forwarding cannot work.
package upnp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrNoGateway means no UPnP router answered (UPnP off, or no IGD support).
var ErrNoGateway = errors.New("no UPnP router found (UPnP may be disabled in the router)")

var searchTargets = []string{
	"urn:schemas-upnp-org:device:InternetGatewayDevice:2",
	"urn:schemas-upnp-org:device:InternetGatewayDevice:1",
}

// Discover sends SSDP searches and returns the description URLs of the
// gateways that answered within the timeout.
func Discover(ctx context.Context, timeout time.Duration) ([]string, error) {
	conn, err := net.ListenPacket("udp4", ":0")
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	dst := &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}
	for _, st := range searchTargets {
		msg := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 2\r\nST: " + st + "\r\n\r\n"
		if _, err := conn.WriteTo([]byte(msg), dst); err != nil {
			return nil, err
		}
	}
	deadline := time.Now().Add(timeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)
	seen := map[string]bool{}
	var out []string
	buf := make([]byte, 2048)
	for {
		n, _, err := conn.ReadFrom(buf)
		if err != nil {
			break // deadline reached
		}
		if loc := parseLocation(buf[:n]); loc != "" && !seen[loc] {
			seen[loc] = true
			out = append(out, loc)
			// Further answers (IGD:1 and :2 of the same router, a second
			// router) arrive right after the first one.
			if len(out) == 1 {
				if short := time.Now().Add(300 * time.Millisecond); short.Before(deadline) {
					_ = conn.SetReadDeadline(short)
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, ErrNoGateway
	}
	return out, nil
}

func parseLocation(resp []byte) string {
	r, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(resp)), nil)
	if err != nil {
		return ""
	}
	r.Body.Close()
	st := r.Header.Get("ST")
	if st != "" && !strings.Contains(st, "InternetGatewayDevice") {
		return ""
	}
	return r.Header.Get("Location")
}

// Gateway is a router's WAN connection service.
type Gateway struct {
	ControlURL  string
	ServiceType string
	// LocalIP is this device's address as the router sees it.
	LocalIP string
	HC      *http.Client
}

type device struct {
	Services []struct {
		ServiceType string `xml:"serviceType"`
		ControlURL  string `xml:"controlURL"`
	} `xml:"serviceList>service"`
	Devices []device `xml:"deviceList>device"`
}

type root struct {
	URLBase string `xml:"URLBase"`
	Device  device `xml:"device"`
}

func findService(d device) (typ, ctl string) {
	for _, s := range d.Services {
		if strings.Contains(s.ServiceType, ":WANIPConnection:") || strings.Contains(s.ServiceType, ":WANPPPConnection:") {
			return s.ServiceType, s.ControlURL
		}
	}
	for _, sub := range d.Devices {
		if t, c := findService(sub); t != "" {
			return t, c
		}
	}
	return "", ""
}

// Load reads a gateway description and returns its WAN connection service.
func Load(ctx context.Context, location string, hc *http.Client) (*Gateway, error) {
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var r root
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&r); err != nil {
		return nil, fmt.Errorf("router description %s: %w", location, err)
	}
	typ, ctl := findService(r.Device)
	if typ == "" {
		return nil, fmt.Errorf("router at %s offers no WAN connection service", location)
	}
	base := location
	if r.URLBase != "" {
		base = r.URLBase
	}
	b, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	c, err := url.Parse(ctl)
	if err != nil {
		return nil, err
	}
	g := &Gateway{ControlURL: b.ResolveReference(c).String(), ServiceType: typ, HC: hc}
	// The local address on the route to the router is the one to forward to.
	if conn, err := net.Dial("udp4", b.Host); err == nil {
		g.LocalIP = conn.LocalAddr().(*net.UDPAddr).IP.String()
		conn.Close()
	} else if host, _, err := net.SplitHostPort(b.Host); err == nil {
		if conn, err := net.Dial("udp4", net.JoinHostPort(host, "1900")); err == nil {
			g.LocalIP = conn.LocalAddr().(*net.UDPAddr).IP.String()
			conn.Close()
		}
	}
	return g, nil
}

// Find discovers the first usable gateway.
func Find(ctx context.Context) (*Gateway, error) {
	locs, err := Discover(ctx, 3*time.Second)
	if err != nil {
		return nil, err
	}
	var errs []error
	for _, l := range locs {
		g, err := Load(ctx, l, nil)
		if err == nil {
			return g, nil
		}
		errs = append(errs, err)
	}
	return nil, errors.Join(errs...)
}

func (g *Gateway) soap(ctx context.Context, action string, args [][2]string) ([]byte, error) {
	var body strings.Builder
	body.WriteString(`<?xml version="1.0"?><s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" s:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>`)
	fmt.Fprintf(&body, `<u:%s xmlns:u="%s">`, action, g.ServiceType)
	for _, a := range args {
		fmt.Fprintf(&body, "<%s>", a[0])
		_ = xml.EscapeText(&body, []byte(a[1]))
		fmt.Fprintf(&body, "</%s>", a[0])
	}
	fmt.Fprintf(&body, `</u:%s></s:Body></s:Envelope>`, action)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.ControlURL, strings.NewReader(body.String()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", `text/xml; charset="utf-8"`)
	req.Header.Set("SOAPAction", `"`+g.ServiceType+"#"+action+`"`)
	hc := g.HC
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		var fault struct {
			Code string `xml:"Body>Fault>detail>UPnPError>errorCode"`
			Desc string `xml:"Body>Fault>detail>UPnPError>errorDescription"`
		}
		_ = xml.Unmarshal(b, &fault)
		if fault.Code != "" {
			return nil, fmt.Errorf("router refused %s: %s %s", action, fault.Code, fault.Desc)
		}
		return nil, fmt.Errorf("router refused %s: HTTP %d", action, resp.StatusCode)
	}
	return b, nil
}

// ExternalIP returns the router's WAN address.
func (g *Gateway) ExternalIP(ctx context.Context) (string, error) {
	b, err := g.soap(ctx, "GetExternalIPAddress", nil)
	if err != nil {
		return "", err
	}
	var r struct {
		IP string `xml:"Body>GetExternalIPAddressResponse>NewExternalIPAddress"`
	}
	if err := xml.Unmarshal(b, &r); err != nil {
		return "", err
	}
	if net.ParseIP(strings.TrimSpace(r.IP)) == nil {
		return "", fmt.Errorf("router returned no WAN address (%q)", r.IP)
	}
	return strings.TrimSpace(r.IP), nil
}

// AddPortMapping forwards external port ext to this device's port internal.
// lease is how long the router keeps it (0 = until reboot; many routers
// only accept 0 or require renewals, so callers renew periodically).
func (g *Gateway) AddPortMapping(ctx context.Context, proto string, ext, internal int, desc string, lease time.Duration) error {
	if g.LocalIP == "" {
		return errors.New("local address towards the router unknown")
	}
	_, err := g.soap(ctx, "AddPortMapping", [][2]string{
		{"NewRemoteHost", ""},
		{"NewExternalPort", fmt.Sprint(ext)},
		{"NewProtocol", strings.ToUpper(proto)},
		{"NewInternalPort", fmt.Sprint(internal)},
		{"NewInternalClient", g.LocalIP},
		{"NewEnabled", "1"},
		{"NewPortMappingDescription", desc},
		{"NewLeaseDuration", fmt.Sprint(int(lease.Seconds()))},
	})
	return err
}

// DeletePortMapping removes a forward.
func (g *Gateway) DeletePortMapping(ctx context.Context, proto string, ext int) error {
	_, err := g.soap(ctx, "DeletePortMapping", [][2]string{
		{"NewRemoteHost", ""},
		{"NewExternalPort", fmt.Sprint(ext)},
		{"NewProtocol", strings.ToUpper(proto)},
	})
	return err
}
