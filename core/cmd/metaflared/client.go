package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/niolox/xcluster/core/internal/api"
)

func usage() {
	fmt.Fprintf(flag.CommandLine.Output(), `metaflared – Metaflare-Kern

Ohne Befehl startet der Kern (Oberfläche auf http://127.0.0.1:8470).
Mit Befehl spricht das Programm einen laufenden Kern an:

  metaflared status          Apps und ihr Zustand
  metaflared doctor          Systemprüfung (Engine, Ports, IP, DNS)
  metaflared backup <name>   Backup einer App anlegen
  metaflared update <name>   App sichern, neue Images holen, bei Fehler zurückrollen

Optionen:
`)
	flag.PrintDefaults()
}

// client runs a command against a running core and returns the exit code.
func client(base string, args []string) int {
	hc := &http.Client{Timeout: 30 * time.Minute}
	call := func(method, path string, out any) error {
		req, err := http.NewRequest(method, base+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set(api.RequestHeader, "1")
		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("Kern nicht erreichbar unter %s (läuft metaflared?): %w", base, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			var e struct{ Error string }
			if json.Unmarshal(b, &e) == nil && e.Error != "" {
				return fmt.Errorf("%s", e.Error)
			}
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return json.Unmarshal(b, out)
	}
	die := func(err error) int { fmt.Fprintln(os.Stderr, "Fehler:", err); return 1 }

	switch args[0] {
	case "status":
		var apps []struct {
			ID, TemplateName, URL, State, TunnelTarget string
		}
		if err := call(http.MethodGet, "/api/apps", &apps); err != nil {
			return die(err)
		}
		if len(apps) == 0 {
			fmt.Println("Keine Apps installiert.")
		}
		for _, a := range apps {
			fmt.Printf("%-16s %-8s %-18s %s\n", a.ID, a.State, a.TemplateName, a.URL)
			if a.TunnelTarget != "" {
				fmt.Printf("%-16s Tunnel-Ziel: %s\n", "", a.TunnelTarget)
			}
		}
		return 0
	case "doctor":
		var checks []struct{ Name, Status, Detail string }
		if err := call(http.MethodGet, "/api/doctor", &checks); err != nil {
			return die(err)
		}
		code := 0
		mark := map[string]string{"ok": "[ OK ]", "warn": "[ !! ]", "fail": "[FEHL]"}
		for _, c := range checks {
			fmt.Printf("%s %s: %s\n", mark[c.Status], c.Name, c.Detail)
			if c.Status == "fail" {
				code = 1
			}
		}
		return code
	case "backup":
		if len(args) != 2 {
			return die(fmt.Errorf("Aufruf: metaflared backup <name>"))
		}
		var res struct{ Files []string }
		if err := call(http.MethodPost, "/api/apps/"+url.PathEscape(args[1])+"/backup", &res); err != nil {
			return die(err)
		}
		fmt.Println("Backup erstellt:\n  " + strings.Join(res.Files, "\n  "))
		return 0
	case "update":
		if len(args) != 2 {
			return die(fmt.Errorf("Aufruf: metaflared update <name>"))
		}
		var res struct {
			Message    string
			RolledBack bool
		}
		if err := call(http.MethodPost, "/api/apps/"+url.PathEscape(args[1])+"/update", &res); err != nil {
			return die(err)
		}
		fmt.Println(res.Message)
		if res.RolledBack {
			return 1
		}
		return 0
	default:
		usage()
		return 2
	}
}
