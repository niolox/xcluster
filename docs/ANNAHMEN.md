# Annahmen und Grenzen

Diese Entscheidungen stammen aus dem Architekturplan oder wurden beim Bau des
Go-Kerns ohne Rückfrage getroffen. Alle lassen sich ändern.

1. **Sprache:** Go ohne externe Module. Eine statische Datei für Linux (amd64/arm64),
   später auch für die WSL2-Distribution unter Windows und die Android-Lite-Variante.
   Der frühere Python-MVP wurde nach der Migration entfernt (Entscheidung vom 3.12.2026).
2. **Container:** Docker- oder Podman-API direkt, ohne Docker Compose. Jede App ist
   eine Vorlage aus mehreren Containern in einem eigenen Netzwerk.
3. **Caddy** als gemeinsamer Reverse-Proxy für alle Apps, weil er HTTPS-Zertifikate
   von Let's Encrypt ohne Zusatzkonfiguration holt und per Admin-API umkonfigurierbar ist.
4. **Images auf Major-Versionen gepinnt** (`mariadb:11.4`, `wordpress:6-apache`,
   `nextcloud:32-apache`, `jellyfin/jellyfin:10.11`, `caddy:2`). Updates holen nur Patches
   innerhalb dieser Version; ein Versionssprung braucht eine neue Vorlage.
   **Immich ist auf v2 gepinnt**, obwohl v3 erschienen ist: Für v3 konnte ich die offizielle
   Compose-Datei nicht abrufen und die passende Datenbank-Version nicht prüfen.
5. **Daten als Ordner** unter `~/metaflare/apps/<name>/data` (keine Docker-Volumes),
   damit Backups und Umzüge einfach sind. Entfernen einer App löscht keine Daten.
6. **Backups** laufen in den Containern (Datenbank-Dump, `tar` der Dateien), damit
   Dateirechte im Container kein Problem sind. Ziel: `~/metaflare/backups/<name>/<zeit>/`.
7. **Tunnel = Cloudflare Tunnel**, weil kostenlos und verbreitet. Setzt voraus, dass
   die Domain bei Cloudflare liegt.
8. **DNS-Automatik nur für Cloudflare.** Andere Anbieter: Einträge von Hand, der Kern
   prüft sie mit `metaflared doctor`.
9. **Öffentliche IP** über `api.ipify.org` / `api6.ipify.org`.
10. **CGNAT-Erkennung über UPnP:** Der Kern vergleicht die WAN-IP des Routers (UPnP IGD) mit der
    öffentlichen IP. Ist UPnP im Router aus, bleibt das Ergebnis „unklar“ mit Anleitung zur Prüfung.
    Ein zweiter Router davor (private WAN-IP) gilt als „Tunnel empfohlen“.
11. **Oberfläche ohne Login**, dafür nur auf 127.0.0.1 erreichbar.
12. **Automatische Backups** laufen einmal am Tag ab der eingestellten Stunde (Ortszeit des
    Geräts); war das Gerät aus, wird nachgeholt. Standard: aus, 7 Backups behalten.
13. **Nextcloud** bekommt ein Upload-Limit von 16 GB und vertraut den privaten Netzen
    (10/8, 172.16/12, 192.168/16) als Proxy, weil Caddy dort sitzt.

14. **Automatische Portfreigabe per UPnP ist aus**, bis sie in den Einstellungen eingeschaltet wird,
    weil sie Ports im Router öffnet. Im Tunnel-Modus gibt der Kern nichts frei.
15. **Windows nutzt eine eigene WSL2-Distribution auf Alpine-Basis** (klein, Podman im Paketangebot),
    nicht Docker Desktop. Podman läuft dort rootful, weil die Distribution nur Metaflare dient.
    Das Alpine-Abbild wird immer in der aktuellen stabilen Version geladen und per SHA-256 aus der
    offiziellen Release-Liste geprüft, statt eine Version fest einzutragen.
16. **Gespiegeltes WSL-Netzwerk** wird für alle WSL-Distributionen des Nutzers eingeschaltet (die
    Einstellung gilt global). Der Starter fragt vor dem nötigen WSL-Neustart und sichert `.wslconfig`.
17. **Windows-Autostart per Aufgabenplanung bei der Anmeldung**, nicht als Windows-Dienst: WSL läuft
    pro Benutzer, ein Dienst bräuchte zusätzliche Rechte. Der Server läuft also nur, solange der
    Benutzer angemeldet ist.

Was getestet ist und was nicht, steht in [`core/README.md`](../core/README.md#getestet).
