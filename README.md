# xcluster / metaflare

Ziel des Projekts: Windows-, Linux- und Android-Geräte mit wenigen Befehlen zu
Self-Hosting-Servern machen (Medienserver, Webserver, Nextcloud, Immich,
WordPress), erreichbar über eine eigene Domain.

Dieser Stand ist der **erste MVP für Linux**: das Kommandozeilen-Tool
`metaflare` richtet einen **WordPress-Blog mit HTTPS unter deiner Domain** ein.

> **Neu: Go-Kern mit Web-Oberfläche** in [`core/`](core/README.md). Er betreibt
> mehrere Apps (WordPress, statische Seiten) hinter einem gemeinsamen Caddy,
> unterstützt Podman und Docker und setzt DNS-Einträge bei Cloudflare.
> Langfristig soll er das Python-Werkzeug ablösen.

## Was passiert technisch?

```
Internet ──> Router (Port 80/443) ──> Caddy (HTTPS, Let's Encrypt) ──> WordPress ──> MariaDB
                    oder
Internet ──> Cloudflare ──(ausgehender Tunnel, kein offener Port)──> WordPress ──> MariaDB
```

Alles läuft in Docker-Containern. Pro Seite legt `metaflare` einen Ordner an
(Standard `~/metaflare/<domain>`) mit `docker-compose.yml`, `Caddyfile`,
`.env` (zufällige Passwörter, nur für dich lesbar) und `data/` (alle Daten).

## Voraussetzungen

- Linux mit Docker und dem Compose-Plugin (`metaflare doctor` prüft das)
- Python 3.9 oder neuer (keine weiteren Pakete nötig)
- Eine eigene Domain, bei der du DNS-Einträge setzen kannst

## Installation

```bash
git clone https://github.com/niolox/xcluster.git
cd xcluster
pipx install .            # oder: pip install --user .
# ohne Installation geht auch: python3 -m metaflare ...
```

## Schnellstart

**Variante A: Portweiterleitung (normaler Internetanschluss mit eigener IPv4)**

```bash
metaflare doctor                                   # Docker & Ports prüfen
metaflare init --domain blog.example.de --email du@example.de
metaflare dns                                      # zeigt, welchen DNS-Eintrag du brauchst
# DNS-Eintrag setzen, im Router 80 + 443 weiterleiten (siehe docs/DNS.md)
metaflare up
```

Dann `https://blog.example.de` öffnen und die WordPress-Einrichtung abschließen.

**Variante B: Cloudflare Tunnel (bei CGNAT / DS-Lite / keine Portfreigabe möglich)**

```bash
metaflare init --domain blog.example.de --mode tunnel --tunnel-token <TOKEN>
metaflare up
```

Wie man an das Token kommt: [docs/CGNAT-Tunnel.md](docs/CGNAT-Tunnel.md).

**Variante C: Nur lokal ausprobieren**

```bash
metaflare init --mode local --domain localhost --http-port 8080 --https-port 8443
metaflare up        # dann https://localhost:8443 (selbstsigniertes Zertifikat)
```

## Befehle

| Befehl | Zweck |
|---|---|
| `metaflare init` | Neue Seite anlegen (`--mode direct\|tunnel\|local`, `--www`, `--staging`) |
| `metaflare up` / `down` | Starten / Stoppen (Daten bleiben erhalten) |
| `metaflare status` | Zustand der Container |
| `metaflare logs [caddy\|wordpress\|db\|cloudflared] -f` | Logs |
| `metaflare dns` | DNS-Eintrag, öffentliche IP, CGNAT-Hinweise prüfen |
| `metaflare doctor` | Docker und Ports prüfen |
| `metaflare backup` | Datenbank-Dump + WordPress-Dateien nach `backups/` |
| `metaflare update` | Neue Images holen und neu starten |

Mehrere Seiten: jeweils mit `--dir <ordner>` ansprechen.

## Annahmen und Grenzen dieses MVP

Siehe [docs/ANNAHMEN.md](docs/ANNAHMEN.md).

## Tests

```bash
python3 -m unittest discover -s tests -t .
```

## Lizenz

Apache 2.0
