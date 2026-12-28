package winsetup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// UIPort is the port of metaflared's web UI inside the distribution.
const UIPort = 8470

// InsideHealthy reports whether metaflared answers inside the distribution.
// Together with a failing check from Windows it separates "core not
// running" from "Windows cannot reach the distribution".
func (s *Setup) InsideHealthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := s.Exec(ctx, "/bin/sh", "-c", fmt.Sprintf("wget -q -T 3 -O- http://127.0.0.1:%d/api/health", UIPort))
	return err == nil && strings.Contains(out, "{")
}

// Hint explains a core that does not answer from Windows.
func (s *Setup) Hint(ctx context.Context) string {
	if s.InsideHealthy(ctx) {
		return "Der Kern läuft in der Linux-Umgebung, aber Windows erreicht ihn nicht unter 127.0.0.1:8470. " +
			"Das liegt am WSL-Netzwerk (gespiegelter Modus) oder an einer Firewall/Sicherheitssoftware."
	}
	return "Der Kern läuft in der Linux-Umgebung nicht. Die Ursache steht im Protokoll."
}

// diagCmd is one command of the diagnosis report.
type diagCmd struct {
	title string
	name  string
	args  []string
	// inside runs args as a shell script in the distribution.
	inside bool
}

var diagCmds = []diagCmd{
	{title: "WSL-Version", name: "wsl.exe", args: []string{"--version"}},
	{title: "Distributionen", name: "wsl.exe", args: []string{"--list", "--verbose"}},
	{title: "Ports unter Windows", name: "cmd.exe", args: []string{"/c", "netstat -ano -p tcp | findstr :8470"}},
	{title: "Hyper-V-Firewall für WSL", name: "powershell.exe", args: []string{"-NoProfile", "-Command",
		"Get-NetFirewallHyperVVMSetting -PolicyStore ActiveStore -Name '" + HyperVCreatorID + "' | Format-List; Get-NetFirewallHyperVRule -Name 'Metaflare-Web' -ErrorAction SilentlyContinue | Format-List Name,Enabled,Direction,Action,LocalPorts"}},
	{title: "Kern in Linux", inside: true, args: []string{fmt.Sprintf(
		"cat /etc/alpine-release; metaflared -version; podman --version; echo; echo '# health'; wget -q -T 3 -O- http://127.0.0.1:%d/api/health; echo; echo '# listening'; netstat -ltn; echo '# processes'; ps; echo '# containers'; podman ps -a --format '{{.Names}} {{.Status}}'; echo '# addresses'; ip -4 addr", UIPort)}},
}

// Diagnose collects everything needed to analyse a failed start into one
// text file and returns its path. No passwords or tokens are included.
func (s *Setup) Diagnose(ctx context.Context) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Metaflare-Diagnose %s\nWindows-Build: %d, Architektur: %s\n", time.Now().Format(time.RFC3339), s.WindowsBuild, s.Arch)
	for _, c := range diagCmds {
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		var out string
		var err error
		if c.inside {
			out, err = s.Exec(cctx, "/bin/sh", "-c", c.args[0])
		} else if c.name == "wsl.exe" {
			out, err = s.wsl(cctx, c.args...)
		} else {
			var raw []byte
			raw, err = s.Run.Run(cctx, c.name, c.args...)
			out = strings.TrimSpace(decode(raw))
		}
		cancel()
		fmt.Fprintf(&b, "\n== %s ==\n%s\n", c.title, out)
		if err != nil {
			fmt.Fprintf(&b, "(Fehler: %v)\n", err)
		}
	}
	cfg, err := os.ReadFile(filepath.Join(s.HomeDir, ".wslconfig"))
	if err != nil {
		cfg = []byte("(" + err.Error() + ")")
	}
	fmt.Fprintf(&b, "\n== .wslconfig ==\n%s\n", cfg)
	for _, name := range []string{"setup.log", "metaflare.log"} {
		fmt.Fprintf(&b, "\n== %s (Ende) ==\n%s\n", name, tail(filepath.Join(s.InstallDir, name), 60))
	}
	path := filepath.Join(s.InstallDir, "diagnose.txt")
	if err := os.MkdirAll(s.InstallDir, 0o755); err != nil {
		return "", err
	}
	return path, os.WriteFile(path, []byte(b.String()), 0o644)
}

func tail(path string, n int) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return "(" + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
