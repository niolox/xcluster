"""Templates for the generated site files (docker-compose.yml, Caddyfile, .env).

The files are rendered with plain ``str.format`` so the tool has no
dependencies beyond the Python standard library.
"""

from __future__ import annotations

from .config import SiteConfig

# ANNAHME: Diese Image-Tags sind bewusst auf Major-Versionen gepinnt, damit
# Sicherheitsupdates beim nächsten `metaflare update` automatisch kommen,
# ohne dass ein großer Versionssprung überraschend passiert.
IMAGES = {
    "wordpress": "wordpress:6-apache",
    "mariadb": "mariadb:11.4",
    "caddy": "caddy:2",
    "cloudflared": "cloudflare/cloudflared:latest",
}

# WordPress läuft hinter einem Reverse-Proxy (Caddy oder Cloudflare Tunnel),
# der TLS terminiert. Ohne diesen Schnipsel erzeugt WordPress http://-Links und
# es kommt zu Redirect-Schleifen.
_WP_CONFIG_EXTRA = (
    "if (isset($$_SERVER['HTTP_X_FORWARDED_PROTO']) && "
    "$$_SERVER['HTTP_X_FORWARDED_PROTO'] === 'https') { $$_SERVER['HTTPS'] = 'on'; }"
)


def render_env(cfg: SiteConfig, secrets: dict[str, str]) -> str:
    lines = [
        "# Von metaflare erzeugt. Enthält Passwörter: nicht teilen, nicht committen.",
        f"DOMAIN={cfg.domain}",
        f"ACME_EMAIL={cfg.email}",
        f"MODE={cfg.mode}",
        f"MYSQL_DATABASE=wordpress",
        f"MYSQL_USER=wordpress",
        f"MYSQL_PASSWORD={secrets['db_password']}",
        f"MYSQL_ROOT_PASSWORD={secrets['db_root_password']}",
    ]
    if cfg.mode == "tunnel":
        lines.append(f"TUNNEL_TOKEN={secrets.get('tunnel_token', '')}")
    return "\n".join(lines) + "\n"


def render_caddyfile(cfg: SiteConfig) -> str:
    global_opts = ["\temail {$ACME_EMAIL}"] if cfg.email else []
    if cfg.staging:
        global_opts.append(
            "\tacme_ca https://acme-staging-v02.api.letsencrypt.org/directory"
        )
    if cfg.mode == "local":
        # Lokaler Testmodus: Caddy stellt ein selbstsigniertes Zertifikat aus.
        global_opts.append("\tlocal_certs")

    site_addr = "{$DOMAIN}"
    blocks = [
        "{\n" + "\n".join(global_opts) + "\n}\n",
        f"{site_addr} {{\n"
        "\tencode zstd gzip\n"
        "\theader {\n"
        + ("" if cfg.mode == "local" else "\t\tStrict-Transport-Security \"max-age=31536000\"\n")
        + "\t\tX-Content-Type-Options nosniff\n"
        "\t\tReferrer-Policy strict-origin-when-cross-origin\n"
        "\t\t-Server\n"
        "\t}\n"
        "\treverse_proxy wordpress:80\n"
        "}\n",
    ]
    if cfg.www_redirect:
        blocks.append(
            "www.{$DOMAIN} {\n\tredir https://{$DOMAIN}{uri} permanent\n}\n"
        )
    return "\n".join(blocks)


def render_compose(cfg: SiteConfig) -> str:
    wp_extra = _WP_CONFIG_EXTRA
    parts = [
        f"# Von metaflare erzeugt für {cfg.domain} (Modus: {cfg.mode}).",
        f"name: {cfg.project_name}",
        "",
        "services:",
        "  db:",
        f"    image: {IMAGES['mariadb']}",
        "    restart: unless-stopped",
        "    environment:",
        "      MARIADB_DATABASE: ${MYSQL_DATABASE}",
        "      MARIADB_USER: ${MYSQL_USER}",
        "      MARIADB_PASSWORD: ${MYSQL_PASSWORD}",
        "      MARIADB_ROOT_PASSWORD: ${MYSQL_ROOT_PASSWORD}",
        "    volumes:",
        "      - ./data/db:/var/lib/mysql",
        "    healthcheck:",
        '      test: ["CMD", "healthcheck.sh", "--connect", "--innodb_initialized"]',
        "      interval: 10s",
        "      timeout: 5s",
        "      retries: 10",
        "    networks: [backend]",
        "",
        "  wordpress:",
        f"    image: {IMAGES['wordpress']}",
        "    restart: unless-stopped",
        "    depends_on:",
        "      db:",
        "        condition: service_healthy",
        "    environment:",
        "      WORDPRESS_DB_HOST: db:3306",
        "      WORDPRESS_DB_NAME: ${MYSQL_DATABASE}",
        "      WORDPRESS_DB_USER: ${MYSQL_USER}",
        "      WORDPRESS_DB_PASSWORD: ${MYSQL_PASSWORD}",
        f'      WORDPRESS_CONFIG_EXTRA: "{wp_extra}"',
        "    volumes:",
        "      - ./data/wordpress:/var/www/html",
        "    networks: [backend, frontend]",
        "",
    ]

    if cfg.mode in ("direct", "local"):
        parts += [
            "  caddy:",
            f"    image: {IMAGES['caddy']}",
            "    restart: unless-stopped",
            "    depends_on: [wordpress]",
            "    ports:",
            f'      - "{cfg.http_port}:80"',
            f'      - "{cfg.https_port}:443"',
            f'      - "{cfg.https_port}:443/udp"',
            "    environment:",
            "      DOMAIN: ${DOMAIN}",
            "      ACME_EMAIL: ${ACME_EMAIL}",
            "    volumes:",
            "      - ./Caddyfile:/etc/caddy/Caddyfile:ro",
            "      - ./data/caddy/data:/data",
            "      - ./data/caddy/config:/config",
            "    networks: [frontend]",
            "",
        ]
    elif cfg.mode == "tunnel":
        # Bei CGNAT: kein offener Port nötig. cloudflared baut eine ausgehende
        # Verbindung zu Cloudflare auf; Cloudflare terminiert HTTPS.
        parts += [
            "  cloudflared:",
            f"    image: {IMAGES['cloudflared']}",
            "    restart: unless-stopped",
            "    depends_on: [wordpress]",
            "    command: tunnel --no-autoupdate run",
            "    environment:",
            "      TUNNEL_TOKEN: ${TUNNEL_TOKEN}",
            "    networks: [frontend]",
            "",
        ]

    parts += [
        "networks:",
        "  frontend: {}",
        "  backend:",
        "    internal: true",
        "",
    ]
    return "\n".join(parts)
