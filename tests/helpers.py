"""Test helpers: a fake OpenAI/Anthropic upstream and an in-process mux on a free port."""
import http.client
import http.server
import json
import os
import threading
from contextlib import contextmanager
from pathlib import Path

from router_mux import config as config_mod, server


class FakeUpstream:
    """Records every request; answers /models, chat completions (json or SSE) and /messages."""

    def __init__(self):
        self.requests = []
        outer = self

        class H(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def log_message(self, *a):
                pass

            def _read(self):
                n = int(self.headers.get("Content-Length") or 0)
                return self.rfile.read(n) if n else b""

            def _send(self, code, obj, ctype="application/json"):
                data = obj if isinstance(obj, bytes) else json.dumps(obj).encode()
                self.send_response(code)
                self.send_header("Content-Type", ctype)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                outer.requests.append({"method": "GET", "path": self.path, "headers": dict(self.headers), "body": None})
                if self.path.endswith("/models"):
                    return self._send(200, {"object": "list", "data": [{"id": "m1"}, {"id": "secret-model"}]})
                self._send(404, {"error": "nope"})

            def do_POST(self):
                body = self._read()
                j = json.loads(body) if body else None
                outer.requests.append({"method": "POST", "path": self.path, "headers": dict(self.headers), "body": j})
                if self.path.endswith("/chat/completions"):
                    if j.get("stream"):
                        self.send_response(200)
                        self.send_header("Content-Type", "text/event-stream")
                        self.send_header("Transfer-Encoding", "chunked")
                        self.end_headers()
                        for ev in (b'data: {"choices":[{"delta":{"content":"he"}}]}\n\n', b'data: {"choices":[{"delta":{"content":"llo"},"finish_reason":"stop"}]}\n\n', b"data: [DONE]\n\n"):
                            self.wfile.write(b"%x\r\n%s\r\n" % (len(ev), ev))
                        self.wfile.write(b"0\r\n\r\n")
                        return
                    return self._send(200, {"id": "c1", "object": "chat.completion", "model": j.get("model"),
                                            "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}]})
                if self.path.endswith("/messages"):
                    return self._send(200, {"id": "msg_1", "type": "message", "role": "assistant", "model": j.get("model"),
                                            "content": [{"type": "text", "text": "hi"}], "stop_reason": "end_turn", "usage": {}})
                if self.path.endswith("/responses"):
                    return self._send(200, {"id": "r1", "object": "response", "model": j.get("model"), "output": []})
                self._send(404, {"error": "nope"})

        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.httpd.daemon_threads = True
        self.port = self.httpd.server_address[1]
        self.url = f"http://127.0.0.1:{self.port}"
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()


@contextmanager
def mux(tmp_path: Path, toml_text: str, token="test-token"):
    """Start a mux with the given config.toml text (a `{up}` placeholder is not needed: pass the final text)."""
    os.environ["ROUTER_MUX_HOME"] = str(tmp_path)
    (tmp_path).mkdir(parents=True, exist_ok=True)
    (tmp_path / "token").write_text(token)
    cfg_file = tmp_path / "config.toml"
    cfg_file.write_text(toml_text)
    cfg = config_mod.load(cfg_file)
    assert not cfg.errors, cfg.errors
    app = server.App(cfg=cfg)
    srv = server.make_server(app, "127.0.0.1", 0)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    try:
        yield srv.server_address[1], app
    finally:
        srv.shutdown()
        srv.server_close()
        os.environ.pop("ROUTER_MUX_HOME", None)


def call(port, method, path, body=None, headers=None, token="test-token", host=None, raw=False):
    """-> (status, headers dict, parsed json | raw bytes)"""
    h = {"Content-Type": "application/json"}
    if token:
        h["Authorization"] = f"Bearer {token}"
    h.update(headers or {})
    if host:
        h["Host"] = host
    c = http.client.HTTPConnection("127.0.0.1", port, timeout=10)
    c.request(method, path, body=json.dumps(body) if isinstance(body, (dict, list)) else body, headers=h)
    r = c.getresponse()
    data = r.read()
    c.close()
    hdrs = {k.lower(): v for k, v in r.getheaders()}
    if raw:
        return r.status, hdrs, data
    try:
        return r.status, hdrs, json.loads(data) if data else None
    except ValueError:
        return r.status, hdrs, data
