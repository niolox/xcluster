// Command metaflared is the Metaflare core: it manages self-hosted apps in
// containers behind a shared Caddy and serves the local web UI.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/niolox/xcluster/core/internal/api"
	"github.com/niolox/xcluster/core/internal/catalog"
	"github.com/niolox/xcluster/core/internal/dns"
	"github.com/niolox/xcluster/core/internal/engine"
	"github.com/niolox/xcluster/core/internal/manager"
	"github.com/niolox/xcluster/core/internal/proxy"
	"github.com/niolox/xcluster/core/internal/store"
	"github.com/niolox/xcluster/core/internal/webui"
)

var version = "dev"

func defaultDataDir() string {
	if d := os.Getenv("METAFLARE_DATA"); d != "" {
		return d
	}
	if d, err := os.UserHomeDir(); err == nil {
		return filepath.Join(d, "metaflare")
	}
	return "metaflare-data"
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8470", "address of the web UI and API")
	dataDir := flag.String("data", defaultDataDir(), "folder for state, app data and Caddy data")
	socket := flag.String("engine", "", "container engine socket (default: auto-detect Podman, then Docker)")
	adminURL := flag.String("caddy-admin", "http://127.0.0.1:2019", "Caddy admin API")
	dyndns := flag.Duration("dyndns-interval", 10*time.Minute, "how often to refresh DNS records (0 = never)")
	showVersion := flag.Bool("version", false, "print the version and exit")
	flag.Usage = usage
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	if flag.NArg() > 0 {
		os.Exit(client("http://"+*listen, flag.Args()))
	}
	if err := run(*listen, *dataDir, *socket, *adminURL, *dyndns); err != nil {
		log.Fatal(err)
	}
}

func run(listen, dataDir, socket, adminURL string, dyndns time.Duration) error {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return err
	}
	if socket == "" {
		if socket, err = engine.DetectSocket(); err != nil {
			log.Printf("warning: %v", err)
		}
	}
	cat, err := catalog.Builtin()
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(abs, "state.json"))
	if err != nil {
		return err
	}
	m := &manager.Manager{
		DataDir: abs,
		Engine:  engine.NewUnix(socket),
		Proxy:   &proxy.Admin{URL: adminURL},
		Catalog: cat,
		Store:   st,
		IPs:     &dns.IPFinder{},
		NewDNS:  func(token string) manager.DNSProvider { return &dns.Cloudflare{Token: token} },

		FindRouter: manager.FindUPnP,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		ictx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		if err := m.EnsureInfra(ictx); err != nil {
			log.Printf("infrastructure not ready: %v", err)
			return
		}
		log.Printf("caddy ready, %d app(s) routed", len(m.Routes()))
	}()
	go m.RunScheduler(ctx, log.Printf)
	go m.RunPortForward(ctx, log.Printf)
	if dyndns > 0 {
		go m.RunDynDNS(ctx, dyndns, log.Printf)
	}

	srv := &http.Server{
		Addr:              listen,
		Handler:           (&api.Server{M: m, UI: webui.Handler()}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}()
	log.Printf("metaflared %s: UI on http://%s, data in %s, engine %s", version, listen, abs, socket)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
