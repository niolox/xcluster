package manager

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/niolox/xcluster/core/internal/store"
)

type fakeRouter struct {
	wan      string
	maps     map[int]int
	leases   []time.Duration
	permOnly bool
	fail     error
}

func (f *fakeRouter) ExternalIP(context.Context) (string, error) { return f.wan, nil }
func (f *fakeRouter) AddPortMapping(_ context.Context, _ string, ext, internal int, _ string, lease time.Duration) error {
	if f.fail != nil {
		return f.fail
	}
	f.leases = append(f.leases, lease)
	if f.permOnly && lease != 0 {
		return fmt.Errorf("router refused AddPortMapping: 725 OnlyPermanentLeasesSupported")
	}
	f.maps[ext] = internal
	return nil
}
func (f *fakeRouter) DeletePortMapping(_ context.Context, _ string, ext int) error {
	delete(f.maps, ext)
	return nil
}

func withRouter(m *Manager, r *fakeRouter) {
	m.FindRouter = func(context.Context) (Router, error) { return r, nil }
}

func TestReachabilityModes(t *testing.T) {
	cases := []struct {
		name, v4, v6, wan string
		router            bool
		want              string
	}{
		{"direct", "203.0.113.7", "", "203.0.113.7", true, ModeDirect},
		{"cgnat router", "203.0.113.7", "", "100.72.1.9", true, ModeTunnel},
		{"double nat", "203.0.113.7", "", "192.168.0.20", true, ModeTunnel},
		{"other public", "203.0.113.7", "", "198.51.100.3", true, ModeTunnel},
		{"ds-lite", "", "2001:db8::1", "", false, ModeTunnel},
		{"cgnat public", "100.70.1.1", "", "", false, ModeTunnel},
		{"no upnp", "203.0.113.7", "", "", false, ModeUnknown},
		{"offline", "", "", "", false, ModeUnknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, _, _ := newTest(t)
			m.IPs = fakeIPs{v4: c.v4, v6: c.v6}
			if c.router {
				withRouter(m, &fakeRouter{wan: c.wan, maps: map[int]int{}})
			}
			r := m.Reachability(context.Background())
			if r.Mode != c.want || r.Message == "" || r.UPnP != c.router {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestForwardPorts(t *testing.T) {
	m, _, _ := newTest(t)
	ctx := context.Background()
	m.IPs = fakeIPs{v4: "203.0.113.7"}
	r := &fakeRouter{wan: "203.0.113.7", maps: map[int]int{}, permOnly: true}
	withRouter(m, r)
	s := m.Store.Get().Settings
	s.UPnPForward, s.HTTPPort, s.HTTPSPort = true, 8080, 8443
	if err := m.UpdateSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if r.maps[80] != 8080 || r.maps[443] != 8443 {
		t.Fatalf("maps %v", r.maps)
	}
	if r.leases[0] != ForwardLease || r.leases[1] != 0 {
		t.Fatalf("expected retry with permanent lease, got %v", r.leases)
	}
	if !m.Reachability(ctx).Forwarded || statusOf(m.Doctor(ctx), "Portfreigabe") != "ok" {
		t.Fatal("forward not reported")
	}
	s.UPnPForward = false
	if err := m.UpdateSettings(ctx, s); err != nil || len(r.maps) != 0 {
		t.Fatalf("remove: %v %v", err, r.maps)
	}

	// A refusing router must not block saving settings, but shows in Doctor.
	r.fail = errors.New("router refused AddPortMapping: 606 Action not authorized")
	s.UPnPForward = true
	if err := m.UpdateSettings(ctx, s); err != nil {
		t.Fatal(err)
	}
	if statusOf(m.Doctor(ctx), "Portfreigabe") != "fail" {
		t.Fatal("failure not reported")
	}

	// Tunnel mode forwards nothing.
	r.fail = nil
	m.Store.Update(func(st *store.State) error { st.Settings.TunnelToken = "tok"; return nil })
	m.fwd = forwardState{}
	ctx2, cancel := context.WithCancel(ctx)
	cancel()
	m.RunPortForward(ctx2, t.Logf)
	if m.Reachability(ctx).Forwarded {
		t.Fatal("forwarded in tunnel mode")
	}
}
