# Erreichbarkeit hinter CGNAT (Cloudflare Tunnel)

## Bin ich hinter CGNAT?

Viele Anschlüsse (Glasfaser, Kabel, Mobilfunk, DS-Lite) haben keine eigene
öffentliche IPv4. Dann kommen Anfragen aus dem Internet nie bei deinem Router an,
und Portweiterleitung funktioniert nicht.

Meist erledigt das der Kern: Ist UPnP im Router an, fragt er die WAN-IP selbst ab und
zeigt oben in der Oberfläche „Direkt erreichbar“ oder „Tunnel nötig“
(`GET /api/reachability`, auch in `metaflared doctor`).

Ohne UPnP prüfst du es von Hand:

1. `metaflared doctor` zeigt deine öffentliche IPv4 (und warnt, wenn sie im CGNAT-Bereich liegt).
2. Im Router die **WAN-/Internet-IP** ansehen (FRITZ!Box: *Übersicht* oder *Internet > Online-Monitor*).
3. Sind beide **verschieden**, oder beginnt die Router-IP mit `100.64.` bis `100.127.`,
   oder steht dort "DS-Lite": du bist hinter CGNAT.

## Lösung: Cloudflare Tunnel

`cloudflared` baut von deinem Rechner eine **ausgehende** Verbindung zu
Cloudflare auf. Besucher gehen zu Cloudflare, Cloudflare reicht die Anfrage
durch den Tunnel an deine App weiter. Es muss kein Port geöffnet werden,
HTTPS übernimmt Cloudflare.

**Voraussetzung:** Die Domain muss bei Cloudflare verwaltet werden
(kostenloser Plan reicht; Nameserver beim Domain-Anbieter auf Cloudflare umstellen).

Schritte (Stand Ende 2026, Menünamen können sich ändern):

1. Im Cloudflare-Dashboard zu **Zero Trust > Networks > Tunnels** gehen.
2. **Create a tunnel** > Typ **Cloudflared** > Namen vergeben.
3. Bei der Installationsanleitung "Docker" wählen und das **Token** aus dem
   angezeigten Befehl kopieren (die lange Zeichenkette nach `--token`).
4. In der Metaflare-Oberfläche unter Einstellungen das **Tunnel-Token** eintragen und
   speichern. Der Kern startet den Container `mf-cloudflared`.
5. Die App wie gewohnt installieren. In der App-Liste steht danach das
   **Tunnel-Ziel**, z. B. `http://mf-blog-wordpress:80`.
6. Im Tunnel unter **Public Hostname** hinzufügen:
   - Subdomain/Domain: `blog.example.de`
   - Service: Typ und URL aus dem Tunnel-Ziel (bei statischen Seiten zusätzlich
     unter *TLS* „No TLS Verify“ einschalten)

   Cloudflare legt dabei den DNS-Eintrag automatisch an.
7. `https://blog.example.de` öffnen.

Das Token ist ein Geheimnis. Es steht nur in der Zustandsdatei des Kerns (Rechte 600)
und wird von der Oberfläche nie wieder angezeigt.

## Alternativen (noch nicht eingebaut)

- **IPv6 direkt:** Bei DS-Lite hat der Rechner oft eine öffentliche IPv6. Ein
  AAAA-Eintrag plus Freigabe im Router reicht, aber Besucher ohne IPv6 erreichen
  die Seite dann nicht.
- **Eigener kleiner VPS als Relais** (z.B. WireGuard + Reverse-Proxy, oder
  Projekte wie Pangolin oder frp): keine Abhängigkeit von Cloudflare, kostet aber
  ein paar Euro im Monat.
- **Tailscale Funnel:** sehr einfach, aber nur unter einer `*.ts.net`-Adresse,
  nicht unter der eigenen Domain.
