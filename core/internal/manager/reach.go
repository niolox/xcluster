package manager

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/niolox/xcluster/core/internal/dns"
	"github.com/niolox/xcluster/core/internal/upnp"
)

// Router is the home router as seen through UPnP IGD.
type Router interface {
	ExternalIP(ctx context.Context) (string, error)
	AddPortMapping(ctx context.Context, proto string, ext, internal int, desc string, lease time.Duration) error
	DeletePortMapping(ctx context.Context, proto string, ext int) error
}

// FindUPnP is the default router lookup.
func FindUPnP(ctx context.Context) (Router, error) {
	g, err := upnp.Find(ctx)
	if err != nil {
		return nil, err
	}
	return g, nil
}

// Reachability modes.
const (
	ModeDirect  = "direct"  // public IPv4 on the router: port forwarding works
	ModeTunnel  = "tunnel"  // CGNAT, DS-Lite or double NAT: use the tunnel
	ModeUnknown = "unknown" // router not queryable; user has to check
)

// Reachability is the result of comparing the router's WAN address with the
// address the internet sees.
type Reachability struct {
	Mode       string `json:"mode"`
	PublicIPv4 string `json:"publicIPv4,omitempty"`
	PublicIPv6 string `json:"publicIPv6,omitempty"`
	RouterWAN  string `json:"routerWAN,omitempty"`
	UPnP       bool   `json:"upnp"`
	// Forwarded reports whether the core keeps 80/443 forwarded via UPnP.
	Forwarded  bool   `json:"forwarded,omitempty"`
	ForwardErr string `json:"forwardError,omitempty"`
	// TunnelActive is true when a tunnel token is configured.
	TunnelActive bool   `json:"tunnelActive,omitempty"`
	Message      string `json:"message"`
}

// forwardState remembers the last UPnP forwarding attempt.
type forwardState struct {
	mu  sync.Mutex
	ok  bool
	err string
}

func (m *Manager) router(ctx context.Context) (Router, error) {
	if m.FindRouter == nil {
		return nil, upnp.ErrNoGateway
	}
	return m.FindRouter(ctx)
}

// Reachability finds out whether the device can be reached through port
// forwarding or needs the tunnel.
func (m *Manager) Reachability(ctx context.Context) Reachability {
	st := m.Store.Get()
	r := Reachability{TunnelActive: st.Settings.TunnelToken != ""}
	var ipErr error
	if m.IPs != nil {
		r.PublicIPv4, r.PublicIPv6, ipErr = m.IPs.PublicIPs(ctx)
	}
	if rt, err := m.router(ctx); err == nil {
		r.UPnP = true
		if wan, err := rt.ExternalIP(ctx); err == nil {
			r.RouterWAN = wan
		}
	}
	m.fwd.mu.Lock()
	r.Forwarded, r.ForwardErr = m.fwd.ok, m.fwd.err
	m.fwd.mu.Unlock()
	r.Mode, r.Message = classify(r, ipErr)
	return r
}

