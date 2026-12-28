# Metaflare-Kern (`metaflared`)

Der Kern ist der Go-Dienst aus dem [Architekturplan](https://claude.ai/artifact/EaeujaPG2J5vEpuX4NG4mw).
Er installiert Apps aus einem Katalog als Container, betreibt **einen gemeinsamen
Caddy** für alle Apps (jede unter ihrer eigenen Adresse, automatisch per HTTPS),
aktualisiert DNS-Einträge bei Cloudflare und liefert eine Web-Oberfläche aus.

Stand: Phase 3 des Plans: Linux, dazu Windows über eine eigene WSL2-Distribution
(Abschnitt „Windows“). Er hat den früheren Python-MVP abgelöst.

## Was er kann

- **Mehrere Apps auf einem Gerät** hinter einem Caddy auf Port 80/443, z. B.
  `blog.example.de` (WordPress) und `www.example.de` (statische Seite).
- **Katalog:** WordPress, Nextcloud, Immich, Jellyfin und statische Website. Vorlagen sind
  JSON-Dateien in `internal/catalog/templates/` (Abschnitt „Vorlagen“).
- **Podman oder Docker:** spricht die Docker-kompatible REST-API über den Unix-Socket.
  Sucht automatisch `$CONTAINER_HOST`/`$DOCKER_HOST`, rootless Podman, rootful Podman, Docker.
- **Cloudflare-DNS / DynDNS:** setzt A- und AAAA-Einträge für jede App auf die öffentliche
  IP und prüft sie alle 10 Minuten. Warnt, wenn die IP im CGNAT-Bereich liegt.
- **Cloudflare Tunnel:** mit Tunnel-Token startet er `cloudflared`; die Oberfläche zeigt pro
  App das Ziel, das in Cloudflare einzutragen ist.
- **Daten als Ordner** unter `<data>/apps/<name>/data/…`, Entfernen einer App löscht nie Daten.
- **Backup** pro App: Datenbank-Dump und Dateien nach `<data>/backups/<name>/<zeit>/` (Rechte 600),
  auf Knopfdruck oder täglich zu einer festen Stunde; die neuesten N Backups bleiben (Standard 7).
- **Updates:** sichert die App, holt neue Images, erstellt die Container neu und kehrt zu den alten
  Images zurück, wenn nach 20 Sekunden nicht alle Container laufen.
- **Zugangsdaten:** z. B. das erzeugte Nextcloud-Admin-Passwort, abrufbar in der Oberfläche.
- **Erreichbarkeit erkennen:** fragt den Router per UPnP nach seiner WAN-IP und vergleicht sie mit
  der öffentlichen IP. Gleich → Portfreigabe funktioniert. Abweichend (CGNAT, DS-Lite, zweiter Router)
  → Empfehlung Cloudflare-Tunnel. Ohne UPnP: Hinweis, was im Router zu prüfen ist.
- **Automatische Portfreigabe (optional):** leitet 80/443 per UPnP auf die Caddy-Ports weiter und
  erneuert die Freigabe alle 30 Minuten (Lease 1 Stunde, bei Routern ohne Lease unbefristet).
- **Systemprüfung:** Engine, Datenordner, Caddy, freie Ports, öffentliche IP, Erreichbarkeit,
  Portfreigabe, DNS jeder App.

## Starten

```bash
cd core
go build -o metaflared ./cmd/metaflared
./metaflared                      # Oberfläche: http://127.0.0.1:8470
```

Befehle gegen einen laufenden Kern: `metaflared status`, `metaflared doctor`,
`metaflared backup <name>`, `metaflared update <name>`.

Optionen: `-data <ordner>` (Standard `~/metaflare`), `-listen`, `-engine <socket>`,
`-dyndns-interval`. Dauerbetrieb als systemd-Benutzerdienst: `packaging/metaflared.service`.

Rootless Podman darf standardmäßig keine Ports unter 1024 öffnen. Entweder in den
Einstellungen 8080/8443 wählen und im Router 80→8080 und 443→8443 weiterleiten, oder
`sysctl net.ipv4.ip_unprivileged_port_start=80` setzen.

**Lokal ausprobieren:** In den Einstellungen „Nur lokal testen“ anhaken und Adressen wie
`blog.localhost` verwenden. Caddy stellt dann eigene Zertifikate aus.

## Windows

`metaflare.exe` (aus `cmd/metaflare-win`) liegt zusammen mit `metaflared-linux-amd64` in einem
Ordner. Doppelklick richtet beim ersten Mal alles ein und öffnet danach die Oberfläche:

1. Prüft WSL 2. Fehlt es, bietet er `wsl --install --no-distribution` an (Administrator, danach Neustart).
2. Lädt das aktuelle Alpine-minirootfs, prüft die SHA-256-Summe aus der offiziellen Release-Liste und
   importiert es als eigene Distribution `metaflare` (`%LOCALAPPDATA%\Metaflare\wsl`).
3. Installiert darin Podman (rootful) und `metaflared`. Bei jedem `metaflare setup` wird beides aktualisiert.
4. Schaltet in `%USERPROFILE%\.wslconfig` das gespiegelte Netzwerk ein (`networkingMode=mirrored`,
   ab Windows 11 22H2), damit Apps im Heimnetz und für UPnP sichtbar sind. Die alte Datei wird als
   `.wslconfig.metaflare-backup` gesichert; WSL startet nach Rückfrage neu.
5. Öffnet die HTTP/HTTPS-Ports in der Hyper-V- und der Windows-Firewall (UAC-Abfrage).
6. Legt die Aufgabe „Metaflare“ an, die den Kern bei der Anmeldung startet.

Befehle: `metaflare setup`, `metaflare run` (Kern am Leben halten, startet ihn nach Absturz neu),
`metaflare stop`, `metaflare uninstall` (löscht die Distribution samt App-Daten).
Protokoll: `%LOCALAPPDATA%\Metaflare\metaflare.log`. Die Daten liegen in der Distribution unter
`/var/lib/metaflare`.

Bauen: `GOOS=windows go build -ldflags "-H=windowsgui" -o metaflare.exe ./cmd/metaflare-win`.
Die CI legt beide Dateien als Paket `metaflare-windows-<arch>` ab.

## REST-API

Alle schreibenden Aufrufe brauchen den Header `X-Metaflare-Request: 1`.

| Methode | Pfad | Zweck |
|---|---|---|
| GET | `/api/health` | Kern und Container-Engine erreichbar? |
| GET | `/api/catalog` | Verfügbare Vorlagen |
| GET | `/api/apps` | Apps mit Containerstatus, URL, Tunnel-Ziel |
| POST | `/api/apps` | `{"template":"wordpress","id":"blog","host":"blog.example.de","wwwRedirect":true}` |
| DELETE | `/api/apps/{id}` | Container entfernen, Daten bleiben |
| GET/PUT | `/api/settings` | E-Mail, Ports, Staging, lokale Zertifikate, Backup-Zeitplan, Tokens (werden nie zurückgegeben) |
| POST | `/api/apps/{id}/update` | Sichern, neue Images, bei Fehler zurückrollen |
| GET | `/api/apps/{id}/credentials` | Zugangsdaten der App (nur lokal) |
| POST | `/api/apps/{id}/backup` | Backup anlegen, antwortet mit den Dateipfaden |
| GET | `/api/doctor` | Systemprüfung |
| GET | `/api/reachability` | Direkt erreichbar oder Tunnel nötig? (Router-WAN-IP vs. öffentliche IP) |
| POST | `/api/dns/sync` | DNS-Einträge jetzt aktualisieren |

## Vorlagen

| Vorlage | Images | RAM (Schätzung) | Hinweise |
|---|---|---|---|
| WordPress | `wordpress:6-apache`, `mariadb:11.4` | 1 GB | |
| Nextcloud | `nextcloud:32-apache` (+ Cron-Container), `mariadb:11.4`, `valkey/valkey:8` | 2 GB | Admin-Konto wird automatisch angelegt, Passwort unter „Zugangsdaten“ |
| Immich | `ghcr.io/immich-app/immich-server:v2`, `…/immich-machine-learning:v2`, `ghcr.io/immich-app/postgres:14-vectorchord0.4.3-pgvectors0.2.0`, `valkey/valkey:8` | 4 GB | Admin-Konto beim ersten Aufruf anlegen |
| Jellyfin | `jellyfin/jellyfin:10.11` | 1,5 GB | Medienordner wird bei der Installation abgefragt und nur lesend eingebunden |
| Statische Website | keine, Caddy liefert aus | – | Dateien nach `<data>/sites/<name>/` |

Eine Vorlage beschreibt Container (`image`, `env`, `cmd`, `entrypoint`, `shmSizeMB`), Datenordner
(`data`), Ordner aus Parametern (`mounts` mit `{{.Params.x}}`), Eingaben bei der Installation
(`params`), Backup-Schritte (`backup`), Zugangsdaten (`credentials`) und Hinweise (`notes`).
Passwörter werden pro App zufällig erzeugt (`secrets`).

## Aufbau

| Paket | Aufgabe |
|---|---|
| `internal/engine` | Minimaler Client für die Docker-/Podman-API (nur Standardbibliothek) |
| `internal/catalog` | Vorlagen laden, prüfen, Platzhalter und Passwörter füllen |
| `internal/proxy` | Caddy-JSON-Konfiguration bauen und per Admin-API laden |
| `internal/manager` | Installieren, Entfernen, Caddy/Tunnel betreiben, DNS abgleichen |
| `internal/dns` | Öffentliche IP, CGNAT-Erkennung, Cloudflare-DNS |
| `internal/upnp` | Router per UPnP IGD finden, WAN-IP abfragen, Ports freigeben |
| `internal/winsetup`, `cmd/metaflare-win` | Windows-Starter: WSL2-Distribution, Netzwerk, Firewall, Autostart |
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
- Ende-zu-Ende Phase 2: Nextcloud 32 installiert sich selbst, Anmeldung per WebDAV mit dem
  erzeugten Admin-Passwort klappt, Valkey-Cache und Trusted Proxies sind gesetzt, der Cron-Container
  läuft. Jellyfin startet mit eingebundenem Medienordner. Backup von Nextcloud und
  `metaflared update` für Jellyfin (mit Neustart hinter Caddy) funktionieren.

- Phase 3: UPnP-Client gegen einen nachgebauten Router (Beschreibung, WAN-IP, Freigabe, Fehler 606
  und 725), Erkennung aller Fälle (direkt, CGNAT, zweiter Router, DS-Lite, kein UPnP). Der Kern
  antwortet ohne Router nach etwa 3 Sekunden mit „unklar“. Windows-Starter mit nachgebauten
  Windows-Befehlen (Erstinstallation, zweiter Lauf, fehlendes WSL, Prüfsummenfehler, `.wslconfig`-Varianten,
  Deinstallation); `metaflare.exe` baut für amd64 und arm64. Das Einrichtungsskript lief in einem
  Alpine-Container mit nachgebauten Paketbefehlen.

**Nicht getestet:** **Windows auf echter Hardware** (WSL-Import, Podman in WSL, gespiegeltes Netzwerk,
Firewall, Autostart: hier gab es kein Windows), UPnP mit einem echten Router, die Installation der
Alpine-Pakete (Paketserver in der Testumgebung gesperrt), Immich (die Images liegen bei ghcr.io, das in der Testumgebung gesperrt
war), ein echter Rollback nach fehlgeschlagenem Update (nur mit nachgebauter Engine),
echte Let's-Encrypt-Zertifikate, echter Cloudflare-Tunnel und echte
Cloudflare-DNS-API (brauchen Domain und Konto), rootless Podman.

## Bekannte Grenzen

- Die HTTP→HTTPS-Weiterleitung von Caddy kennt abweichende Host-Ports nicht
  (bei 8080/8443 leitet sie auf 443 um). Mit Portweiterleitung 80→8080/443→8443 passt es.
- Ändern sich die Ports, wird der Caddy-Container neu erstellt (Zertifikate bleiben).
- Keine Wiederherstellung per Knopf: Backups werden von Hand zurückgespielt.
- Rollback setzt nur die Images zurück. Hat die neue Version die Datenbank schon migriert,
  hilft nur das Backup von vor dem Update.
- Kein Login für die Oberfläche (sie lauscht nur auf 127.0.0.1).
- Windows 10 kennt kein gespiegeltes WSL-Netzwerk: Apps sind dort nur auf dem PC selbst erreichbar
  (oder über den Tunnel).
- UPnP-Freigaben betreffen nur IPv4. Für IPv6 muss die Firewall des Routers von Hand geöffnet werden.
