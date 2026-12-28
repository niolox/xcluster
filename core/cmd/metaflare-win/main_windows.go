// Command metaflare is the Windows starter. It sets up a WSL2 distribution
// with Podman and metaflared, keeps the core running and opens the web UI.
//
//	metaflare            set up if needed, start, open the browser
//	metaflare setup      set up or update (Podman, metaflared, network, firewall, autostart)
//	metaflare run        keep the core running (used by the autostart task)
//	metaflare stop       stop the core
//	metaflare uninstall  remove everything including app data
//
// It is built with -H=windowsgui so the autostart task shows no window;
// interactive commands attach to (or open) a console.
package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unsafe"

	"github.com/niolox/xcluster/core/internal/winsetup"
)

const uiURL = "http://127.0.0.1:8470"

const createNoWindow = 0x08000000

type runner struct{}

func (runner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	hide(cmd)
	return cmd.CombinedOutput()
}

func hide(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
}

var (
	kernel32      = syscall.NewLazyDLL("kernel32.dll")
	attachConsole = kernel32.NewProc("AttachConsole")
	allocConsole  = kernel32.NewProc("AllocConsole")
	setOutputCP   = kernel32.NewProc("SetConsoleOutputCP")
	setInputCP    = kernel32.NewProc("SetConsoleCP")
	ownConsole    bool
)

// console connects stdin/stdout to the parent console, or opens one when
// started by double click.
func console() {
	const attachParent = ^uintptr(0) // ATTACH_PARENT_PROCESS (-1)
	if r, _, _ := attachConsole.Call(attachParent); r == 0 {
		allocConsole.Call()
		ownConsole = true
	}
	// UTF-8, so umlauts are shown correctly.
	setOutputCP.Call(65001)
	setInputCP.Call(65001)
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	if f, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
		os.Stdin = f
	}
	log.SetFlags(0)
	log.SetOutput(os.Stdout)
	os.MkdirAll(dataDir(), 0o755)
	if f, err := os.OpenFile(filepath.Join(dataDir(), "setup.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintf(f, "--- %s %v\n", time.Now().Format(time.RFC3339), os.Args)
		log.SetOutput(io.MultiWriter(os.Stdout, f))
	}
}

var createMutex = kernel32.NewProc("CreateMutexW")

// singleInstance holds a named mutex for the lifetime of the process, so
// only one `metaflare run` keeps the core alive.
func singleInstance() bool {
	name, _ := syscall.UTF16PtrFromString(`Local\MetaflareSupervisor`)
	h, _, err := createMutex.Call(0, 0, uintptr(unsafe.Pointer(name)))
	if h == 0 {
		return true // cannot tell; better run than not
	}
	const errorAlreadyExists = 183
	return err != syscall.Errno(errorAlreadyExists)
}

var stdin *bufio.Reader

func confirm(q string) bool {
	fmt.Printf("%s [J/n] ", q)
	if stdin == nil {
		stdin = bufio.NewReader(os.Stdin)
	}
	line, _ := stdin.ReadString('\n')
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "" || a == "j" || a == "ja" || a == "y" || a == "yes"
}

