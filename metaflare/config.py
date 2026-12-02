"""Site configuration: validation and persistence."""

from __future__ import annotations

import json
import re
from dataclasses import asdict, dataclass, field
from pathlib import Path

MODES = ("direct", "tunnel", "local")

_DOMAIN_RE = re.compile(
    r"^(?=.{1,253}$)(?!-)([a-z0-9-]{1,63}(?<!-)\.)+[a-z]{2,63}$"
)
_EMAIL_RE = re.compile(r"^[^@\s]+@[^@\s]+\.[^@\s]+$")

CONFIG_FILE = "metaflare.json"


class ConfigError(ValueError):
    pass


@dataclass
class SiteConfig:
    domain: str
    email: str = ""
    mode: str = "direct"
    http_port: int = 80
    https_port: int = 443
    www_redirect: bool = False
    staging: bool = False
    app: str = "wordpress"
    extra: dict = field(default_factory=dict)

    @property
    def project_name(self) -> str:
        slug = re.sub(r"[^a-z0-9]+", "-", self.domain.lower()).strip("-")
        return f"metaflare-{slug}"[:60]

    def validate(self) -> None:
        self.domain = self.domain.strip().lower().rstrip(".")
        if self.mode not in MODES:
            raise ConfigError(f"Unbekannter Modus '{self.mode}'. Erlaubt: {', '.join(MODES)}")
        if self.mode == "local":
            if self.domain != "localhost" and not self.domain.endswith(".localhost"):
                raise ConfigError("Im Modus 'local' muss die Domain 'localhost' oder '*.localhost' sein.")
        elif not _DOMAIN_RE.match(self.domain):
            raise ConfigError(f"'{self.domain}' sieht nicht wie eine gültige Domain aus (z.B. blog.example.de).")
        if self.mode == "direct":
            if not _EMAIL_RE.match(self.email or ""):
                raise ConfigError("Für Let's-Encrypt-Zertifikate wird eine gültige E-Mail-Adresse benötigt (--email).")
        for p in (self.http_port, self.https_port):
            if not (1 <= int(p) <= 65535):
                raise ConfigError(f"Ungültiger Port: {p}")
        if self.app != "wordpress":
            raise ConfigError("Im MVP wird nur die App 'wordpress' unterstützt.")

    def save(self, site_dir: Path) -> None:
        (site_dir / CONFIG_FILE).write_text(json.dumps(asdict(self), indent=2) + "\n")

    @classmethod
    def load(cls, site_dir: Path) -> "SiteConfig":
        path = site_dir / CONFIG_FILE
        if not path.exists():
            raise ConfigError(
                f"Keine Seite in {site_dir} gefunden ({CONFIG_FILE} fehlt). "
                "Zuerst 'metaflare init' ausführen oder --dir angeben."
            )
        return cls(**json.loads(path.read_text()))
