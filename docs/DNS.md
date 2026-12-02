# DNS-Eintrag und Portfreigabe (ohne Tunnel)

## 1. Öffentliche IP herausfinden

```bash
metaflared doctor
```

zeigt deine öffentliche IPv4 (und IPv6, falls vorhanden) und prüft, ob die DNS-Einträge
deiner Apps schon auf dieses Gerät zeigen. Dasselbe geht in der Oberfläche über
„Systemprüfung“.

**Einfacher Weg:** Liegt die Domain bei Cloudflare, trage in den Einstellungen ein
Cloudflare-API-Token ein (Berechtigung *Zone > DNS > Edit*). Dann legt der Kern die
Einträge selbst an und hält sie aktuell, Schritt 2 und 4 entfallen.

## 2. DNS-Eintrag beim Domain-Anbieter setzen

Im Kundenbereich deines Anbieters (z.B. IONOS, Strato, Netcup, INWX, Cloudflare)
bei der Domain einen Eintrag anlegen:

| Typ | Name | Wert | TTL |
|---|---|---|---|
| A | `blog` (bzw. `@` für die Hauptdomain) | deine öffentliche IPv4 | 300 |
| AAAA (optional) | `blog` | IPv6 **dieses Rechners** (nicht des Routers) | 300 |
| CNAME (nur mit www-Umleitung) | `www.blog` | `blog.example.de.` | 300 |

Danach `metaflared doctor` erneut ausführen, bis der Eintrag als OK angezeigt wird.
Je nach Anbieter dauert das wenige Minuten bis einige Stunden.

> Wenn die Domain bei Cloudflare liegt: Für den ersten Start die Wolke auf
> "DNS only" (grau) stellen, damit Let's Encrypt das Zertifikat ausstellen kann.

## 3. Ports im Router freigeben

Im Router (z.B. FRITZ!Box: *Internet > Freigaben > Portfreigaben*) für diesen Rechner freigeben:

- TCP 80 -> lokale IP, Port 80 (nötig für Let's Encrypt und Umleitung auf HTTPS)
- TCP 443 -> lokale IP, Port 443
- UDP 443 -> lokale IP, Port 443 (optional, für HTTP/3)

Tipp: Dem Rechner im Router eine feste lokale IP geben, sonst stimmt die Freigabe nach einem Neustart evtl. nicht mehr.

Falls die Linux-Firewall aktiv ist:

```bash
sudo ufw allow 80/tcp && sudo ufw allow 443
```

## 4. Wechselnde öffentliche IP (DynDNS)

Private Anschlüsse bekommen oft täglich eine neue IP. Dann den A-Eintrag
automatisch aktualisieren lassen:

- eingebaut: mit Cloudflare-API-Token prüft der Kern alle 10 Minuten die IP und
  aktualisiert A- und AAAA-Einträge (`-dyndns-interval` ändert den Abstand)
- sonst über die DynDNS-Funktion des Routers (FRITZ!Box: *Internet > Freigaben > DynDNS*),
  wenn dein Domain-Anbieter DynDNS anbietet

## Fehlersuche

- `docker logs mf-caddy` (bzw. `podman logs mf-caddy`) zeigt, warum ein Zertifikat
  nicht ausgestellt wurde (meist: DNS zeigt noch nicht auf dich oder Port 80 ist nicht
  weitergeleitet).
- Beim Ausprobieren in den Einstellungen „Test-Zertifikate“ anhaken, um nicht in die
  Rate-Limits von Let's Encrypt zu laufen. Danach den Haken entfernen; Caddy holt
  dann echte Zertifikate.
