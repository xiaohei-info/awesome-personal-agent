import os
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import pytest

import pkg


@pytest.fixture(autouse=True)
def _own_homes(tmp_path, monkeypatch):
    """No test reads or writes the real Hermes or APA home: both point into the test's own directory unless a test
    sets them itself. Whatever APA_* the shell running the tests has (an APA run's own process, say) is not the test's."""
    for k in [k for k in os.environ if k.startswith("APA_")]:
        monkeypatch.delenv(k)
    monkeypatch.setenv("HERMES_HOME", str(tmp_path / "hermes-home"))
    monkeypatch.setenv("APA_HOME", str(tmp_path / "apa-home"))
    monkeypatch.setattr(pkg, "HOST", pkg.HostCtx())


class Settings:
    """Hermes' config.yaml as the plugin sees it: plugins.entries.<plugin>.settings through ctx.get_config (pkg.HOST,
    the same dict), and the whole file through hermes_cli.config.load_config_readonly (wake/readiness.py reads
    allow_gateway_injection there)."""

    def __init__(self, config):
        self.config = config

    def set(self, plugin, key, value):
        self.config["plugins"]["entries"].setdefault(plugin, {}).setdefault("settings", {})[key] = value

    def apa_bin(self, path):
        self.set("apa", "apa_bin", str(path))

    def agent(self, name):
        self.set("apa", "agent", name)


@pytest.fixture
def settings(monkeypatch):
    import sys
    import types
    s = Settings(pkg.HOST.config)
    if "hermes_cli" not in sys.modules:
        monkeypatch.setitem(sys.modules, "hermes_cli", types.ModuleType("hermes_cli"))
    cfg = types.ModuleType("hermes_cli.config")
    cfg.load_config_readonly = lambda: s.config
    monkeypatch.setitem(sys.modules, "hermes_cli.config", cfg)
    return s


@pytest.fixture
def redirect():
    """A kernel address that answers every request with a redirect to another host (test boundary only). Returns
    (url, hits): hits lists the requests that host received, with their Authorization header."""
    hits = []

    class Target(BaseHTTPRequestHandler):
        def _any(self):
            hits.append((self.command, self.path, self.headers.get("Authorization")))
            self.send_response(200)
            self.send_header("Content-Length", "2")
            self.end_headers()
            self.wfile.write(b"{}")

        do_GET = do_POST = _any

        def log_message(self, *a):
            pass

    target = ThreadingHTTPServer(("127.0.0.1", 0), Target)

    class Redirect(BaseHTTPRequestHandler):
        def _any(self):
            self.send_response(307)  # 307 keeps the method and body: the most a client would forward
            self.send_header("Location", f"http://127.0.0.1:{target.server_port}{self.path}")
            self.send_header("Content-Length", "0")
            self.end_headers()

        do_GET = do_POST = _any

        def log_message(self, *a):
            pass

    source = ThreadingHTTPServer(("127.0.0.1", 0), Redirect)
    for srv in (target, source):
        threading.Thread(target=srv.serve_forever, kwargs={"poll_interval": 0.01}, daemon=True).start()
    yield f"http://127.0.0.1:{source.server_port}", hits
    for srv in (target, source):
        srv.shutdown()
