"""kind = "openai": any OpenAI-compatible server (OpenAI, OpenRouter, Ollama, LM Studio, vLLM, LiteLLM, 9Router, ...)."""
import json
import urllib.error

from .. import chat_bridge, secrets, upstream as pool
from .base import Provider

FORWARD = {"content-type", "accept", "openai-beta", "openai-organization", "openai-project", "idempotency-key", "x-request-id"}
DROP_RESPONSE = {"transfer-encoding", "connection", "content-length", "keep-alive", "set-cookie", "content-encoding"}


def sse_state(ev):
    """(has text or tool call, chunk that ends the turn with finish_reason=stop or None) for one chat SSE event."""
    has, end = False, None
    for line in ev.decode("utf-8", "replace").splitlines():
        if not line.startswith("data:") or line[5:].strip() == "[DONE]":
            continue
        try:
            j = json.loads(line[5:])
        except ValueError:
            continue
        for c in j.get("choices") or []:
            d = c.get("delta") or {}
            has = has or bool(d.get("content") or d.get("tool_calls"))
            if c.get("finish_reason") == "stop":
                end = j
    return has, end


def fallback_event(end):
    c = {"id": end.get("id"), "object": "chat.completion.chunk", "created": end.get("created"), "model": end.get("model"),
         "choices": [{"index": 0, "delta": {"content": chat_bridge.EMPTY_REPLY}, "finish_reason": None}]}
    return f"data: {json.dumps(c)}\n\n".encode()


def relay_empty_safe(r, wfile):
    """Pass chat SSE through event by event; a turn that ends with finish_reason=stop but no text and no tool call
    gets a short fallback text (some agent harnesses turn an empty stream into an error and retry forever)."""
    buf, seen = b"", False
    while chunk := r.read1(65536):
        buf += chunk
        while b"\n\n" in buf:
            ev, buf = buf.split(b"\n\n", 1)
            head, end = sse_state(ev)
            seen = seen or head
            if end and not seen:
                wfile.write(fallback_event(end)); seen = True
            wfile.write(ev + b"\n\n"); wfile.flush()
    if buf:
        wfile.write(buf); wfile.flush()


class OpenAIProvider(Provider):
    kind = "openai"
    endpoints = ("chat", "responses", "other")

    def base(self):
        return self.cfg["base_url"].rstrip("/")

    def headers(self, ctx=None):
        h = {}
        if ctx is not None:
            h = {k: v for k, v in ctx.headers.items() if k in FORWARD}
        key = secrets.resolve(self.cfg.get("api_key", ""), required=False) if self.cfg.get("api_key") else ""
        if key:
            h["Authorization"] = f"Bearer {key}"
        h.update({str(k): str(v) for k, v in (self.cfg.get("headers") or {}).items()})
        h.setdefault("User-Agent", "router-mux")
        return h

    def fetch_models(self):
        if self.cfg.get("discover_models", True) is False:
            return []
        r = pool.open(self.base() + "/models", headers=self.headers(), timeout=15)
        return [m["id"] for m in json.load(r).get("data", []) if isinstance(m, dict) and m.get("id")]

    def serve(self, ctx, handler):
        data = json.dumps(ctx.j).encode() if ctx.j is not None else ctx.body
        try:
            r = pool.open(self.base() + ctx.subpath, data, self.headers(ctx), method=ctx.method, timeout=int(self.cfg.get("timeout", 600)))
        except urllib.error.HTTPError as e:
            r = e
        handler.send_response(r.status)
        for k, v in r.headers.items():
            if k.lower() not in DROP_RESPONSE:
                handler.send_header(k, v)
        handler.end_headers()
        is_sse = "text/event-stream" in r.headers.get("Content-Type", "")
        if r.status == 200 and ctx.endpoint == "chat" and is_sse and self.cfg.get("fix_empty_stream"):
            return relay_empty_safe(r, handler.wfile)
        while chunk := r.read1(65536):
            handler.wfile.write(chunk)
            handler.wfile.flush()
