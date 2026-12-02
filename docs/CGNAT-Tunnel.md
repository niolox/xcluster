# Erreichbarkeit hinter CGNAT (Modus `tunnel`)

## Bin ich hinter CGNAT?

Viele Anschlüsse (Glasfaser, Kabel, Mobilfunk, DS-Lite) haben keine eigene
öffentliche IPv4. Dann kommen Anfragen aus dem Internet nie bei deinem Router an,
und Portweiterleitung funktioniert nicht.

So prüfst du es:

1. `metaflare dns` zeigt deine öffentliche IPv4.
2. Im Router die **WAN-/Internet-IP** ansehen (FRITZ!Box: *Übersicht* oder *Internet > Online-Monitor*).
3. Sind beide **verschieden**, oder beginnt die Router-IP mit `100.64.` bis `100.127.`,
   oder steht dort "DS-Lite": du bist hinter CGNAT.

## Lösung: Cloudflare Tunnel

`cloudflared` baut von deinem Rechner eine **ausgehende** Verbindung zu
Cloudflare auf. Besucher gehen zu Cloudflare, Cloudflare reicht die Anfrage
durch den Tunnel an WordPress weiter. Es muss kein Port geöffnet werden,
HTTPS übernimmt Cloudflare.

**Voraussetzung:** Die Domain muss bei Cloudflare verwaltet werden
(kostenloser Plan reicht; Nameserver beim Domain-Anbieter auf Cloudflare umstellen).

Schritte (Stand Ende 2026, Menünamen können sich ändern):

1. Im Cloudflare-Dashboard zu **Zero Trust > Networks > Tunnels** gehen.
2. **Create a tunnel** > Typ **Cloudflared** > Namen vergeben.
3. Bei der Installationsanleitung "Docker" wählen und das **Token** aus dem
   angezeigten Befehl kopieren (die lange Zeichenkette nach `--token`).
4. Seite anlegen und starten:
   ```bash
   metaflare init --domain blog.example.de --mode tunnel --tunnel-token <TOKEN>
   metaflare up
   ```
5. Im Tunnel unter **Public Hostname** hinzufügen:
   - Subdomain/Domain: `blog.example.de`
   - Service: `HTTP`, URL: `wordpress:80`

   Cloudflare legt dabei den DNS-Eintrag automatisch an.
6. `https://blog.example.de` öffnen.

Das Token ist ein Geheimnis. Es steht nur in der `.env` der Seite (Rechte 600).

## Alternativen (nicht im MVP eingebaut)

- **IPv6 direkt:** Bei DS-Lite hat der Rechner oft eine öffentliche IPv6. Ein
  AAAA-Eintrag plus Freigabe im Router reicht, aber Besucher ohne IPv6 erreichen
  die Seite dann nicht.
- **Eigener kleiner VPS als Relais** (z.B. WireGuard + Reverse-Proxy, oder
  Projekte wie Pangolin oder frp): keine Abhängigkeit von Cloudflare, kostet aber
  ein paar Euro im Monat.
- **Tailscale Funnel:** sehr einfach, aber nur unter einer `*.ts.net`-Adresse,
  nicht unter der eigenen Domain.
