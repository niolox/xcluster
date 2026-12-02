import json
import os
import stat
import tempfile
import unittest
from pathlib import Path
from unittest import mock

from metaflare import checks
from metaflare.cli import main
from metaflare.config import ConfigError, SiteConfig
from metaflare.templates import render_caddyfile, render_compose


class ConfigTests(unittest.TestCase):
    def test_valid_direct(self):
        c = SiteConfig(domain="Blog.Example.DE.", email="a@b.de")
        c.validate()
        self.assertEqual(c.domain, "blog.example.de")
        self.assertEqual(c.project_name, "metaflare-blog-example-de")

    def test_invalid_domain(self):
        for d in ["", "localhost", "foo", "-a.de", "a..de", "http://a.de"]:
            with self.subTest(d=d), self.assertRaises(ConfigError):
                SiteConfig(domain=d, email="a@b.de").validate()

    def test_direct_needs_email(self):
        with self.assertRaises(ConfigError):
            SiteConfig(domain="a.de").validate()

    def test_tunnel_no_email_needed(self):
        SiteConfig(domain="a.de", mode="tunnel").validate()

    def test_local_requires_localhost(self):
        SiteConfig(domain="localhost", mode="local").validate()
        with self.assertRaises(ConfigError):
            SiteConfig(domain="a.de", mode="local").validate()


class TemplateTests(unittest.TestCase):
    def test_direct_compose_has_caddy_and_ports(self):
        y = render_compose(SiteConfig(domain="a.de", email="x@y.de"))
        self.assertIn("caddy:", y)
        self.assertIn('"80:80"', y)
        self.assertIn('"443:443/udp"', y)
        self.assertNotIn("cloudflared", y)
        # $ muss für Compose als $$ escaped sein
        self.assertIn("$$_SERVER", y)

    def test_tunnel_compose_has_no_open_ports(self):
        y = render_compose(SiteConfig(domain="a.de", mode="tunnel"))
        self.assertIn("cloudflared:", y)
        self.assertNotIn("ports:", y)

    def test_caddyfile_options(self):
        c = render_caddyfile(SiteConfig(domain="a.de", email="x@y.de", staging=True, www_redirect=True))
        self.assertIn("acme-staging", c)
        self.assertIn("www.{$DOMAIN}", c)
        self.assertIn("reverse_proxy wordpress:80", c)
        local = render_caddyfile(SiteConfig(domain="localhost", mode="local"))
        self.assertIn("local_certs", local)
        self.assertNotIn("email", local)


class InitTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.dir = Path(self.tmp.name) / "site"

    def tearDown(self):
        self.tmp.cleanup()

    def run_cli(self, *args):
        with mock.patch("sys.stdin.isatty", return_value=False):
            return main(list(args))

    def test_init_direct_writes_files(self):
        rc = self.run_cli("init", "--domain", "blog.example.de", "--email", "a@b.de", "--dir", str(self.dir))
        self.assertEqual(rc, 0)
        for f in ["docker-compose.yml", "Caddyfile", ".env", "metaflare.json"]:
            self.assertTrue((self.dir / f).exists(), f)
        mode = stat.S_IMODE(os.stat(self.dir / ".env").st_mode)
        self.assertEqual(mode, 0o600)
        env = (self.dir / ".env").read_text()
        self.assertIn("DOMAIN=blog.example.de", env)
        self.assertRegex(env, r"MYSQL_PASSWORD=\S{20,}")
        self.assertEqual(json.loads((self.dir / "metaflare.json").read_text())["mode"], "direct")

    def test_init_refuses_overwrite_and_keeps_passwords_with_force(self):
        self.run_cli("init", "--domain", "a.de", "--email", "a@b.de", "--dir", str(self.dir))
        env1 = (self.dir / ".env").read_text()
        self.assertEqual(self.run_cli("init", "--domain", "a.de", "--email", "a@b.de", "--dir", str(self.dir)), 2)
        self.run_cli("init", "--domain", "a.de", "--email", "a@b.de", "--www", "--force", "--dir", str(self.dir))
        pw = lambda e: [l for l in e.splitlines() if l.startswith("MYSQL_PASSWORD=")][0]
        self.assertEqual(pw(env1), pw((self.dir / ".env").read_text()))

    def test_init_tunnel_requires_token(self):
        self.assertEqual(self.run_cli("init", "--domain", "a.de", "--mode", "tunnel", "--dir", str(self.dir)), 2)
        rc = self.run_cli("init", "--domain", "a.de", "--mode", "tunnel", "--tunnel-token", "tok123", "--dir", str(self.dir))
        self.assertEqual(rc, 0)
        self.assertIn("TUNNEL_TOKEN=tok123", (self.dir / ".env").read_text())
        self.assertFalse((self.dir / "Caddyfile").exists())


class CheckTests(unittest.TestCase):
    def test_cgnat_detection(self):
        self.assertTrue(checks.is_cgnat("100.64.1.2"))
        self.assertTrue(checks.is_cgnat("100.127.255.1"))
        self.assertFalse(checks.is_cgnat("100.128.0.1"))
        self.assertFalse(checks.is_cgnat("85.1.2.3"))
        self.assertFalse(checks.is_cgnat(None))

    def test_dns_mismatch_and_missing(self):
        with mock.patch.object(checks, "public_ip", side_effect=lambda u, **k: "85.1.2.3" if "api." in u else None), \
             mock.patch.object(checks, "resolve", return_value=(set(), set())):
            res = checks.check_dns("a.de", "direct")
        dns = [c for c in res if c.name.startswith("DNS")][0]
        self.assertFalse(dns.ok)
        self.assertIn("85.1.2.3", dns.hint)

        with mock.patch.object(checks, "public_ip", side_effect=lambda u, **k: "85.1.2.3" if "api." in u else None), \
             mock.patch.object(checks, "resolve", return_value=({"85.1.2.3"}, set())):
            res = checks.check_dns("a.de", "direct")
        self.assertTrue([c for c in res if c.name.startswith("DNS")][0].ok)


if __name__ == "__main__":
    unittest.main()