// elevated runs a PowerShell script as administrator (UAC prompt) and
// waits for it.
func elevated(ctx context.Context, script string) error {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 2*len(u))
	for i, c := range u {
		b[2*i], b[2*i+1] = byte(c), byte(c>>8)
	}
	enc := base64.StdEncoding.EncodeToString(b)
	outer := "$p = Start-Process -FilePath powershell.exe -Verb RunAs -Wait -PassThru -WindowStyle Hidden " +
		"-ArgumentList '-NoProfile','-NonInteractive','-EncodedCommand','" + enc + "'; exit $p.ExitCode"
	out, err := runner{}.Run(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", outer)
	if err != nil {
		return fmt.Errorf("%w %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

var buildRE = regexp.MustCompile(`CurrentBuildNumber\s+REG_SZ\s+(\d+)`)

func windowsBuild(ctx context.Context) int {
	out, err := runner{}.Run(ctx, "reg.exe", "query", `HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion`, "/v", "CurrentBuildNumber")
	if err != nil {
		return 0
	}
	if m := buildRE.FindSubmatch(out); m != nil {
		n, _ := strconv.Atoi(string(m[1]))
		return n
	}
	return 0
}

func dataDir() string {
	if d := os.Getenv("LOCALAPPDATA"); d != "" {
		return filepath.Join(d, "Metaflare")
	}
	return filepath.Join(os.TempDir(), "Metaflare")
}

func newSetup(ctx context.Context) *winsetup.Setup {
	exe, _ := os.Executable()
	home, _ := os.UserHomeDir()
	return &winsetup.Setup{
		Run:          runner{},
		InstallDir:   dataDir(),
		HomeDir:      home,
		Exe:          exe,
		LinuxBinary:  filepath.Join(filepath.Dir(exe), "metaflared-linux-"+runtime.GOARCH),
		Arch:         runtime.GOARCH,
		WindowsBuild: windowsBuild(ctx),
		Elevated:     elevated,
		Confirm:      confirm,
		Logf:         log.Printf,
	}
}

func healthy() bool {
	c := http.Client{Timeout: 2 * time.Second}
	resp, err := c.Get(uiURL + "/api/health")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func openBrowser() {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", uiURL)
	_ = cmd.Start()
}

func stopFile() string { return filepath.Join(dataDir(), "stop") }

// supervise keeps the core in WSL running and restarts it after a crash,
// until `metaflare stop` or logoff.
func supervise(ctx context.Context, s *winsetup.Setup) error {
	os.MkdirAll(dataDir(), 0o755)
	os.Remove(stopFile())
	logf, err := os.OpenFile(filepath.Join(dataDir(), "metaflare.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer logf.Close()
	l := log.New(logf, "", log.LstdFlags)
	if !s.Ready(ctx) {
		l.Printf("Linux-Umgebung %q ist nicht eingerichtet. Bitte metaflare.exe doppelklicken oder `metaflare setup` ausführen.", "metaflare")
		return errors.New("not set up")
	}
	backoff := time.Second
	quickFails := 0
	for ctx.Err() == nil {
		if _, err := os.Stat(stopFile()); err == nil {
			os.Remove(stopFile())
			return nil
		}
		start := time.Now()
		cmd := exec.CommandContext(ctx, "wsl.exe", s.RunArgs()...)
		hide(cmd)
		cmd.Stdout, cmd.Stderr = logf, logf
		l.Printf("starte Kern")
		err := cmd.Run()
		l.Printf("Kern beendet: %v", err)
		if time.Since(start) > time.Minute {
			backoff, quickFails = time.Second, 0
		} else if quickFails++; quickFails >= 5 {
			l.Printf("Kern ist 5-mal direkt nach dem Start beendet worden, gebe auf. Neuer Versuch: metaflare.exe doppelklicken.")
			return errors.New("core keeps failing")
		}
		select {
		case <-ctx.Done():
		case <-time.After(backoff):
		}
		if backoff < time.Minute {
			backoff *= 2
		}
	}
	return nil
}

// startBackground launches `metaflare run` detached and waits for the UI.
func startBackground(ctx context.Context, s *winsetup.Setup) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "run")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow | 0x00000008 /* DETACHED_PROCESS */}
	if err := cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	fmt.Print("Starte Metaflare ")
	for i := 0; i < 180; i++ {
		if healthy() {
			fmt.Println(" bereit.")
			return nil
		}
		fmt.Print(".")
		time.Sleep(time.Second)
	}
	fmt.Println()
	logPath := filepath.Join(dataDir(), "metaflare.log")
	if b, err := os.ReadFile(logPath); err == nil {
		lines := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(lines) > 25 {
			lines = lines[len(lines)-25:]
		}
		fmt.Println("Letzte Zeilen des Protokolls:")
		fmt.Println(strings.Join(lines, "\n"))
	}
	fmt.Println()
	fmt.Println(s.Hint(ctx))
	return fmt.Errorf("der Kern antwortet nicht. %s", diagnose(ctx, s))
}

func diagnose(ctx context.Context, s *winsetup.Setup) string {
	fmt.Println("Sammle Angaben zur Fehlersuche …")
	path, err := s.Diagnose(ctx)
	if err != nil {
		return "Diagnose fehlgeschlagen: " + err.Error()
	}
	return "Bitte diese Datei schicken: " + path
}

func pause() {
	if ownConsole {
		fmt.Print("\nEnter drücken zum Schließen.")
		_, _ = io.Copy(io.Discard, io.LimitReader(os.Stdin, 1))
	}
}

func main() {
	cmd := ""
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if cmd == "run" {
		if healthy() || !singleInstance() {
			return // already running
		}
		if err := supervise(ctx, newSetup(ctx)); err != nil {
			os.Exit(1)
		}
		return
	}

	console()
	err := dispatch(ctx, cmd)
	if err != nil {
		log.Println("Fehler:", err)
	}
	pause()
	if err != nil {
		os.Exit(1)
	}
}

func dispatch(ctx context.Context, cmd string) error {
	s := newSetup(ctx)
	switch cmd {
	case "":
		if healthy() {
			openBrowser()
			return nil
		}
		// An error here usually means WSL is missing; Install explains it.
		ok := s.Ready(ctx)
		log.Printf("Linux-Umgebung eingerichtet: %v, Windows-Build %d", ok, s.WindowsBuild)
		if !ok {
			fmt.Println("Metaflare wird zum ersten Mal eingerichtet.")
			if err := s.Install(ctx); err != nil {
				return err
			}
		}
		if err := startBackground(ctx, s); err != nil {
			return err
		}
		openBrowser()
		ownConsole = false // close the window without asking
		return nil
	case "setup":
		if err := s.Install(ctx); err != nil {
			return err
		}
		fmt.Println("Fertig. Starten mit: metaflare")
		return nil
	case "diagnose":
		fmt.Println(diagnose(ctx, s))
		return nil
	case "stop":
		os.MkdirAll(dataDir(), 0o755)
		if err := os.WriteFile(stopFile(), nil, 0o644); err != nil {
			return err
		}
		_, err := runner{}.Run(ctx, "wsl.exe", "--terminate", "metaflare")
		return err
	case "uninstall":
		if !confirm("Metaflare mit allen Apps und ihren Daten entfernen?") {
			return nil
		}
		os.WriteFile(stopFile(), nil, 0o644)
		return s.Uninstall(ctx)
	default:
		fmt.Println("Befehle: metaflare [setup|run|stop|diagnose|uninstall]")
		return nil
	}
}
