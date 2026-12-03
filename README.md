# xcluster / Metaflare

Ziel des Projekts: Windows-, Linux- und Android-Geräte mit wenigen Klicks zu
Self-Hosting-Servern machen (Medienserver, Webserver, Nextcloud, Immich,
WordPress), erreichbar über eine eigene Domain per HTTPS.

Aktueller Stand: **Phase 2 für Linux.** Der Kern `metaflared` installiert
WordPress, Nextcloud, Immich, Jellyfin und statische Websites, auch mehrere auf
einem Gerät, jeweils unter ihrer eigenen Adresse mit automatischem HTTPS. Dazu
kommen tägliche Backups und Updates mit automatischem Zurückrollen.

## Wie es funktioniert

```
Internet ──> Router (80/443) ──> Caddy (HTTPS) ──> blog.example.de  → WordPress + MariaDB
                                               └─> www.example.de   → statische Seite
               oder
Internet ──> Cloudflare ──(ausgehender Tunnel, kein offener Port)──> App
```

Alle Apps laufen in Containern (Podman oder Docker). Der Kern steuert sie über die
Container-API, betreibt einen gemeinsamen Caddy, setzt auf Wunsch DNS-Einträge bei
Cloudflare und liefert eine Web-Oberfläche auf `http://127.0.0.1:8470` aus.

## Voraussetzungen

- Linux mit Podman oder Docker
- Go 1.24 oder neuer zum Bauen (ein fertiges Paket folgt)
- Eine eigene Domain, bei der du DNS-Einträge setzen kannst

## Schnellstart

```bash
git clone https://github.com/niolox/xcluster.git
cd xcluster/core
go build -o ~/.local/bin/metaflared ./cmd/metaflared
metaflared                 # dann http://127.0.0.1:8470 öffnen
```

In der Oberfläche:

1. **Einstellungen:** E-Mail für Let's Encrypt eintragen. Liegt die Domain bei
   Cloudflare, ein API-Token für DNS eintragen. Hinter CGNAT stattdessen ein
   Tunnel-Token ([Anleitung](docs/CGNAT-Tunnel.md)).
2. **Neue App:** Vorlage wählen, Name und Adresse eingeben, installieren.
3. **Systemprüfung:** zeigt, ob Ports, öffentliche IP und DNS passen
   ([DNS und Portfreigabe](docs/DNS.md)).

Nur lokal ausprobieren: „Nur lokal testen“ anhaken und Adressen wie `blog.localhost` nutzen.

## Befehle

| Befehl | Zweck |
|---|---|
| `metaflared` | Kern starten (Oberfläche und API) |
| `metaflared status` | Apps und ihr Zustand |
| `metaflared doctor` | Engine, Ports, öffentliche IP, DNS prüfen |
| `metaflared backup <name>` | Datenbank-Dump und Dateien einer App sichern |
| `metaflared update <name>` | Sichern, neue Version holen, bei Fehler zurückrollen |

Dauerbetrieb als systemd-Benutzerdienst: [`core/packaging/metaflared.service`](core/packaging/metaflared.service).
Details, API und Aufbau: [`core/README.md`](core/README.md). Annahmen: [`docs/ANNAHMEN.md`](docs/ANNAHMEN.md).

## Wie es weitergeht

Laut [Architekturplan](https://claude.ai/artifact/EaeujaPG2J5vEpuX4NG4mw):
Phase 3 bringt Windows (über WSL2) und die Tunnel-Erkennung, Phase 4 eine
Android-Lite-Variante.
