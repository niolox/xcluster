"""metaflare command line interface (Linux MVP)."""

from __future__ import annotations

import argparse
import datetime as dt
import os
import secrets
import subprocess
import sys
from pathlib import Path

from . import __version__, checks
from .config import CONFIG_FILE, MODES, ConfigError, SiteConfig
from .templates import render_caddyfile, render_compose, render_env

DEFAULT_ROOT = Path(os.environ.get("METAFLARE_HOME", Path.home() / "metaflare"))


def _site_dir(args) -> Path:
    if args.dir:
        return Path(args.dir).expanduser().resolve()
    # Ohne --dir: falls genau eine Seite existiert, diese nehmen.
    if DEFAULT_ROOT.is_dir():
        sites = [p for p in DEFAULT_ROOT.iterdir() if (p / CONFIG_FILE).exists()]
        if len(sites) == 1:
            return sites[0]
        if len(sites) > 1:
            names = ", ".join(sorted(p.name for p in sites))
            raise ConfigError(f"Mehrere Seiten gefunden ({names}). Bitte mit --dir auswählen.")
    raise ConfigError("Keine Seite gefunden. Zuerst 'metaflare init --domain ...' ausführen.")


def _ask(prompt: str, default: str = "") -> str:
    suffix = f" [{default}]" if default else ""
    val = input(f"{prompt}{suffix}: ").strip()
    return val or default


def _compose(site: Path, *cmd: str, check: bool = True) -> int:
    base = checks.compose_cmd()
    if base is None:
        raise ConfigError("Docker Compose nicht gefunden. 'metaflare doctor' zeigt, was fehlt.")
    r = subprocess.run([*base, *cmd], cwd=site)
    if check and r.returncode != 0:
        raise ConfigError(f"'{' '.join(base + list(cmd))}' ist fehlgeschlagen (Code {r.returncode}).")
    return r.returncode


def _print_checks(items) -> bool:
    ok = True
    for c in items:
        print(c.line())
        if not c.ok and not c.warn_only:
            ok = False
    return ok


# ---------------------------------------------------------------- commands


def cmd_init(args) -> int:
    interactive = sys.stdin.isatty() and not args.yes
    domain = args.domain or (interactive and _ask("Domain (z.B. blog.example.de)")) or ""
    mode = args.mode
    email = args.email or ""
    if mode == "direct" and not email and interactive:
        email = _ask("E-Mail für Let's Encrypt (Ablaufwarnungen)")
    token = args.tunnel_token or os.environ.get("TUNNEL_TOKEN", "")
    if mode == "tunnel" and not token and interactive:
        token = _ask("Cloudflare-Tunnel-Token (siehe docs/CGNAT-Tunnel.md)")

    cfg = SiteConfig(
        domain=domain,
        email=email,
        mode=mode,
        http_port=args.http_port,
        https_port=args.https_port,
        www_redirect=args.www,
        staging=args.staging,
    )
    cfg.validate()
    if mode == "tunnel" and not token:
        raise ConfigError("Im Tunnel-Modus wird ein Token benötigt (--tunnel-token oder Umgebungsvariable TUNNEL_TOKEN).")

    site = Path(args.dir).expanduser().resolve() if args.dir else DEFAULT_ROOT / cfg.domain
    if (site / CONFIG_FILE).exists() and not args.force:
        raise ConfigError(f"In {site} gibt es schon eine Seite. Mit --force überschreiben (Daten bleiben erhalten).")
    site.mkdir(parents=True, exist_ok=True)

    env_path = site / ".env"
    sec = {}
    if env_path.exists():
        # Passwörter bei --force behalten, sonst passt die bestehende DB nicht mehr.
        for line in env_path.read_text().splitlines():
            if "=" in line and not line.startswith("#"):
                k, v = line.split("=", 1)
                if k == "MYSQL_PASSWORD":
                    sec["db_password"] = v
                elif k == "MYSQL_ROOT_PASSWORD":
                    sec["db_root_password"] = v
                elif k == "TUNNEL_TOKEN" and not token:
                    token = v
    sec.setdefault("db_password", secrets.token_urlsafe(24))
    sec.setdefault("db_root_password", secrets.token_urlsafe(24))
    if token:
        sec["tunnel_token"] = token

    old_umask = os.umask(0o077)
    try:
        env_path.write_text(render_env(cfg, sec))
    finally:
        os.umask(old_umask)
    env_path.chmod(0o600)
    (site / "docker-compose.yml").write_text(render_compose(cfg))
    if mode in ("direct", "local"):
        (site / "Caddyfile").write_text(render_caddyfile(cfg))
    (site / "data").mkdir(exist_ok=True)
    cfg.save(site)

    print(f"Seite angelegt in {site}\n")
    print("Nächste Schritte:")
    if mode == "direct":
        print(f"  1. DNS: A-Eintrag {cfg.domain} -> deine öffentliche IP   (prüfen: metaflare dns --dir {site})")
        print("  2. Router: Ports 80 und 443 (TCP, 443 auch UDP) an diesen Rechner weiterleiten")
        print(f"  3. Starten: metaflare up --dir {site}")
    elif mode == "tunnel":
        print("  1. Im Cloudflare-Dashboard beim Tunnel einen Public Hostname anlegen:")
        print(f"     {cfg.domain} -> Service http://wordpress:80")
        print(f"  2. Starten: metaflare up --dir {site}")
    else:
        print(f"  1. Starten: metaflare up --dir {site}")
        print(f"  2. Öffnen:  https://{cfg.domain}:{cfg.https_port}  (selbstsigniertes Zertifikat)")
    return 0


