"""Stand-in kernel HTTP endpoint speaking the delivery-claim and run-credential contract (api/deliveries, api/runs).

Test boundary only: the real kernel routes are covered in api/deliveries and api/runs tests. Mirrors their rules:
the plugin token claims wake deliveries, exchanges run ids, and a run credential is only valid for its own run.
"""
import json
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

PLUGIN_TOKEN = "plugin-token"
NOTICE_TITLE = "现在开始：写周报（到 15:00）"
NOTICE_LINE = "- [写周报](https://apa.example/items/it1) —— 14:00–15:00 开始"
# What the kernel renders (kernel/inject.PushText) and sends as `text` on the wake route; the plugin injects it unchanged.
def wake_text(run):
    return (f"[APA wake] 后台任务要接着处理「写周报」\n———\nAgent 备查（不转给本人）：后台运行 {run} 为事项 it1 唤醒了本会话（run_id={run}）。"
            "做法见常驻说明。不必回复 APA。")


WAKE_TEXT = wake_text("r1")


def notice_text(did, cls, title, summary):
    kind = {"brief": "APA 简报", "health": "APA 需要你看一下"}.get(cls, "APA 提醒")
    return f"[{kind}] {title}\n{summary}\n———\nAgent 备查（不转给本人）：投递 {did}。转述做法见常驻说明。不必回复 APA。"


class Kernel:
    def __init__(self):
        self.deliveries = []   # queued deliveries (dicts as domain.Delivery JSON)
        self.reports = []      # (kind, id, body)
        self.cli_posts = []    # (path, bearer, body) of POSTs made under a run credential
        self.cli_calls = []    # (run header, bearer) seen on run-identity requests
        self.exchanges = 0
        self.claims = 0        # GET /deliveries/next calls
        self.fail_exchange = False
        self.fail_ack = False
        self.ttl = "2099-01-01T00:00:00Z"
        k = self

        class H(BaseHTTPRequestHandler):
            def _send(self, code, body=None):
                data = json.dumps(body).encode() if body is not None else b""
                self.send_response(code)
                self.send_header("Content-Type", "application/json")
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def _auth(self):
                return self.headers.get("Authorization") == "Bearer " + PLUGIN_TOKEN

            def do_GET(self):
                if not self.path.startswith("/v1/deliveries/") and self.headers.get("Authorization", "").startswith("Bearer apa_run_"):
                    k.cli_calls.append((self.path, self.headers["Authorization"]))  # a run-identity CLI call
                    return self._send(200, {"ok": True})
                if not self._auth():
                    return self._send(401, {"error": "bad token"})
                if self.path.startswith("/v1/deliveries/next"):
                    k.claims += 1
                if self.path.startswith("/v1/deliveries/next") and k.deliveries:
                    return self._send(200, k.deliveries.pop(0))
                self._send(204)

            def do_POST(self):
                n = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(n) or b"{}")
                if self.headers.get("Authorization", "").startswith("Bearer apa_run_"):
                    k.cli_posts.append((self.path, self.headers["Authorization"], body))
                    return self._send(200, {"id": "it1", "phase": "needs_input"})
                if not self._auth():
                    return self._send(401, {"error": "bad token"})
                parts = self.path.split("/")  # "", v1, runs|deliveries, id, credential|ack|fail
                if parts[2] == "runs":
                    if k.fail_exchange:
                        return self._send(409, {"error": "run is not a wake run"})
                    k.exchanges += 1
                    return self._send(200, {"run": parts[3], "token": f"apa_run_{parts[3]}_{k.exchanges}", "expires_at": k.ttl})
                k.reports.append((parts[4], parts[3], body))
                if parts[4] == "ack" and k.fail_ack:
                    return self._send(500, {"error": "ack lost"})
                self._send(200, {"id": parts[3]})

            def log_message(self, *a):
                pass

        self.srv = ThreadingHTTPServer(("127.0.0.1", 0), H)
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.srv.server_port}"

    def wake(self, did="wake_r1", run="r1", version=1):
        self.deliveries.append({"id": did, "item": "it1", "run": run, "class": "wake", "route": "wake", "version": version,
                                "content": {"title": "写周报"}, "text": wake_text(run)})

    def notice(self, did="schedbatch:1", cls="reminder", title=NOTICE_TITLE, summary=NOTICE_LINE):
        """A run-less delivery on the wake route (the kernel's proactive reminder or a scheduled-task output)."""
        self.deliveries.append({"id": did, "item": "attention:schedule", "run": "", "class": cls, "route": "wake", "version": 1,
                                "content": {"title": title, "summary": summary}, "text": notice_text(did, cls, title, summary)})

    def stop(self):
        self.srv.shutdown()
        self.srv.server_close()
