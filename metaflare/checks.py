"""System and network checks ("metaflare doctor" / "metaflare dns")."""

from __future__ import annotations

import ipaddress
import shutil
import socket
import subprocess
import urllib.request
from dataclasses import dataclass

# ANNAHME: Für die Ermittlung der öffentlichen IP wird ein externer Dienst
# genutzt. ipify ist verbreitet und liefert nur die IP als Text zurück.
PUBLIC_IPV4_URL = "https://api.ipify.org"
PUBLIC_IPV6_URL = "https://api6.ipify.org"

CGNAT_NET = ipaddress.ip_network("100.64.0.0/10")


@dataclass
class Check:
    name: str
    ok: bool
    detail: str = ""
    hint: str = ""
    warn_only: bool = False

    def line(self) -> str:
        mark = "OK  " if self.ok else ("WARN" if self.warn_only else "FEHL")
        out = f"[{mark}] {self.name}"
        if self.detail:
            out += f": {self.detail}"
        if not self.ok and self.hint:
            out += "\n       -> " + self.hint.replace("\n", "\n          ")
        return out


def compose_cmd() -> list[str] | None:
    """Return the docker compose invocation available on this host."""
    if shutil.which("docker"):
        r = subprocess.run(
            ["docker", "compose", "version"], capture_output=True, text=True
        )
        if r.returncode == 0:
            return ["docker", "compose"]
    if shutil.which("docker-compose"):
        return ["docker-compose"]
    return None


def check_docker() -> list[Check]:
    checks = []
    has_docker = shutil.which("docker") is not None
    checks.append(
        Check(
            "Docker installiert",
            has_docker,
            hint="Docker installieren: https://docs.docker.com/engine/install/ "
            "(oder 'curl -fsSL https://get.docker.com | sh').",
        )
    )
    if not has_docker:
        return checks
    r = subprocess.run(["docker", "info"], capture_output=True, text=True)
    checks.append(
        Check(
            "Docker-Dienst erreichbar",
            r.returncode == 0,
            detail="" if r.returncode == 0 else (r.stderr.strip().splitlines() or ["?"])[-1],
            hint="Dienst starten ('sudo systemctl enable --now docker') und Benutzer "
            "zur Gruppe 'docker' hinzufügen ('sudo usermod -aG docker $USER', danach neu anmelden).",
        )
    )
    checks.append(
        Check(
            "Docker Compose verfügbar",
            compose_cmd() is not None,
            hint="Compose-Plugin installieren (Paket 'docker-compose-plugin').",
        )
    )
    return checks


def port_free(port: int) -> bool:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        try:
            s.bind(("0.0.0.0", port))
        except OSError:
            return False
    return True


def check_ports(ports: list[int]) -> list[Check]:
    out = []
    for p in ports:
        free = port_free(p)
        out.append(
            Check(
                f"Port {p} frei",
                free,
                detail="" if free else "wird schon benutzt (oder fehlende Rechte)",
                hint=f"Prüfen mit 'sudo ss -tlnp | grep :{p}'. Läuft schon ein Webserver "
                "(apache2/nginx)? Dann stoppen oder metaflare läuft bereits.",
                warn_only=True,
            )
        )
    return out


def public_ip(url: str, timeout: float = 5.0) -> str | None:
    try:
        with urllib.request.urlopen(url, timeout=timeout) as r:
            ip = r.read().decode().strip()
        ipaddress.ip_address(ip)
        return ip
    except Exception:
        return None


def resolve(domain: str) -> tuple[set[str], set[str]]:
    v4, v6 = set(), set()
    try:
        for fam, _, _, _, addr in socket.getaddrinfo(domain, None):
            if fam == socket.AF_INET:
                v4.add(addr[0])
            elif fam == socket.AF_INET6:
                v6.add(addr[0])
    except socket.gaierror:
        pass
    return v4, v6


def local_ipv4() -> str | None:
    """LAN address of the default route (no packets are actually sent)."""
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as s:
            s.connect(("192.0.2.1", 80))
            return s.getsockname()[0]
    except OSError:
        return None


def is_cgnat(ip: str | None) -> bool:
    return bool(ip) and ipaddress.ip_address(ip) in CGNAT_NET


def check_dns(domain: str, mode: str) -> list[Check]:
    out: list[Check] = []
    pub4 = public_ip(PUBLIC_IPV4_URL)
    pub6 = public_ip(PUBLIC_IPV6_URL)
    lan = local_ipv4()
    out.append(Check("Öffentliche IPv4", pub4 is not None, detail=pub4 or "nicht ermittelbar",
                     hint="Keine Internetverbindung oder IPv4 fehlt (DS-Lite?).", warn_only=True))
    if pub6:
        out.append(Check("Öffentliche IPv6", True, detail=pub6))
    if lan:
        out.append(Check("Lokale IP (für Portweiterleitung im Router)", True, detail=lan))

    if mode == "tunnel":
        out.append(Check("DNS", True, detail="Tunnel-Modus: DNS-Eintrag legt Cloudflare beim Anlegen "
                         "des Public Hostnames automatisch an."))
        return out

    a, aaaa = resolve(domain)
    if not a and not aaaa:
        out.append(Check(
            f"DNS-Eintrag für {domain}", False, detail="kein A/AAAA-Eintrag gefunden",
            hint=f"Beim Domain-Anbieter einen A-Eintrag anlegen: {domain} -> {pub4 or '<deine öffentliche IP>'}"
            + (f"\nOptional AAAA: {domain} -> <IPv6 dieses Rechners>" if pub6 else "")
            + "\nÄnderungen brauchen oft einige Minuten bis Stunden (TTL).",
        ))
    else:
        match = bool(pub4 and pub4 in a) or bool(pub6 and pub6 in aaaa)
        out.append(Check(
            f"DNS-Eintrag für {domain}", match,
            detail="A=" + (",".join(sorted(a)) or "-") + " AAAA=" + (",".join(sorted(aaaa)) or "-"),
            hint=f"Der Eintrag zeigt nicht auf diese öffentliche IP ({pub4 or pub6}). "
            "A-Eintrag beim Domain-Anbieter korrigieren. Bei wechselnder IP: DynDNS nutzen "
            "(siehe docs/DNS.md). Hinter Cloudflare-Proxy (orange Wolke) ist das normal.",
            warn_only=True,
        ))

    if is_cgnat(pub4):
        out.append(Check("CGNAT", False, detail=f"öffentliche IP {pub4} liegt im CGNAT-Bereich",
                         hint="Von außen nicht per IPv4 erreichbar. Tunnel-Modus nutzen: "
                         "'metaflare init --mode tunnel ...' (siehe docs/CGNAT-Tunnel.md)."))
    else:
        out.append(Check(
            "CGNAT-Verdacht", True, warn_only=True,
            detail="nicht automatisch feststellbar. Im Router die WAN-IP ansehen: Ist sie anders als "
            f"{pub4 or 'die öffentliche IP'} oder beginnt sie mit 100.64-100.127, bist du hinter CGNAT.",
        ))
    return out
