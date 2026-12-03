# Metaflare-Kern (`metaflared`)

Der Kern ist der Go-Dienst aus dem [Architekturplan](https://claude.ai/artifact/EaeujaPG2J5vEpuX4NG4mw).
Er installiert Apps aus einem Katalog als Container, betreibt **einen gemeinsamen
Caddy** für alle Apps (jede unter ihrer eigenen Adresse, automatisch per HTTPS),
aktualisiert DNS-Einträge bei Cloudflare und liefert eine Web-Oberfläche aus.

Stand: Phase 1 des Plans, nur Linux. Er hat den früheren Python-MVP abgelöst.

## Was er kann

- **Mehrere Apps auf einem Gerät** hinter einem Caddy auf Port 80/443, z. B.
  `blog.example.de` (WordPress) und `www.example.de` (statische Seite).
- **Katalog:** WordPress (+ MariaDB) und statische Website. Vorlagen sind JSON-Dateien
  in `internal/catalog/templates/`.
- **Podman oder Docker:** spricht die Docker-kompatible REST-API über den Unix-Socket.
  Sucht automatisch `$CONTAINER_HOST`/`$DOCKER_HOST`, rootless Podman, rootful Podman, Docker.
- **Cloudflare-DNS / DynDNS:** setzt A- und AAAA-Einträge für jede App auf die öffentliche
  IP und prüft sie alle 10 Minuten. Warnt, wenn die IP im CGNAT-Bereich liegt.
- **Cloudflare Tunnel:** mit Tunnel-Token startet er `cloudflared`; die Oberfläche zeigt pro
  App das Ziel, das in Cloudflare einzutragen ist.
- **Daten als Ordner** unter `<data>/apps/<name>/data/…`, Entfernen einer App löscht nie Daten.
- **Backup** pro App: Datenbank-Dump und Dateien nach `<data>/backups/<name>/<zeit>/` (Rechte 600).
- **Systemprüfung:** Engine, Datenordner, Caddy, freie Ports, öffentliche IP/CGNAT, DNS jeder App.

## Starten

```bash
cd core
go build -o metaflared ./cmd/metaflared
./metaflared                      # Oberfläche: http://127.0.0.1:8470
```

Befehle gegen einen laufenden Kern: `metaflared status`, `metaflared doctor`,
`metaflared backup <name>`.

Optionen: `-data <ordner>` (Standard `~/metaflare`), `-listen`, `-engine <socket>`,
`-dyndns-interval`. Dauerbetrieb als systemd-Benutzerdienst: `packaging/metaflared.service`.

Rootless Podman darf standardmäßig keine Ports unter 1024 öffnen. Entweder in den
Einstellungen 8080/8443 wählen und im Router 80→8080 und 443→8443 weiterleiten, oder
`sysctl net.ipv4.ip_unprivileged_port_start=80` setzen.

**Lokal ausprobieren:** In den Einstellungen „Nur lokal testen“ anhaken und Adressen wie
`blog.localhost` verwenden. Caddy stellt dann eigene Zertifikate aus.

## REST-API

Alle schreibenden Aufrufe brauchen den Header `X-Metaflare-Request: 1`.

| Methode | Pfad | Zweck |
|---|---|---|
| GET | `/api/health` | Kern und Container-Engine erreichbar? |
| GET | `/api/catalog` | Verfügbare Vorlagen |
| GET | `/api/apps` | Apps mit Containerstatus, URL, Tunnel-Ziel |
| POST | `/api/apps` | `{"template":"wordpress","id":"blog","host":"blog.example.de","wwwRedirect":true}` |
| DELETE | `/api/apps/{id}` | Container entfernen, Daten bleiben |
| GET/PUT | `/api/settings` | E-Mail, Ports, Staging, lokale Zertifikate, Tokens (werden nie zurückgegeben) |
| POST | `/api/apps/{id}/backup` | Backup anlegen, antwortet mit den Dateipfaden |
| GET | `/api/doctor` | Systemprüfung |
| POST | `/api/dns/sync` | DNS-Einträge jetzt aktualisieren |

## Aufbau

| Paket | Aufgabe |
|---|---|
| `internal/engine` | Minimaler Client für die Docker-/Podman-API (nur Standardbibliothek) |
| `internal/catalog` | Vorlagen laden, prüfen, Platzhalter und Passwörter füllen |
| `internal/proxy` | Caddy-JSON-Konfiguration bauen und per Admin-API laden |
| `internal/manager` | Installieren, Entfernen, Caddy/Tunnel betreiben, DNS abgleichen |
| `internal/dns` | Öffentliche IP, CGNAT-Erkennung, Cloudflare-DNS |
| `internal/store` | Zustand als JSON-Datei (Modus 0600, enthält Passwörter) |
| `internal/api`, `internal/webui` | REST-API und Oberfläche |

Keine externen Go-Module. Tests: `go test ./...`.

## Getestet

- Unit-Tests für alle Pakete mit nachgebauter Engine, Caddy- und Cloudflare-API.
- Ende-zu-Ende mit echtem Docker 29: Caddy startet, WordPress und eine statische Seite
  laufen parallel unter `blog.localhost` und `site.localhost` per HTTPS, die WordPress-
  Installationsseite lädt, Neustart des Kerns stellt alle Routen wieder her, Entfernen
  lässt die Daten liegen. `metaflared backup` erzeugt einen vollständigen MariaDB-Dump
  und ein Archiv der WordPress-Dateien, `metaflared doctor` meldet Engine und Caddy korrekt.

**Nicht getestet:** echte Let's-Encrypt-Zertifikate, echter Cloudflare-Tunnel und echte
Cloudflare-DNS-API (brauchen Domain und Konto), rootless Podman.

## Bekannte Grenzen

- Die HTTP→HTTPS-Weiterleitung von Caddy kennt abweichende Host-Ports nicht
  (bei 8080/8443 leitet sie auf 443 um). Mit Portweiterleitung 80→8080/443→8443 passt es.
- Ändern sich die Ports, wird der Caddy-Container neu erstellt (Zertifikate bleiben).
- Backups nur auf Knopfdruck (kein Zeitplan, keine Wiederherstellung per Knopf), kein
  Update-Mechanismus, kein Login für die Oberfläche (sie lauscht nur auf 127.0.0.1).