def cmd_up(args) -> int:
    site = _site_dir(args)
    cfg = SiteConfig.load(site)
    if cfg.mode in ("direct", "local") and not args.skip_checks:
        _print_checks(checks.check_ports([cfg.http_port, cfg.https_port]))
    _compose(site, "up", "-d")
    url = f"https://{cfg.domain}" + (f":{cfg.https_port}" if cfg.https_port != 443 else "")
    print(f"\nLäuft. Erster Aufruf von {url} startet die WordPress-Einrichtung.")
    if cfg.mode == "direct":
        print("Das HTTPS-Zertifikat holt Caddy beim ersten Start automatisch (dauert ein paar Sekunden).")
        print("Probleme? 'metaflare logs caddy' zeigt Fehler von Let's Encrypt.")
    return 0


def cmd_down(args) -> int:
    _compose(_site_dir(args), "down")
    return 0


def cmd_status(args) -> int:
    site = _site_dir(args)
    cfg = SiteConfig.load(site)
    print(f"Seite:  {cfg.domain}  (Modus: {cfg.mode})\nOrdner: {site}\n")
    return _compose(site, "ps", check=False)


def cmd_logs(args) -> int:
    cmd = ["logs", "--tail", str(args.tail)]
    if args.follow:
        cmd.append("-f")
    if args.service:
        cmd.append(args.service)
    return _compose(_site_dir(args), *cmd, check=False)


def cmd_update(args) -> int:
    site = _site_dir(args)
    _compose(site, "pull")
    _compose(site, "up", "-d")
    return 0


def cmd_backup(args) -> int:
    site = _site_dir(args)
    stamp = dt.datetime.now().strftime("%Y%m%d-%H%M%S")
    bdir = site / "backups"
    bdir.mkdir(exist_ok=True)
    sql = bdir / f"db-{stamp}.sql"
    base = checks.compose_cmd()
    if base is None:
        raise ConfigError("Docker Compose nicht gefunden.")
    with open(sql, "wb") as f:
        r = subprocess.run(
            [*base, "exec", "-T", "db", "sh", "-c",
             'mariadb-dump -u root -p"$MARIADB_ROOT_PASSWORD" --single-transaction --databases "$MARIADB_DATABASE"'],
            cwd=site, stdout=f,
        )
    if r.returncode != 0:
        sql.unlink(missing_ok=True)
        raise ConfigError("Datenbank-Dump fehlgeschlagen. Läuft die Seite? ('metaflare status')")
    os.chmod(sql, 0o600)
    tar = bdir / f"wordpress-{stamp}.tar.gz"
    # Dateien gehören www-data im Container; daher tar im Container ausführen.
    with open(tar, "wb") as f:
        r = subprocess.run([*base, "exec", "-T", "wordpress", "tar", "czf", "-", "-C", "/var/www/html", "."],
                           cwd=site, stdout=f)
    if r.returncode != 0:
        tar.unlink(missing_ok=True)
        raise ConfigError("Sichern der WordPress-Dateien fehlgeschlagen.")
    os.chmod(tar, 0o600)
    print(f"Backup erstellt:\n  {sql}\n  {tar}")
    return 0


