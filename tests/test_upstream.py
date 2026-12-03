import threading
import urllib.error

from router_mux import upstream as pool


def test_pool_behaviour():
    import http.server, json

    ports = []

    class H(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *a):
            pass

        def _send(self, code, body, extra=()):
            self.send_response(code)
            self.send_header("Content-Length", str(len(body)))
            for k, v in extra:
                self.send_header(k, v)
            self.end_headers()
            self.wfile.write(body)

        def do_POST(self):
            n = int(self.headers.get("Content-Length") or 0)
            data = self.rfile.read(n)
            ports.append(self.client_address[1])
            if self.path == "/err":
                return self._send(429, b'{"error":"slow down"}')
            if self.path == "/sse":
                self.send_response(200)
                self.send_header("Content-Type", "text/event-stream")
                self.send_header("Transfer-Encoding", "chunked")
                self.end_headers()
                for ev in (b"data: 1\n\n", b"data: 2\n\n"):
                    self.wfile.write(b"%x\r\n%s\r\n" % (len(ev), ev)); self.wfile.flush()
                self.wfile.write(b"0\r\n\r\n")
                return
            if self.path == "/drop":  # keep-alive promised, socket closed right after: the next reuse sees a dead connection
                self._send(200, b"bye")
                self.close_connection = True
                return
            self._send(200, data)

    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    base = f"http://127.0.0.1:{srv.server_address[1]}"

    for i in range(3):
        assert pool.open(base + "/echo", f"p{i}".encode()).read() == f"p{i}".encode()
    assert len(set(ports)) == 1, ports  # three requests, one connection
    ports.clear()

    try:
        pool.open(base + "/err", b"{}")
        raise AssertionError("no HTTPError")
    except urllib.error.HTTPError as e:
        assert e.code == 429 and e.status == 429 and json.loads(e.read()) == {"error": "slow down"}
    r = pool.open(base + "/echo", b"after-error")  # the error response was read to the end, so its connection is reused
    assert r.read() == b"after-error" and len(set(ports)) == 1, ports
    ports.clear()

    r = pool.open(base + "/sse", b"{}")
    got = b""
    while chunk := r.read1(65536):
        got += chunk
    assert got == b"data: 1\n\ndata: 2\n\n", got
    r = pool.open(base + "/echo", b"x")
    assert r.read() == b"x" and len(set(ports)) == 1, ports  # chunked stream also returned its connection
    ports.clear()

    assert pool.open(base + "/drop", b"{}").read() == b"bye"
    assert pool.open(base + "/echo", b"retry").read() == b"retry"  # stale connection retried on a fresh one
    assert len(set(ports)) == 2, ports
    ports.clear()

    r = pool.open(base + "/sse", b"{}")
    r.read1(4)
    r.close()  # abandoned mid-stream: must not be pooled
    assert pool.open(base + "/echo", b"y").read() == b"y"
    assert len(set(ports)) == 2, ports
    srv.shutdown()