func classify(r Reachability, ipErr error) (mode, msg string) {
	switch {
	case r.PublicIPv4 == "" && r.PublicIPv6 == "":
		if ipErr != nil {
			return ModeUnknown, "Öffentliche IP nicht ermittelbar (keine Internetverbindung?): " + ipErr.Error()
		}
		return ModeUnknown, "Öffentliche IP nicht ermittelbar."
	case r.PublicIPv4 == "":
		return ModeTunnel, "Nur IPv6 erreichbar (z. B. DS-Lite). Besucher mit IPv4 kommen nicht durch: Cloudflare-Tunnel nutzen."
	case dns.IsCGNAT(r.PublicIPv4):
		return ModeTunnel, "Die öffentliche IP " + r.PublicIPv4 + " liegt im CGNAT-Bereich: Cloudflare-Tunnel nutzen."
	case r.RouterWAN == "":
		if r.UPnP {
			return ModeUnknown, "Der Router antwortet per UPnP, nennt aber seine WAN-IP nicht. Prüfe im Router, ob sie " + r.PublicIPv4 + " ist."
		}
		return ModeUnknown, "Router per UPnP nicht erreichbar. Prüfe im Router, ob die WAN-IP " + r.PublicIPv4 + " ist; weicht sie ab, Cloudflare-Tunnel nutzen."
	case sameIP(r.RouterWAN, r.PublicIPv4):
		return ModeDirect, "Der Router hat die öffentliche IP " + r.PublicIPv4 + ": Portfreigabe für 80 und 443 funktioniert."
	case dns.IsCGNAT(r.RouterWAN):
		return ModeTunnel, "Der Router hat die WAN-IP " + r.RouterWAN + " (CGNAT des Anbieters), nach außen sichtbar ist " + r.PublicIPv4 + ". Portfreigaben funktionieren nicht: Cloudflare-Tunnel nutzen."
	case isPrivate(r.RouterWAN):
		return ModeTunnel, "Der Router hängt hinter einem weiteren Router (WAN-IP " + r.RouterWAN + "). Freigaben wären in beiden Routern nötig; einfacher ist der Cloudflare-Tunnel."
	default:
		return ModeTunnel, "Router-WAN-IP " + r.RouterWAN + " und öffentliche IP " + r.PublicIPv4 + " weichen ab. Wahrscheinlich CGNAT: Cloudflare-Tunnel nutzen."
	}
}

func sameIP(a, b string) bool { return net.ParseIP(a).Equal(net.ParseIP(b)) }

func isPrivate(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

// ForwardLease is how long a UPnP mapping lives; RunPortForward renews it at
// half that interval.
var ForwardLease = time.Hour

const forwardDesc = "metaflare"

// ForwardPorts asks the router to forward 80 and 443 to Caddy's ports.
func (m *Manager) ForwardPorts(ctx context.Context) error {
	s := m.Store.Get().Settings.WithDefaults()
	rt, err := m.router(ctx)
	if err == nil {
		for _, p := range [][2]int{{80, s.HTTPPort}, {443, s.HTTPSPort}} {
			if err = addMapping(ctx, rt, p[0], p[1]); err != nil {
				break
			}
		}
	}
	m.fwd.mu.Lock()
	m.fwd.ok, m.fwd.err = err == nil, ""
	if err != nil {
		m.fwd.err = err.Error()
	}
	m.fwd.mu.Unlock()
	return err
}

func addMapping(ctx context.Context, rt Router, ext, internal int) error {
	err := rt.AddPortMapping(ctx, "tcp", ext, internal, forwardDesc, ForwardLease)
	// 725 OnlyPermanentLeasesSupported: retry with an unlimited lease.
	if err != nil && strings.Contains(err.Error(), "725") {
		err = rt.AddPortMapping(ctx, "tcp", ext, internal, forwardDesc, 0)
	}
	if err != nil {
		return fmt.Errorf("Port %d: %w", ext, err)
	}
	return nil
}

// RemoveForwards deletes the UPnP mappings (when the setting is turned off).
func (m *Manager) RemoveForwards(ctx context.Context) error {
	rt, err := m.router(ctx)
	if err != nil {
		return err
	}
	m.fwd.mu.Lock()
	m.fwd.ok, m.fwd.err = false, ""
	m.fwd.mu.Unlock()
	return errors.Join(rt.DeletePortMapping(ctx, "tcp", 80), rt.DeletePortMapping(ctx, "tcp", 443))
}

// RunPortForward keeps the UPnP mappings alive while the setting is on.
// Nothing is forwarded in tunnel mode.
func (m *Manager) RunPortForward(ctx context.Context, logf func(string, ...any)) {
	interval := ForwardLease / 2
	if interval <= 0 {
		interval = 30 * time.Minute
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		s := m.Store.Get().Settings
		if s.UPnPForward && s.TunnelToken == "" {
			if err := m.ForwardPorts(ctx); err != nil {
				logf("upnp: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
