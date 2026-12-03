"""The HTTP server: security gates, routing, effort / fast, redaction, ledger.

Gates, in order: Host header (DNS-rebinding defence) -> Origin header (browsers never get in) -> token.
Everything after the gates only talks to providers from the config; the client chooses a model, never a host.
"""
import hmac
import json
import os
import re
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

from . import __version__, chat_bridge, config as config_mod, effort as effort_mod, fast as fast_mod, ledger, paths, router, secrets, state
from .providers import Ctx, ProviderError, build

LOCAL_HOSTS = {"localhost", "127.0.0.1", "::1"}
JSON = "application/json"


def client_id(headers):
    """Stable name of the calling tool: Codex sends `originator`, most others a recognisable User-Agent product."""
    o = (headers.get("originator") or "").strip()
    if not o:
        ua = (headers.get("user-agent") or "").strip()
        o = re.split(r"[ /]", ua, maxsplit=1)[0] if ua else ""
    return re.sub(r"[^a-z0-9_.-]+", "_", o.lower()).strip("_") or "unknown"


def endpoint_of(sub):
    path = sub.split("?", 1)[0].rstrip("/")
    if path == "/chat/completions":
        return "chat"
    if path == "/responses":
        return "responses"
    if path in ("/messages", "/messages/count_tokens"):
        return "messages"
    if path == "/models":
        return "models"
    return "other"


class App:
    """Config + providers, reloaded when config.toml changes (checked at most every 2 s)."""

    def __init__(self, cfg=None, cfg_path=None):
        self.cfg_path = cfg_path
        self._fixed = cfg
        self._lock = threading.Lock()
        self._checked = 0.0
        self._mtime = None
        self.cfg, self.providers, self.literals = None, {}, []
        self._load(cfg or config_mod.load(cfg_path))

    def _load(self, cfg):
        if cfg.errors:
            raise config_mod.ConfigError("; ".join(cfg.errors))
        self.cfg = cfg
        self.providers = build(cfg.providers)
        sec = cfg.section("security")
        lits = []
        for name in sec.get("redact_env") or []:
            lits.append((name, os.environ.get(name, "")))
        for name, p in cfg.providers.items():
            ref = p.get("api_key", "")
            if secrets.is_ref(ref) and ref.split(":", 1)[0] in ("env", "file"):
                try:
                    lits.append((f"{name}-key", secrets.resolve(ref, required=False)))
                except secrets.SecretError:
                    pass
        self.literals = lits
        try:
            self._mtime = cfg.path.stat().st_mtime_ns if cfg.path else None
        except OSError:
            self._mtime = None

    def current(self):
        if self._fixed is not None or not self.cfg.path:
            return self.cfg, self.providers
        now = time.monotonic()
        with self._lock:
            if now - self._checked >= 2:
                self._checked = now
                try:
                    m = self.cfg.path.stat().st_mtime_ns
                except OSError:
                    m = None
                if m != self._mtime:
                    try:
                        self._load(config_mod.load(self.cfg.path))
                        print("[mux] config reloaded", file=sys.stderr, flush=True)
                    except (config_mod.ConfigError, OSError) as e:
                        self._mtime = m
                        print(f"[mux] config reload failed, keeping the old one: {str(e)[:300]}", file=sys.stderr, flush=True)
        return self.cfg, self.providers

    # -- security --------------------------------------------------------
    def tokens(self, cfg):
        auth = cfg.section("auth")
        out = []
        tf = auth.get("token_file") or str(paths.token_file())
        try:
            out.append(open(os.path.expanduser(tf), encoding="utf-8").read().strip())
        except OSError:
            pass
        if os.environ.get("ROUTER_MUX_TOKEN"):
            out.append(os.environ["ROUTER_MUX_TOKEN"])
        for ref in auth.get("extra_tokens") or []:
            try:
                out.append(secrets.resolve(ref, required=False))
            except secrets.SecretError:
                pass
        return [t for t in out if t]

    def token_ok(self, cfg, presented):
        if not presented:
            return False
        ok = False
        for t in self.tokens(cfg):  # compare against every token: no early exit on the first match
            ok |= hmac.compare_digest(presented.encode(), t.encode())
        if not ok and cfg.section("auth").get("accept_codex_login"):
            from .experimental import codex_login
            ok = codex_login.is_login_token(presented)
        return ok

    def host_ok(self, cfg, host_header):
        s = cfg.server
        host = (host_header or "").strip().lower()
        name = host[1:host.index("]")] if host.startswith("[") and "]" in host else host.rsplit(":", 1)[0] if host.count(":") == 1 else host
        allowed = LOCAL_HOSTS | {h.lower() for h in s.get("allowed_hosts") or []} | {str(s["host"]).strip("[]").lower()}
        if name in allowed:
            return True
        return bool(s.get("allow_remote") and not s.get("allowed_hosts"))  # exposed on purpose, token required

    def origin_ok(self, cfg, origin):
        if not origin:
            return True  # not a browser request
        return origin in (cfg.server.get("allowed_origins") or [])

    def redact(self, cfg, j):
        sec = cfg.section("security")
        if not sec.get("redact_outbound"):
            return j, []
        lits = list(self.literals) + [("mux-token", t) for t in self.tokens(cfg)]
        text, hits = secrets.redact(json.dumps(j, ensure_ascii=False), lits, bool(sec.get("redact_patterns", True)))
        return (json.loads(text) if hits else j), hits


