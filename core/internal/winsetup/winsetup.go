// Package winsetup sets up Metaflare on Windows: a dedicated WSL2
// distribution (Alpine) with Podman and metaflared, networking so that apps
// are reachable from the LAN, firewall rules and autostart.
//
// All Windows commands go through a Runner, so the logic is tested on any
// platform; cmd/metaflare-win supplies the real one.
package winsetup

import (
	"bufio"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

//go:embed assets/provision.sh
var provisionScript string

//go:embed assets/run.sh
var runScript string

// RunScript is the start script inside the distribution.
const RunScript = "/usr/local/lib/metaflare/run.sh"

// HyperVCreatorID identifies WSL for the Hyper-V firewall (Microsoft docs).
const HyperVCreatorID = "{40E0AC32-46A5-438A-A0B2-2B479E8F2E90}"

// MirroredMinBuild is Windows 11 22H2, the first build with mirrored
// networking.
const MirroredMinBuild = 22621

// AlpineMirror serves the root file system of the distribution.
var AlpineMirror = "https://dl-cdn.alpinelinux.org/alpine/latest-stable/releases"

// Runner runs a Windows program and returns its output.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Setup holds what the steps need.
type Setup struct {
	Run    Runner
	HTTP   *http.Client
	Distro string // WSL distribution name, default "metaflare"
	// InstallDir holds the distribution's disk and downloads
	// (%LOCALAPPDATA%\Metaflare).
	InstallDir string
	// HomeDir is %USERPROFILE% (location of .wslconfig).
	HomeDir string
	// Exe is the path of metaflare.exe (for autostart); LinuxBinary the
	// metaflared Linux binary shipped next to it.
	Exe         string
	LinuxBinary string
	Arch        string // "amd64" or "arm64"
	// WindowsBuild is the OS build number (0 = unknown).
	WindowsBuild int
	HTTPPort     int
	HTTPSPort    int
	// Elevated runs a PowerShell script with administrator rights (UAC).
	Elevated func(ctx context.Context, script string) error
	// Confirm asks the user a yes/no question.
	Confirm func(question string) bool
	Logf    func(format string, a ...any)
}

func (s *Setup) distro() string {
	if s.Distro == "" {
		return "metaflare"
	}
	return s.Distro
}

func (s *Setup) logf(format string, a ...any) {
	if s.Logf != nil {
		s.Logf(format, a...)
	}
}

// ErrNoWSL means WSL is not installed; the user has to install it and
// restart Windows.
var ErrNoWSL = errors.New("WSL ist nicht installiert")

// decode turns wsl.exe output (UTF-16LE unless WSL_UTF8=1) into a string.
func decode(b []byte) string {
	if len(b) >= 2 && (b[1] == 0 || (b[0] == 0xff && b[1] == 0xfe)) {
		if b[0] == 0xff && b[1] == 0xfe {
			b = b[2:]
		}
		u := make([]uint16, len(b)/2)
		for i := range u {
			u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
		}
		return string(utf16.Decode(u))
	}
	return string(b)
}

func (s *Setup) wsl(ctx context.Context, args ...string) (string, error) {
	out, err := s.Run.Run(ctx, "wsl.exe", args...)
	text := strings.TrimSpace(strings.ReplaceAll(decode(out), "\r", ""))
	if err != nil {
		if text != "" {
			return text, fmt.Errorf("wsl %s: %w: %s", strings.Join(args, " "), err, text)
		}
		return text, fmt.Errorf("wsl %s: %w", strings.Join(args, " "), err)
	}
	return text, nil
}

// CheckWSL makes sure WSL 2 is installed. If it is not and the user agrees,
// it starts the installation (administrator rights, restart needed) and
// returns ErrNoWSL.
func (s *Setup) CheckWSL(ctx context.Context) error {
	if _, err := s.wsl(ctx, "--status"); err == nil {
		_, _ = s.wsl(ctx, "--set-default-version", "2")
		return nil
	}
	if s.Confirm != nil && s.Elevated != nil && s.Confirm("WSL (Windows-Subsystem für Linux) fehlt. Jetzt installieren? Danach ist ein Neustart von Windows nötig.") {
		if err := s.Elevated(ctx, "wsl.exe --install --no-distribution"); err != nil {
			return fmt.Errorf("WSL-Installation: %w", err)
		}
		s.logf("WSL wird installiert. Bitte Windows neu starten und Metaflare danach erneut öffnen.")
	} else {
		s.logf("Bitte in einer Eingabeaufforderung als Administrator ausführen: wsl --install --no-distribution, danach Windows neu starten.")
	}
	return ErrNoWSL
}

// DistroExists reports whether the Metaflare distribution is registered.
func (s *Setup) DistroExists(ctx context.Context) (bool, error) {
	out, err := s.wsl(ctx, "--list", "--quiet")
	if err != nil {
		// Without any distribution, older WSL versions exit with an error.
		if strings.Contains(strings.ToLower(out), "no installed distributions") || strings.Contains(out, "keine installierten Distributionen") {
			return false, nil
		}
		return false, err
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.EqualFold(strings.TrimSpace(l), s.distro()) {
			return true, nil
		}
	}
	return false, nil
}

func alpineArch(goarch string) string {
	if goarch == "arm64" {
		return "aarch64"
	}
	return "x86_64"
}

// release is one entry of Alpine's latest-releases.yaml.
type release struct{ file, sha256 string }

// parseReleases finds the minirootfs entry in latest-releases.yaml. The file
// is a flat list of maps, so a line scanner suffices.
func parseReleases(r io.Reader) (release, error) {
	var cur map[string]string
	var found release
	flush := func() {
		if cur["flavor"] == "alpine-minirootfs" && found.file == "" {
			found = release{cur["file"], cur["sha256"]}
		}
	}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := sc.Text()
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "-") {
			flush()
			cur = map[string]string{}
			t = strings.TrimSpace(strings.TrimPrefix(t, "-"))
		}
		if cur == nil {
			continue
		}
		if k, v, ok := strings.Cut(t, ":"); ok {
			cur[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	flush()
	if found.file == "" || len(found.sha256) != 64 {
		return release{}, errors.New("kein Alpine-minirootfs in der Release-Liste gefunden")
	}
	return found, nil
}

func (s *Setup) get(ctx context.Context, url string) (*http.Response, error) {
	hc := s.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 10 * time.Minute}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return resp, nil
}

// DownloadRootFS fetches the current Alpine minirootfs and checks its
// SHA-256 against the release list.
func (s *Setup) DownloadRootFS(ctx context.Context) (string, error) {
	base := AlpineMirror + "/" + alpineArch(s.Arch)
	resp, err := s.get(ctx, base+"/latest-releases.yaml")
	if err != nil {
		return "", err
	}
	rel, err := parseReleases(io.LimitReader(resp.Body, 1<<20))
	resp.Body.Close()
	if err != nil {
		return "", err
	}
	if strings.ContainsAny(rel.file, `/\`) {
		return "", fmt.Errorf("unerwarteter Dateiname %q", rel.file)
	}
	s.logf("Lade %s …", rel.file)
	if err := os.MkdirAll(s.InstallDir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(s.InstallDir, rel.file)
	resp, err = s.get(ctx, base+"/"+rel.file)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	f, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, 256<<20))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dst)
		return "", err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, rel.sha256) {
		os.Remove(dst)
		return "", fmt.Errorf("Prüfsumme von %s stimmt nicht (%s statt %s)", rel.file, got, rel.sha256)
	}
	return dst, nil
}

// ImportDistro registers the distribution from a root file system.
func (s *Setup) ImportDistro(ctx context.Context, rootfs string) error {
	dir := filepath.Join(s.InstallDir, "wsl")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	s.logf("Richte die Linux-Umgebung %q ein …", s.distro())
	_, err := s.wsl(ctx, "--import", s.distro(), dir, rootfs, "--version", "2")
	return err
}

// Exec runs a command as root inside the distribution.
func (s *Setup) Exec(ctx context.Context, args ...string) (string, error) {
	return s.wsl(ctx, append([]string{"--distribution", s.distro(), "--user", "root", "--exec"}, args...)...)
}

// linuxPath converts a Windows path for use inside WSL (C:\x → /mnt/c/x).
func linuxPath(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if len(p) >= 2 && p[1] == ':' {
		return "/mnt/" + strings.ToLower(p[:1]) + p[2:]
	}
	return p
}

// Provision installs Podman and metaflared in the distribution. It runs on
// every setup, so it also updates both.
func (s *Setup) Provision(ctx context.Context) error {
	if _, err := os.Stat(s.LinuxBinary); err != nil {
		return fmt.Errorf("metaflared für Linux fehlt neben metaflare.exe: %w", err)
	}
	stage := filepath.Join(s.InstallDir, "stage")
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	// Copy the binary to the local stage folder first: the starter may sit
	// on a USB or network drive that WSL cannot mount.
	bin, err := os.ReadFile(s.LinuxBinary)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "metaflared"), bin, 0o755); err != nil {
		return err
	}
	files := map[string]string{"provision.sh": provisionScript, "run.sh": runScript}
	for name, body := range files {
		// LF line endings: the scripts run under /bin/sh.
		if err := os.WriteFile(filepath.Join(stage, name), []byte(strings.ReplaceAll(body, "\r\n", "\n")), 0o644); err != nil {
			return err
		}
	}
	st := linuxPath(stage)
	s.logf("Installiere Podman und metaflared (das dauert beim ersten Mal ein paar Minuten) …")
	out, err := s.Exec(ctx, "/bin/sh", st+"/provision.sh", st+"/metaflared", st+"/run.sh")
	if err != nil {
		return fmt.Errorf("Einrichtung der Linux-Umgebung: %w", err)
	}
	if !s.Provisioned(ctx) {
		return fmt.Errorf("Einrichtung der Linux-Umgebung unvollständig (metaflared oder %s fehlt):\n%s", RunScript, out)
	}
	if lines := strings.Split(out, "\n"); len(lines) > 0 {
		s.logf("%s", lines[len(lines)-1])
	}
	return nil
}

// Provisioned reports whether metaflared and the start script are installed
// in the distribution. An interrupted first setup leaves the distribution
// without them; the starter then sets it up again.
func (s *Setup) Provisioned(ctx context.Context) bool {
	_, err := s.Exec(ctx, "/bin/sh", "-c", "test -x /usr/local/bin/metaflared && test -f "+RunScript)
	return err == nil
}

// Ready reports whether the distribution exists and is set up.
func (s *Setup) Ready(ctx context.Context) bool {
	ok, err := s.DistroExists(ctx)
	return err == nil && ok && s.Provisioned(ctx)
}

// EnsureMirrored turns on mirrored networking in .wslconfig, so ports of
// the distribution are reachable from the LAN and UPnP reaches the router.
// It returns whether the file changed (WSL then needs a restart).
func (s *Setup) EnsureMirrored() (changed bool, err error) {
	if s.WindowsBuild != 0 && s.WindowsBuild < MirroredMinBuild {
		return false, fmt.Errorf("Windows-Build %d kann kein gespiegeltes WSL-Netzwerk (ab Windows 11 22H2); Apps sind dann nur auf diesem PC erreichbar", s.WindowsBuild)
	}
	path := filepath.Join(s.HomeDir, ".wslconfig")
	old, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	next, changed := setMirrored(string(old))
	if !changed {
		return false, nil
	}
	if len(old) > 0 {
		if err := os.WriteFile(path+".metaflare-backup", old, 0o644); err != nil {
			return false, err
		}
	}
	return true, os.WriteFile(path, []byte(next), 0o644)
}

// setMirrored sets networkingMode=mirrored in the [wsl2] section and keeps
// everything else.
func setMirrored(cfg string) (string, bool) {
	nl := "\n"
	if strings.Contains(cfg, "\r\n") {
		nl = "\r\n"
	}
	lines := strings.Split(strings.ReplaceAll(cfg, "\r\n", "\n"), "\n")
	section, wsl2At := "", -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "[") && strings.HasSuffix(t, "]") {
			section = strings.ToLower(strings.Trim(t, "[] "))
			if section == "wsl2" {
				wsl2At = i
			}
			continue
		}
		if section != "wsl2" {
			continue
		}
		k, v, ok := strings.Cut(t, "=")
		if ok && strings.EqualFold(strings.TrimSpace(k), "networkingMode") {
			if strings.EqualFold(strings.TrimSpace(v), "mirrored") {
				return cfg, false
			}
			lines[i] = "networkingMode=mirrored"
			return strings.Join(lines, nl), true
		}
	}
	if wsl2At >= 0 {
		lines = append(lines[:wsl2At+1], append([]string{"networkingMode=mirrored"}, lines[wsl2At+1:]...)...)
		return strings.Join(lines, nl), true
	}
	out := strings.TrimRight(strings.Join(lines, nl), "\r\n")
	if out != "" {
		out += nl + nl
	}
	return out + "[wsl2]" + nl + "networkingMode=mirrored" + nl, true
}

// FirewallScript opens the HTTP and HTTPS ports for WSL in the Hyper-V
// firewall (mirrored mode) and in the Windows firewall.
func (s *Setup) FirewallScript() string {
	ports := strconv.Itoa(s.HTTPPort) + "," + strconv.Itoa(s.HTTPSPort)
	return strings.Join([]string{
		"$ErrorActionPreference = 'Stop'",
		"Remove-NetFirewallHyperVRule -Name 'Metaflare-Web' -ErrorAction SilentlyContinue",
		"New-NetFirewallHyperVRule -Name 'Metaflare-Web' -DisplayName 'Metaflare (HTTP/HTTPS)' -Direction Inbound -VMCreatorId '" + HyperVCreatorID + "' -Protocol TCP -LocalPorts " + ports,
		"Remove-NetFirewallRule -Name 'Metaflare-Web' -ErrorAction SilentlyContinue",
		"New-NetFirewallRule -Name 'Metaflare-Web' -DisplayName 'Metaflare (HTTP/HTTPS)' -Direction Inbound -Action Allow -Protocol TCP -LocalPort " + ports,
	}, "; ")
}

// RemoveFirewallScript undoes FirewallScript.
const RemoveFirewallScript = "Remove-NetFirewallHyperVRule -Name 'Metaflare-Web' -ErrorAction SilentlyContinue; Remove-NetFirewallRule -Name 'Metaflare-Web' -ErrorAction SilentlyContinue"

// TaskName is the scheduled task that starts Metaflare at logon.
const TaskName = "Metaflare"

// EnableAutostart registers metaflare.exe run at logon (no admin rights).
func (s *Setup) EnableAutostart(ctx context.Context) error {
	_, err := s.Run.Run(ctx, "schtasks.exe", "/Create", "/F", "/TN", TaskName, "/SC", "ONLOGON", "/RL", "LIMITED", "/TR", `"`+s.Exe+`" run`)
	return err
}

// DisableAutostart removes the logon task.
func (s *Setup) DisableAutostart(ctx context.Context) error {
	_, err := s.Run.Run(ctx, "schtasks.exe", "/Delete", "/F", "/TN", TaskName)
	return err
}

// Install runs every step. It is idempotent: an existing distribution is
// kept and only re-provisioned.
func (s *Setup) Install(ctx context.Context) error {
	if s.HTTPPort == 0 {
		s.HTTPPort = 80
	}
	if s.HTTPSPort == 0 {
		s.HTTPSPort = 443
	}
	if err := s.CheckWSL(ctx); err != nil {
		return err
	}
	exists, err := s.DistroExists(ctx)
	if err != nil {
		return err
	}
	if !exists {
		rootfs, err := s.DownloadRootFS(ctx)
		if err != nil {
			return fmt.Errorf("Linux-Basis laden: %w", err)
		}
		if err := s.ImportDistro(ctx, rootfs); err != nil {
			return err
		}
		os.Remove(rootfs)
	}
	if err := s.Provision(ctx); err != nil {
		return err
	}

	changed, err := s.EnsureMirrored()
	switch {
	case err != nil:
		s.logf("Hinweis: %v", err)
	case changed:
		s.logf("Gespiegeltes WSL-Netzwerk in %s eingeschaltet (Sicherung: .wslconfig.metaflare-backup).", filepath.Join(s.HomeDir, ".wslconfig"))
		if s.Confirm == nil || s.Confirm("WSL muss dafür neu starten. Andere laufende Linux-Distributionen werden dabei kurz beendet. Jetzt neu starten?") {
			if _, err := s.wsl(ctx, "--shutdown"); err != nil {
				return err
			}
		} else {
			s.logf("Das Netzwerk wirkt erst nach `wsl --shutdown` oder einem Neustart von Windows.")
		}
	}

	if s.Elevated != nil {
		s.logf("Öffne die Ports %d und %d in der Windows-Firewall (Administrator-Bestätigung) …", s.HTTPPort, s.HTTPSPort)
		if err := s.Elevated(ctx, s.FirewallScript()); err != nil {
			s.logf("Firewall-Regeln nicht gesetzt (%v). Apps sind dann nur auf diesem PC erreichbar.", err)
		}
	}
	if err := s.EnableAutostart(ctx); err != nil {
		s.logf("Autostart nicht eingerichtet: %v", err)
	}
	return nil
}

// Uninstall removes the distribution with all app data, the autostart
// task and the firewall rules. .wslconfig stays as it is.
func (s *Setup) Uninstall(ctx context.Context) error {
	var errs []error
	if err := s.DisableAutostart(ctx); err != nil {
		errs = append(errs, err)
	}
	if s.Elevated != nil {
		if err := s.Elevated(ctx, RemoveFirewallScript); err != nil {
			errs = append(errs, err)
		}
	}
	if ok, _ := s.DistroExists(ctx); ok {
		if _, err := s.wsl(ctx, "--unregister", s.distro()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RunArgs are the wsl.exe arguments that start the core in the
// distribution; the process lives as long as the core runs.
func (s *Setup) RunArgs() []string {
	return []string{"--distribution", s.distro(), "--user", "root", "--exec", "/bin/sh", RunScript}
}
