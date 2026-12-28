package winsetup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

type call struct {
	name string
	args []string
}

type fakeRunner struct {
	calls   []call
	distros []string
	noWSL   bool
	// broken: provisioning leaves no metaflared behind.
	broken bool
}

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = append(b, byte(u), byte(u>>8))
	}
	return b
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, call{name, args})
	if name != "wsl.exe" {
		return nil, nil
	}
	switch args[0] {
	case "--status":
		if f.noWSL {
			return nil, errors.New("exit status 1")
		}
		return utf16le("Standardversion: 2\r\n"), nil
	case "--list":
		return utf16le(strings.Join(f.distros, "\r\n") + "\r\n"), nil
	case "--import":
		f.distros = append(f.distros, args[1])
	case "--distribution":
		if args[len(args)-2] == "-c" && f.broken {
			return nil, errors.New("exit status 1")
		}
		return []byte("fetch ...\nprovisioned: podman version 5.7.0, metaflared dev\n"), nil
	}
	return nil, nil
}

func (f *fakeRunner) has(name string, args ...string) bool {
	for _, c := range f.calls {
		if c.name == name && strings.Join(c.args, " ") == strings.Join(args, " ") {
			return true
		}
	}
	return false
}

func newSetup(t *testing.T, r *fakeRunner) (*Setup, *[]string) {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "metaflared-linux-amd64")
	os.WriteFile(bin, []byte("ELF"), 0o755)
	rootfs := []byte("fake rootfs")
	sum := sha256.Sum256(rootfs)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/x86_64/latest-releases.yaml":
			io.WriteString(w, `---
-
  title: "Standard"
  flavor: "alpine-standard"
  file: "alpine-standard-3.23.0-x86_64.iso"
  sha256: "`+strings.Repeat("a", 64)+`"
-
  title: "Mini root filesystem"
  flavor: "alpine-minirootfs"
  file: "alpine-minirootfs-3.23.0-x86_64.tar.gz"
  sha256: "`+hex.EncodeToString(sum[:])+`"
`)
		case "/x86_64/alpine-minirootfs-3.23.0-x86_64.tar.gz":
			w.Write(rootfs)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := AlpineMirror
	AlpineMirror = srv.URL
	t.Cleanup(func() { AlpineMirror = old })
	var elevated []string
	return &Setup{
		Run: r, HTTP: srv.Client(),
		InstallDir: filepath.Join(dir, "Metaflare"), HomeDir: dir,
		Exe: `C:\Program Files\Metaflare\metaflare.exe`, LinuxBinary: bin, Arch: "amd64",
		WindowsBuild: 22631,
		Elevated:     func(_ context.Context, s string) error { elevated = append(elevated, s); return nil },
		Confirm:      func(string) bool { return true },
		Logf:         t.Logf,
	}, &elevated
}