class _Counting:
    def __init__(self, raw):
        self.raw, self.n, self.first = raw, 0, None

    def write(self, b):
        if self.first is None:
            self.first = time.monotonic()
        self.n += len(b)
        return self.raw.write(b)

    def flush(self):
        return self.raw.flush()

    def __getattr__(self, k):
        return getattr(self.raw, k)


class Handler(BaseHTTPRequestHandler):
    server_version = "router-mux"
    sys_version = ""
    protocol_version = "HTTP/1.0"  # body ends on close, so SSE streams through unbuffered

    def setup(self):
        super().setup()
        self.wfile = _Counting(self.wfile)
        self.mux = {}
        self._status = None

    # silence the default access log; failures are printed by log_request, everything else lives in the ledger
    def log_message(self, *a):
        pass

    def log_request(self, code="-", size="-"):
        if str(code).isdigit() and int(code) >= 400:
            m = self.mux
            print(f"[mux] {code} {self.command} {urlsplit(self.path).path} provider={m.get('provider', '-')} model={m.get('model', '-')}",
                  file=sys.stderr, flush=True)

    def send_response(self, code, message=None):
        self._status = code
        super().send_response(code, message)

    # -- helpers ---------------------------------------------------------
    def _json(self, code, obj, headers=()):
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", JSON)
        for k, v in headers:
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(data)

    def _error(self, code, message, typ="invalid_request_error", headers=()):
        self._drain()
        self._json(code, {"error": {"message": message, "type": typ}}, headers)

    def _drain(self):
        """Answering before the request body was read would close the socket on unread data; macOS then resets the
        connection and the client never sees the error. Read a bounded amount, otherwise close after the reply."""
        if getattr(self, "_body_taken", False):
            return
        self._body_taken = True
        try:
            n = int(self.headers.get("Content-Length") or 0)
        except ValueError:
            n = -1
        if "chunked" in (self.headers.get("Transfer-Encoding") or "").lower() or n < 0 or n > 1 << 20:
            self.close_connection = True
        elif n:
            self.rfile.read(n)

    def _read_body(self, limit):
        self._body_taken = True
        if "chunked" in (self.headers.get("Transfer-Encoding") or "").lower():
            buf = b""
            while True:
                size = int(self.rfile.readline().split(b";")[0].strip() or b"0", 16)
                if size == 0:
                    self.rfile.readline()
                    return buf
                buf += self.rfile.read(size)
                self.rfile.readline()
                if len(buf) > limit:
                    raise OverflowError
        n = int(self.headers.get("Content-Length") or 0)
        if n > limit:
            raise OverflowError
        return self.rfile.read(n) if n else b""

    # -- entry -----------------------------------------------------------
    def do_GET(self):
        self._dispatch()

    do_POST = do_PUT = do_DELETE = do_PATCH = do_GET

    def do_OPTIONS(self):  # no CORS: a browser preflight never succeeds
        self._error(403, "cross-origin requests are not allowed", "forbidden")

    def _dispatch(self):
        self._body_taken = False  # the handler object lives as long as the keep-alive connection
        t0 = time.monotonic()
        app: App = self.server.app
        try:
            cfg, providers = app.current()
            self.mux["cfg"] = cfg
            self._handle(app, cfg, providers)
        except (BrokenPipeError, ConnectionResetError):
            pass
        except ProviderError as e:
            self._safe_error(e.status, e.message)
        except Exception as e:  # a provider bug must not kill the server
            print(f"[mux] internal error {type(e).__name__}: {str(e)[:300]}", file=sys.stderr, flush=True)
            self._safe_error(502, f"router-mux: {type(e).__name__}")
        finally:
            self._ledger(cfg if "cfg" in self.mux else None, t0)

    def _safe_error(self, code, message):
        if self._status is None:
            try:
                self._error(code, message, "upstream_error" if code >= 500 else "invalid_request_error")
            except OSError:
                pass

    def _ledger(self, cfg, t0):
        if cfg is None or not cfg.section("log").get("ledger"):
            return
        m, now = self.mux, time.monotonic()
        first = self.wfile.first
        ledger.record({
            "client": m.get("client"), "provider": m.get("provider"), "model": m.get("model"), "endpoint": m.get("endpoint"),
            "status": self._status, "ttfb_ms": round((first - t0) * 1000) if first else None, "total_ms": round((now - t0) * 1000),
            "bytes": self.wfile.n, "effort": m.get("effort"), "effort_src": m.get("effort_src"), "fast": m.get("fast"),
            "redacted": m.get("redacted") or None,
        }, cfg.section("log").get("ledger_max_mb", 20))

    def _handle(self, app, cfg, providers):
        h = {k.lower(): v for k, v in self.headers.items()}
        if not app.host_ok(cfg, h.get("host", "")):
            return self._error(403, "Host header not allowed", "forbidden")
        if not app.origin_ok(cfg, h.get("origin", "")):
            return self._error(403, "browser requests are not allowed", "forbidden")
        parts = urlsplit(self.path)
        path = parts.path.rstrip("/") or "/"
        if path == "/healthz":
            return self._json(200, {"ok": True})
        auth = cfg.section("auth")
        if auth.get("required", True):
            bearer = h.get("authorization", "")
            presented = bearer[7:].strip() if bearer.lower().startswith("bearer ") else (h.get("x-api-key") or "").strip()
            if not app.token_ok(cfg, presented):
                return self._error(401, "missing or invalid router-mux token (send it as Authorization: Bearer <token> or x-api-key)",
                                   "authentication_error", [("WWW-Authenticate", "Bearer")])
        sub = path[3:] if path.startswith("/v1/") or path == "/v1" else path
        if path == "/v1/mux/status":
            return self._json(200, {"version": __version__, "providers": {n: p.kind for n, p in providers.items()},
                                    "state": state.load()})
        sub = sub + (f"?{parts.query}" if parts.query else "")
        endpoint = endpoint_of(sub)
        self.mux["endpoint"], self.mux["client"] = endpoint, client_id(h)
        if endpoint == "models" and self.command == "GET":
            return self._models(cfg, providers, "anthropic-version" in h)
        pm = sub.split("?")[0].strip("/").split("/")
        if self.command == "GET" and len(pm) == 2 and pm[1] == "models" and pm[0] in providers:  # /v1/<provider>/models: that provider's own list
            try:
                return self._json(200, providers[pm[0]].raw_models())
            except Exception as e:
                return self._error(502, f"[{pm[0]}] {type(e).__name__}: {str(e)[:200]}", "upstream_error")
        try:
            body = self._read_body(int(cfg.server.get("max_body_mb", 64)) * 1_000_000) if self.command in ("POST", "PUT", "PATCH", "DELETE") else b""
        except OverflowError:
            return self._error(413, "request body too large")
        except ValueError:
            return self._error(400, "bad request body")
        j = None
        if body and "json" in h.get("content-type", "json"):
            try:
                j = json.loads(body)
            except ValueError:
                j = None
        model = j.get("model") if isinstance(j, dict) else None
        default = cfg.section("defaults").get("provider") or (next(iter(providers)) if len(providers) == 1 else None)
        if isinstance(model, str) and model:
            route = router.resolve(model, cfg.aliases, providers, default)
            if route is None:
                return self._error(404, f"unknown model {model!r}: use provider/model (see GET /v1/models)", "model_not_found")
        elif endpoint in ("chat", "responses", "messages"):
            return self._error(400, "request body needs a `model`")
        elif default:
            route = router.Route(default, "", None, None, "")
        else:
            return self._error(400, "no model in the request and no default provider configured")
        prov = providers[route.provider]
        mp = cfg.section("defaults").get("messages_provider")
        if endpoint == "messages" and not prov.supports("messages") and mp in providers:
            # Claude clients send bare Anthropic ids (claude-sonnet-5-5) to /v1/messages: they belong to the Anthropic provider
            route = router.Route(mp, route.model, route.effort, route.fast, f"{mp}/{route.model}")
            prov = providers[mp]
        if route.model:
            route.model = prov.normalize_model(route.model)
        self.mux.update(provider=route.provider, model=route.public or route.provider)
        if route.model and prov.hidden(route.model):
            return self._error(404, f"model {route.public!r} is hidden by router-mux", "model_not_found")
        if not prov.supports(endpoint):
            return self._error(400, f"provider {route.provider!r} (kind {prov.kind}) does not support this endpoint: {path}")
        ctx = Ctx(method=self.command, endpoint=endpoint, subpath=sub, j=j if isinstance(j, dict) else None, body=body or None,
                  headers=h, client=self.mux["client"], model=route.model, provider=route.provider)
        if ctx.j is not None:
            if route.model:
                ctx.j["model"] = route.model
            if endpoint in ("chat", "responses"):
                chat_bridge.fix_tool_schemas(ctx.j)
            if endpoint in ("chat", "responses", "messages"):
                level, src = effort_mod.resolve(ctx.j, endpoint, h, route.effort, provider=route.provider, model=route.model,
                                                client=ctx.client, cfg_effort=cfg.section("effort"),
                                                st_effort=state.load().get("effort"), provider_cfg=prov.cfg)
                if level:
                    ctx.effort, ctx.effort_src = level, src
                    prov.apply_effort(ctx, level)
                    self.mux.update(effort=level, effort_src=src)
            want = fast_mod.resolve(h, route.fast, provider=route.provider, client=ctx.client, cfg_fast=cfg.section("fast"),
                                    st_fast=state.load().get("fast"), provider_cfg=prov.cfg)
            ctx.fast = fast_mod.apply(ctx.j, want, prov.cfg, route.model)
            if ctx.fast is not None:
                self.mux["fast"] = ctx.fast
            ctx.j, hits = app.redact(cfg, ctx.j)
            if hits:
                self.mux["redacted"] = sorted(set(hits))
                print(f"[mux] redacted {','.join(sorted(set(hits)))} from a request to {route.provider}", file=sys.stderr, flush=True)
        prov.serve(ctx, self)

    def _models(self, cfg, providers, anthropic_shape):
        def one(item):
            name, prov = item
            try:
                return name, prov.list_models(), None
            except Exception as e:
                return name, [], f"{type(e).__name__}"
        with ThreadPoolExecutor(max_workers=max(1, min(8, len(providers)))) as pool:
            results = list(pool.map(one, providers.items()))
        ids = [(f"{name}/{m}", name) for name, models, _ in results if providers[name].cfg.get("listed", True) is not False for m in models]
        for alias, target in cfg.aliases.items():
            if router.resolve(target, {}, providers, None):
                ids.append((alias, "alias"))
        if anthropic_shape:
            data = [{"type": "model", "id": i, "display_name": i, "created_at": "1970-01-01T00:00:00Z"} for i, _ in ids]
            return self._json(200, {"data": data, "has_more": False, "first_id": data[0]["id"] if data else None,
                                    "last_id": data[-1]["id"] if data else None})
        self._json(200, {"object": "list", "data": [{"id": i, "object": "model", "owned_by": o} for i, o in ids]})


class MuxServer(ThreadingHTTPServer):
    daemon_threads = True
    request_queue_size = 64
    allow_reuse_address = True

    def __init__(self, addr, app):
        host = addr[0]
        self.address_family = __import__("socket").AF_INET6 if ":" in host else __import__("socket").AF_INET
        super().__init__(addr, Handler)
        self.app = app


def make_server(app: App, host=None, port=None) -> MuxServer:
    s = app.cfg.server
    return MuxServer((host or s["host"], s["port"] if port is None else port), app)


def serve(cfg_path=None):
    app = App(cfg_path=cfg_path)
    srv = make_server(app)
    host, port = srv.server_address[:2]
    print(f"router-mux {__version__} listening on http://{host}:{port} providers={','.join(app.providers) or '-'}", file=sys.stderr, flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()