def cmd_doctor(args) -> int:
    ok = _print_checks(checks.check_docker())
    try:
        site = _site_dir(args)
        cfg = SiteConfig.load(site)
    except ConfigError:
        cfg = None
    if cfg and cfg.mode in ("direct", "local"):
        ok &= _print_checks(checks.check_ports([cfg.http_port, cfg.https_port]))
    elif cfg is None:
        ok &= _print_checks(checks.check_ports([80, 443]))
    return 0 if ok else 1


def cmd_dns(args) -> int:
    if args.domain:
        domain, mode = args.domain, "direct"
    else:
        cfg = SiteConfig.load(_site_dir(args))
        domain, mode = cfg.domain, cfg.mode
    return 0 if _print_checks(checks.check_dns(domain, mode)) else 1


# ------------------------------------------------------------------ parser


def build_parser() -> argparse.ArgumentParser:
    p = argparse.ArgumentParser(
        prog="metaflare",
        description="Macht einen Linux-Rechner zum Self-Hosting-Server (MVP: WordPress mit HTTPS unter eigener Domain).",
    )
    p.add_argument("--version", action="version", version=f"metaflare {__version__}")
    sub = p.add_subparsers(dest="command", required=True)

    def add(name, func, help_):
        sp = sub.add_parser(name, help=help_, description=help_)
        sp.add_argument("--dir", help=f"Ordner der Seite (Standard: {DEFAULT_ROOT}/<domain>)")
        sp.set_defaults(func=func)
        return sp

    sp = add("init", cmd_init, "Neue WordPress-Seite anlegen")
    sp.add_argument("--domain", help="z.B. blog.example.de")
    sp.add_argument("--email", help="E-Mail für Let's Encrypt (nur Modus 'direct')")
    sp.add_argument("--mode", choices=MODES, default="direct",
                    help="direct: Portweiterleitung + Let's Encrypt | tunnel: Cloudflare Tunnel (bei CGNAT) | "
                    "local: nur lokal testen mit selbstsigniertem Zertifikat")
    sp.add_argument("--tunnel-token", help="Token des Cloudflare-Tunnels (Modus 'tunnel')")
    sp.add_argument("--www", action="store_true", help="www.<domain> auf <domain> umleiten")
    sp.add_argument("--staging", action="store_true",
                    help="Let's-Encrypt-Testumgebung nutzen (zum Ausprobieren, Zertifikat ist nicht vertrauenswürdig)")
    sp.add_argument("--http-port", type=int, default=80)
    sp.add_argument("--https-port", type=int, default=443)
    sp.add_argument("--force", action="store_true", help="Bestehende Konfiguration überschreiben")
    sp.add_argument("-y", "--yes", action="store_true", help="Nicht nachfragen")

    sp = add("up", cmd_up, "Seite starten")
    sp.add_argument("--skip-checks", action="store_true")
    add("down", cmd_down, "Seite stoppen (Daten bleiben erhalten)")
    add("status", cmd_status, "Zustand der Container anzeigen")
    sp = add("logs", cmd_logs, "Logs anzeigen")
    sp.add_argument("service", nargs="?", choices=["db", "wordpress", "caddy", "cloudflared"])
    sp.add_argument("-f", "--follow", action="store_true")
    sp.add_argument("--tail", type=int, default=100)
    add("update", cmd_update, "Neue Container-Images holen und neu starten")
    add("backup", cmd_backup, "Datenbank und WordPress-Dateien sichern")
    add("doctor", cmd_doctor, "Voraussetzungen prüfen (Docker, Ports)")
    sp = add("dns", cmd_dns, "DNS-Eintrag, öffentliche IP und CGNAT prüfen")
    sp.add_argument("--domain", help="Domain direkt prüfen statt der konfigurierten")
    return p


def main(argv: list[str] | None = None) -> int:
    args = build_parser().parse_args(argv)
    try:
        return args.func(args)
    except ConfigError as e:
        print(f"Fehler: {e}", file=sys.stderr)
        return 2
    except KeyboardInterrupt:
        return 130