func TestInstallFresh(t *testing.T) {
	r := &fakeRunner{distros: []string{"Ubuntu"}}
	s, elevated := newSetup(t, r)
	if err := s.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(s.InstallDir, "wsl")
	if !r.has("wsl.exe", "--import", "metaflare", dir, filepath.Join(s.InstallDir, "alpine-minirootfs-3.23.0-x86_64.tar.gz"), "--version", "2") {
		t.Fatalf("no import: %+v", r.calls)
	}
	stage := linuxPath(filepath.Join(s.InstallDir, "stage"))
	if !r.has("wsl.exe", "--distribution", "metaflare", "--user", "root", "--exec", "/bin/sh", stage+"/provision.sh", stage+"/metaflared", stage+"/run.sh") {
		t.Fatalf("no provision: %+v", r.calls)
	}
	if b, _ := os.ReadFile(filepath.Join(s.InstallDir, "stage", "run.sh")); !strings.Contains(string(b), "metaflared -engine") {
		t.Fatal("run.sh not staged")
	}
	if cfg, _ := os.ReadFile(filepath.Join(s.HomeDir, ".wslconfig")); string(cfg) != "[wsl2]\nnetworkingMode=mirrored\n" {
		t.Fatalf(".wslconfig %q", cfg)
	}
	if !r.has("wsl.exe", "--shutdown") {
		t.Fatal("WSL not restarted after network change")
	}
	if len(*elevated) != 1 || !strings.Contains((*elevated)[0], HyperVCreatorID) || !strings.Contains((*elevated)[0], "-LocalPorts 80,443") {
		t.Fatalf("firewall %v", *elevated)
	}
	if !r.has("schtasks.exe", "/Create", "/F", "/TN", "Metaflare", "/SC", "ONLOGON", "/RL", "LIMITED", "/TR", `"C:\Program Files\Metaflare\metaflare.exe" run`) {
		t.Fatalf("no autostart: %+v", r.calls)
	}

	// Second run: no download, no import, no WSL restart.
	r.calls = nil
	if err := s.Install(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.calls {
		if c.name == "wsl.exe" && (c.args[0] == "--import" || c.args[0] == "--shutdown") {
			t.Fatalf("repeated %v", c.args)
		}
	}
}

func TestNoWSL(t *testing.T) {
	r := &fakeRunner{noWSL: true}
	s, elevated := newSetup(t, r)
	if err := s.Install(context.Background()); !errors.Is(err, ErrNoWSL) {
		t.Fatalf("got %v", err)
	}
	if len(*elevated) != 1 || (*elevated)[0] != "wsl.exe --install --no-distribution" {
		t.Fatalf("elevated %v", *elevated)
	}
}

func TestOldWindowsSkipsMirrored(t *testing.T) {
	s, _ := newSetup(t, &fakeRunner{})
	s.WindowsBuild = 19045
	if _, err := s.EnsureMirrored(); err == nil {
		t.Fatal("Windows 10 accepted")
	}
}

func TestSetMirrored(t *testing.T) {
	cases := []struct{ in, out string }{
		{"", "[wsl2]\nnetworkingMode=mirrored\n"},
		{"[wsl2]\nmemory=8GB\n", "[wsl2]\nnetworkingMode=mirrored\nmemory=8GB\n"},
		{"[wsl2]\r\nnetworkingMode=NAT\r\n", "[wsl2]\r\nnetworkingMode=mirrored\r\n"},
		{"[experimental]\nautoMemoryReclaim=gradual\n", "[experimental]\nautoMemoryReclaim=gradual\n\n[wsl2]\nnetworkingMode=mirrored\n"},
	}
	for _, c := range cases {
		if got, changed := setMirrored(c.in); got != c.out || !changed {
			t.Errorf("%q → %q", c.in, got)
		}
	}
	if _, changed := setMirrored("[WSL2]\nnetworkingmode = Mirrored\n"); changed {
		t.Error("already mirrored changed")
	}
}

func TestChecksumMismatch(t *testing.T) {
	s, _ := newSetup(t, &fakeRunner{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".yaml") {
			io.WriteString(w, "-\n  flavor: alpine-minirootfs\n  file: x.tar.gz\n  sha256: "+strings.Repeat("0", 64)+"\n")
			return
		}
		io.WriteString(w, "tampered")
	}))
	defer srv.Close()
	AlpineMirror = srv.URL
	s.HTTP = srv.Client()
	if _, err := s.DownloadRootFS(context.Background()); err == nil || !strings.Contains(err.Error(), "Prüfsumme") {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.InstallDir, "x.tar.gz")); err == nil {
		t.Fatal("bad download kept")
	}
}

func TestDecodeAndPaths(t *testing.T) {
	if decode(append([]byte{0xff, 0xfe}, utf16le("Ubuntu")...)) != "Ubuntu" || decode([]byte("plain")) != "plain" {
		t.Fatal("decode")
	}
	if linuxPath(`C:\Users\anna\AppData\Local\Metaflare\stage`) != "/mnt/c/Users/anna/AppData/Local/Metaflare/stage" {
		t.Fatal("linuxPath")
	}
}

func TestUninstall(t *testing.T) {
	r := &fakeRunner{distros: []string{"metaflare"}}
	s, elevated := newSetup(t, r)
	if err := s.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !r.has("wsl.exe", "--unregister", "metaflare") || !r.has("schtasks.exe", "/Delete", "/F", "/TN", "Metaflare") || (*elevated)[0] != RemoveFirewallScript {
		t.Fatalf("%+v %v", r.calls, *elevated)
	}
}

func TestReadyAndIncompleteProvision(t *testing.T) {
	r := &fakeRunner{distros: []string{"metaflare"}, broken: true}
	s, _ := newSetup(t, r)
	ctx := context.Background()
	if s.Ready(ctx) {
		t.Fatal("unprovisioned distribution reported ready")
	}
	if err := s.Provision(ctx); err == nil || !strings.Contains(err.Error(), "unvollständig") {
		t.Fatalf("got %v", err)
	}
	r.broken = false
	if !s.Ready(ctx) {
		t.Fatal("not ready")
	}
	if b, _ := os.ReadFile(filepath.Join(s.InstallDir, "stage", "metaflared")); string(b) != "ELF" {
		t.Fatal("binary not staged")
	}
}

func TestDiagnose(t *testing.T) {
	r := &fakeRunner{distros: []string{"metaflare"}}
	s, _ := newSetup(t, r)
	os.MkdirAll(s.InstallDir, 0o755)
	os.WriteFile(filepath.Join(s.InstallDir, "metaflare.log"), []byte("starte Kern\nKern beendet: exit status 2\n"), 0o644)
	os.WriteFile(filepath.Join(s.HomeDir, ".wslconfig"), []byte("[wsl2]\nnetworkingMode=mirrored\n"), 0o644)
	path, err := s.Diagnose(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	for _, want := range []string{"== Distributionen ==\nmetaflare", "networkingMode=mirrored", "Kern beendet: exit status 2", "== Kern in Linux ==", "Hyper-V-Firewall"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %q in\n%s", want, b)
		}
	}
	// The fake returns no JSON for the health check: core counts as down.
	if s.InsideHealthy(context.Background()) || !strings.Contains(s.Hint(context.Background()), "läuft in der Linux-Umgebung nicht") {
		t.Fatal("hint")
	}
}
