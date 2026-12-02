# Annahmen und Grenzen des Linux-MVP

Diese Entscheidungen habe ich ohne Rückfrage getroffen. Alle lassen sich ändern.

1. **Sprache und Laufzeit:** Python 3 nur mit Standardbibliothek. Läuft auf fast
   jedem Linux ohne Zusatzpakete und lässt sich später auf Windows übertragen.
   Für Android wird ein anderer Ansatz nötig sein (dort gibt es kein Docker).
2. **Docker + Compose** als Grundlage. Jede App ist ein Satz Container, das macht
   Nextcloud, Immich usw. später zu "nur einer weiteren Vorlage".
3. **Caddy** als Reverse-Proxy, weil er HTTPS-Zertifikate von Let's Encrypt
   ohne Zusatzkonfiguration holt und erneuert.
4. **MariaDB 11.4 (LTS)** und `wordpress:6-apache`. Images auf Major-Version
   gepinnt; `metaflare update` holt Patches.
5. **Eine Seite pro Rechner im Modus `direct`**, weil Port 80/443 nur einmal
   belegt werden kann. Mehrere Seiten hinter einem gemeinsamen Caddy sind der
   nächste Schritt.
6. **Tunnel = Cloudflare Tunnel**, weil kostenlos und verbreitet. Setzt voraus,
   dass die Domain bei Cloudflare liegt.
7. **Öffentliche IP** wird über `api.ipify.org` ermittelt (nur bei `metaflare dns`).
8. **CGNAT** lässt sich vom Rechner aus nicht sicher erkennen; das Tool gibt
   eine Anleitung zum Vergleich mit der Router-WAN-IP.
9. **Daten** liegen als Ordner unter `~/metaflare/<domain>/data` (keine
   Docker-Volumes), damit Backups und Umzüge einfach sind.
10. **Kein DynDNS, keine automatischen Backups, keine grafische Oberfläche** im MVP.

## Getestet

- Unit-Tests für Konfiguration, Vorlagen, `init` und DNS-/CGNAT-Logik.
- Ende-zu-Ende im Modus `local`: Container starten, WordPress-Installation über
  HTTPS durch Caddy abgeschlossen, Links korrekt auf `https://`, `metaflare backup`
  erzeugt DB-Dump und Datei-Archiv.
- `caddy validate` für die erzeugte Caddyfile im Modus `direct` (mit `--www` und `--staging`),
  `docker compose config` für `direct` und `tunnel`.

## Nicht getestet

- Echtes Let's-Encrypt-Zertifikat mit echter Domain (braucht öffentlich erreichbaren Rechner).
- Echter Cloudflare Tunnel (braucht Cloudflare-Konto und Token).
