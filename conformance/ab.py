#!/usr/bin/env python3
"""Black-box conformance: run the SAME client requests through the Python reference and the Go binary, both pointed at one
recording fake upstream, and compare what the client receives and what the upstream receives (path, auth, ordered JSON body).

  python3 conformance/ab.py --py "python3 -m router_mux" --py-cwd ../router-mux-py --go ./router-mux
  python3 conformance/ab.py --py "python3 -m router_mux" --py-cwd ../router-mux-py --py2 "python3 -m router_mux"   # harness self-check
"""
import argparse, http.client, http.server, json, os, shlex, socket, subprocess, sys, tempfile, threading, time
from pathlib import Path

KEYS = {"AL_KEY": "k-aleam-0001", "NR_KEY": "k-nr-0002", "ANT_KEY": "k-ant-0003", "ALIAS_TOKEN": "mux-token-xyz"}
TOKEN = "mux-token-xyz"


# ---- stream scenarios: the model id `<x>-scn-<name>` selects a canned upstream reply -------------------------------------------
def _ev(t, d=None, raw=None):
    return b"event: %s\ndata: %s\n\n" % (t.encode(), raw if raw is not None else json.dumps({"type": t, **(d or {})}).encode())


def _start(model, usage=None):
    return _ev("message_start", {"message": {"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": [], "usage": usage or {"input_tokens": 11, "output_tokens": 1}}})


def _text(i, *parts):
    return [_ev("content_block_start", {"index": i, "content_block": {"type": "text", "text": ""}})] + \
           [_ev("content_block_delta", {"index": i, "delta": {"type": "text_delta", "text": t}}) for t in parts] + [_ev("content_block_stop", {"index": i})]


def _tool(i, tid, name, *parts):
    return [_ev("content_block_start", {"index": i, "content_block": {"type": "tool_use", "id": tid, "name": name, "input": {}}})] + \
           [_ev("content_block_delta", {"index": i, "delta": {"type": "input_json_delta", "partial_json": t}}) for t in parts] + [_ev("content_block_stop", {"index": i})]


def _end(stop, out=5, **extra):
    return [_ev("message_delta", {"delta": {"stop_reason": stop}, "usage": {"output_tokens": out, **extra}}), _ev("message_stop")]


def messages_scenarios(model):
    thinking = [_ev("content_block_start", {"index": 0, "content_block": {"type": "thinking", "thinking": "", "signature": ""}}),
                _ev("content_block_delta", {"index": 0, "delta": {"type": "thinking_delta", "thinking": "let me "}}),
                _ev("content_block_delta", {"index": 0, "delta": {"type": "thinking_delta", "thinking": "think \u00e9"}}),
                _ev("content_block_delta", {"index": 0, "delta": {"type": "signature_delta", "signature": "SIG=="}}), _ev("content_block_stop", {"index": 0})]
    S = {
        "think": [_start(model)] + thinking + _text(1, "answer") + _end("end_turn"),
        "redacted": [_start(model), _ev("content_block_start", {"index": 0, "content_block": {"type": "redacted_thinking", "data": "ENC"}}), _ev("content_block_stop", {"index": 0})] + _text(1, "x") + _end("end_turn"),
        "multitool": [_start(model)] + _text(0, "I will ", "call") + _tool(1, "tu_1", "echo", '{"te', 'xt": "a"}') + _tool(2, "tu_2", "echo", "", '{"text":"b"}') + _end("tool_use", 9),
        "toolempty": [_start(model)] + _tool(0, "tu_1", "echo") + _end("tool_use"),
        "maxtok": [_start(model)] + _text(0, "cut off") + _end("max_tokens", 20),
        "stopseq": [_start(model)] + _text(0, "a") + [_ev("message_delta", {"delta": {"stop_reason": "stop_sequence", "stop_sequence": "END"}, "usage": {"output_tokens": 2}}), _ev("message_stop")],
        "refusal": [_start(model)] + _text(0, "no") + _end("refusal"),
        "ping": [_start(model), _ev("ping")] + _text(0, "a") + [_ev("ping")] + _end("end_turn"),
        "cache": [_start(model, {"input_tokens": 5, "output_tokens": 1, "cache_creation_input_tokens": 100, "cache_read_input_tokens": 200})] + _text(0, "a") +
                 _end("end_turn", 7, input_tokens=5, cache_read_input_tokens=200),
        "unicode": [_start(model)] + _text(0, "xin ch\u00e0o ", "\U0001f600", "\u2028 \"q\" \\ \n tab\t") + _end("end_turn"),
        "empty": [_start(model)] + _end("end_turn", 0),
        "nostop": [_start(model)] + _text(0, "partial"),
        "nodelta": [_start(model)] + _text(0, "a") + [_ev("message_stop")],
        "err": [_start(model)] + _text(0, "so far")[:2] + [_ev("error", {"error": {"type": "overloaded_error", "message": "Overloaded"}})],
        "errfirst": [_ev("error", {"error": {"type": "api_error", "message": "boom"}})],
        "badjson": [_start(model), b"event: content_block_delta\ndata: {not json\n\n"] + _text(0, "a") + _end("end_turn"),
        "unknownblock": [_start(model), _ev("content_block_start", {"index": 0, "content_block": {"type": "server_tool_use", "id": "s1", "name": "web_search", "input": {}}}),
                         _ev("content_block_delta", {"index": 0, "delta": {"type": "input_json_delta", "partial_json": "{}"}}), _ev("content_block_stop", {"index": 0}),
                         _ev("content_block_start", {"index": 1, "content_block": {"type": "text", "text": "", "citations": []}}),
                         _ev("content_block_delta", {"index": 1, "delta": {"type": "citations_delta", "citation": {"type": "web_search_result_location"}}}),
                         _ev("content_block_delta", {"index": 1, "delta": {"type": "text_delta", "text": "t"}}), _ev("content_block_stop", {"index": 1})] + _end("end_turn"),
        "textinstart": [_start(model), _ev("content_block_start", {"index": 0, "content_block": {"type": "text", "text": "pre"}}), _ev("content_block_delta", {"index": 0, "delta": {"type": "text_delta", "text": "post"}}), _ev("content_block_stop", {"index": 0})] + _end("end_turn"),
        "comment": [b": keepalive\n\n", _start(model)] + _text(0, "a") + _end("end_turn"),
        "crlf": [e.replace(b"\n", b"\r\n") for e in [_start(model)] + _text(0, "a", "b") + _end("end_turn")],
        "nodata": [b"event: ping\n\n", _start(model)] + _text(0, "a") + _end("end_turn"),
        "dataonly": [b"data: " + e.split(b"data: ", 1)[1] for e in [_start(model)] + _text(0, "a") + _end("end_turn")],
        "indexgap": [_start(model)] + _text(3, "a") + _tool(7, "tu_9", "echo", "{}") + _end("tool_use"),
        "bigtext": [_start(model)] + _text(0, *["chunk%d " % i for i in range(40)]) + _end("end_turn", 80),
    }
    return S


def messages_json_scenarios(model):
    ok = lambda content, stop, usage=None: ("json", 200, {"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": content, "stop_reason": stop,
                                                         "usage": usage or {"input_tokens": 3, "output_tokens": 2}})
    return {
        "think": ok([{"type": "thinking", "thinking": "hm", "signature": "S"}, {"type": "text", "text": "answer"}], "end_turn"),
        "multitool": ok([{"type": "text", "text": "calling"}, {"type": "tool_use", "id": "tu_1", "name": "echo", "input": {"text": "a"}}, {"type": "tool_use", "id": "tu_2", "name": "echo", "input": {"text": "b", "n": 2}}], "tool_use"),
        "maxtok": ok([{"type": "text", "text": "cut"}], "max_tokens"),
        "cache": ok([{"type": "text", "text": "a"}], "end_turn", {"input_tokens": 5, "output_tokens": 2, "cache_creation_input_tokens": 100, "cache_read_input_tokens": 200}),
        "empty": ok([], "end_turn"),
        "unicode": ok([{"type": "text", "text": "xin ch\u00e0o \U0001f600 \u2028 \"q\""}], "end_turn"),
        "http400": ("json", 400, {"type": "error", "error": {"type": "invalid_request_error", "message": "bad"}}),
        "http529": ("json", 529, {"type": "error", "error": {"type": "overloaded_error", "message": "Overloaded"}}),
        "http500text": ("raw", 500, b"upstream exploded"),
        "badbody": ("raw", 200, b"{not json"),
    }


def chat_scenarios(model):
    c = lambda d, fin=None, **x: b"data: " + json.dumps({"id": "c1", "object": "chat.completion.chunk", "created": 1, "model": model, "choices": [{"index": 0, "delta": d, "finish_reason": fin}], **x}).encode() + b"\n\n"
    done = b"data: [DONE]\n\n"
    return {
        "usage": [c({"role": "assistant", "content": ""}), c({"content": "a"}), c({}, "stop"), b"data: " + json.dumps({"id": "c1", "choices": [], "usage": {"prompt_tokens": 3, "completion_tokens": 1, "total_tokens": 4}}).encode() + b"\n\n", done],
        "reasoning": [c({"role": "assistant", "reasoning_content": "hmm"}), c({"reasoning_content": " more"}), c({"content": "ans"}, "stop"), done],
        "toolcalls": [c({"role": "assistant", "tool_calls": [{"index": 0, "id": "t1", "type": "function", "function": {"name": "echo", "arguments": ""}}]}),
                      c({"tool_calls": [{"index": 0, "function": {"arguments": '{"te'}}]}), c({"tool_calls": [{"index": 0, "function": {"arguments": 'xt":1}'}}]}), c({}, "tool_calls"), done],
        "nodone": [c({"content": "a"}), c({}, "stop")],
        "crlf": [e.replace(b"\n", b"\r\n") for e in [c({"content": "a"}), c({}, "stop"), done]],
        "comment": [b": ping\n\n", c({"content": "a"}), c({}, "stop"), done],
        "err": [c({"content": "a"}), b'data: {"error": {"message": "mid-stream", "type": "server_error"}}\n\n', done],
        "badjson": [c({"content": "a"}), b"data: {oops\n\n", c({}, "stop"), done],
        "unicode": [c({"content": "xin ch\u00e0o \U0001f600"}), c({}, "stop"), done],
        "emptyfirst": [c({"role": "assistant"}), c({}, "stop"), done],
    }


def apply_scenario(handler, path, j, model):
    """Returns True when the request was answered by a canned scenario."""
    import re as _re
    m = _re.search(r"scn-([a-z0-9]+)(-split|-abort)?$", model)
    if not m:
        return False
    name, mode = m.group(1), m.group(2)
    stream = bool(j.get("stream"))
    if path.endswith("/messages"):
        if stream and name in messages_scenarios(model):
            chunks = messages_scenarios(model)[name]
        elif not stream and name in messages_json_scenarios(model):
            kind, code, body = messages_json_scenarios(model)[name]
            handler._send(code, body)
            return True
        elif stream and name.startswith("http") and name in messages_json_scenarios(model):
            return False
        else:
            return False
    elif path.endswith("/chat/completions") and stream and name in chat_scenarios(model):
        chunks = chat_scenarios(model)[name]
    else:
        return False
    if mode == "-split":
        blob = b"".join(chunks)
        chunks = [blob[i:i + 7] for i in range(0, len(blob), 7)]
    handler.send_response(200); handler.send_header("Content-Type", "text/event-stream"); handler.send_header("Transfer-Encoding", "chunked"); handler.end_headers()
    for ev in chunks:
        handler.wfile.write(b"%x\r\n%s\r\n" % (len(ev), ev)); handler.wfile.flush()
    if mode == "-abort":
        handler.close_connection = True
        return True
    handler.wfile.write(b"0\r\n\r\n")
    return True


class Fake:
    """Recording upstream. Behaviour is chosen by the model id in the request."""

    def __init__(self):
        self.reqs = []
        outer = self

        class H(http.server.BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"
            def log_message(self, *a): pass

            def _body(self):
                n = int(self.headers.get("Content-Length") or 0)
                return self.rfile.read(n) if n else b""

            def _send(self, code, data, ctype="application/json", extra=()):
                if not isinstance(data, bytes): data = json.dumps(data).encode()
                self.send_response(code); self.send_header("Content-Type", ctype); self.send_header("Content-Length", str(len(data)))
                for k, v in extra: self.send_header(k, v)
                self.end_headers(); self.wfile.write(data)

            def _sse(self, events):
                self.send_response(200); self.send_header("Content-Type", "text/event-stream"); self.send_header("Transfer-Encoding", "chunked"); self.end_headers()
                for ev in events:
                    self.wfile.write(b"%x\r\n%s\r\n" % (len(ev), ev)); self.wfile.flush()
                self.wfile.write(b"0\r\n\r\n")

            def _rec(self, body):
                outer.reqs.append({"method": self.command, "path": self.path, "body": body,
                                   "auth": self.headers.get("Authorization") or self.headers.get("x-api-key") or "",
                                   "ver": self.headers.get("anthropic-version"), "beta": self.headers.get("anthropic-beta"),
                                   "ctype": self.headers.get("Content-Type"), "accept": self.headers.get("Accept")})

            def do_GET(self):
                self._rec(None)
                p = self.path.split("?")[0]
                if p.endswith("/v1/models") and "limit=100" in self.path:
                    return self._send(200, {"data": [{"id": "claude-haiku-5-5", "max_input_tokens": 200000, "max_tokens": 64000},
                                                      {"id": "claude-sonnet-5-5"}], "has_more": False})
                if p.endswith("/models"):
                    return self._send(200, {"object": "list", "data": [{"id": "gpt-6-luna"}, {"id": "cx/gpt-6-luna"}, {"id": "secret-model"}, {"id": "ag/gemini-3.8-flash"}]})
                self._send(404, {"error": "nope"})

            def do_POST(self):
                raw = self._body()
                try: j = json.loads(raw) if raw else None
                except ValueError: j = None
                self._rec(raw.decode("utf-8", "replace"))
                path, model = self.path.split("?")[0], (j or {}).get("model", "")
                path_ = path
                if "scn-http" in model:
                    kind, code, body = messages_json_scenarios(model)[model.split("scn-")[1]]
                    return self._send(code, body)
                if apply_scenario(self, path_, j or {}, model):
                    return
                if "err429" in model:
                    return self._send(429, {"error": {"message": "slow down", "type": "rate_limit"}}, extra=[("Retry-After", "3")])
                if path.endswith("/chat/completions"):
                    if j.get("stream"):
                        if "empty" in model:
                            return self._sse([b'data: {"id":"c","created":1,"model":"%s","choices":[{"delta":{"role":"assistant"}}]}\n\n' % model.encode(),
                                              b'data: {"id":"c","created":1,"model":"%s","choices":[{"delta":{},"finish_reason":"stop"}]}\n\n' % model.encode(), b"data: [DONE]\n\n"])
                        return self._sse([b'data: {"choices":[{"delta":{"content":"he"}}]}\n\n', b'data: {"choices":[{"delta":{"content":"llo"},"finish_reason":"stop"}]}\n\n', b"data: [DONE]\n\n"])
                    return self._send(200, {"id": "c1", "object": "chat.completion", "model": model,
                                            "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}, "finish_reason": "stop"}]})
                if path.endswith("/messages/count_tokens"):
                    return self._send(200, {"input_tokens": 7})
                if path.endswith("/messages"):
                    tool = "tool" in model
                    if j.get("stream"):
                        ev = lambda t, d: b"event: %s\ndata: %s\n\n" % (t.encode(), json.dumps(d).encode())
                        out = [ev("message_start", {"type": "message_start", "message": {"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": [], "usage": {"input_tokens": 11, "output_tokens": 1}}})]
                        if tool:
                            out += [ev("content_block_start", {"type": "content_block_start", "index": 0, "content_block": {"type": "tool_use", "id": "tu_1", "name": "echo", "input": {}}}),
                                    ev("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "{\"text\":"}}),
                                    ev("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "input_json_delta", "partial_json": "\"ok\"}"}}),
                                    ev("content_block_stop", {"type": "content_block_stop", "index": 0})]
                            stop = "tool_use"
                        else:
                            out += [ev("content_block_start", {"type": "content_block_start", "index": 0, "content_block": {"type": "text", "text": ""}}),
                                    ev("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "PO"}}),
                                    ev("content_block_delta", {"type": "content_block_delta", "index": 0, "delta": {"type": "text_delta", "text": "NG"}}),
                                    ev("content_block_stop", {"type": "content_block_stop", "index": 0})]
                            stop = "end_turn"
                        out += [ev("message_delta", {"type": "message_delta", "delta": {"stop_reason": stop}, "usage": {"output_tokens": 5}}), ev("message_stop", {"type": "message_stop"})]
                        return self._sse(out)
                    return self._send(200, {"id": "msg_1", "type": "message", "role": "assistant", "model": model, "content": [{"type": "text", "text": "hi"}],
                                            "stop_reason": "end_turn", "usage": {"input_tokens": 3, "output_tokens": 2}})
                if path.endswith("/responses"):
                    return self._send(200, {"id": "r1", "object": "response", "model": model, "output": []})
                self._send(404, {"error": "nope"})

        self.httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), H)
        self.httpd.daemon_threads = True
        self.url = f"http://127.0.0.1:{self.httpd.server_address[1]}"
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()


def free_port():
    s = socket.socket(); s.bind(("127.0.0.1", 0)); p = s.getsockname()[1]; s.close(); return p


CONFIG = """[server]
port = {port}
[auth]
extra_tokens = ["env:ALIAS_TOKEN"]
[defaults]
provider = "al"
messages_provider = "cl"
[effort]
default = "medium"
[fast]
clients = {{ codex_desktop = false }}
[aliases]
claude-luna = "al/cx/gpt-6-luna"
luna-fast = "al/cx/gpt-6-luna@fast"
claude-flash = "al/ag/gemini-3.8-flash"
haiku = "cl/claude-haiku-5-5"
[providers.al]
kind = "openai"
base_url = "{up}/v1"
api_key = "env:AL_KEY"
fast = true
fast_models = ["cx/*", "gpt-*"]
effort = "medium"
effort_endpoints = ["chat"]
effort_style = "suffix"
effort_style_models = ["ag/gemini*"]
fix_empty_stream = true
hide_models = ["secret-*"]
fast_suffix = true
[providers.nr]
kind = "openai"
base_url = "{up}/nr"
api_key = "env:NR_KEY"
listed = false
fast = true
[providers.cl]
kind = "anthropic"
base_url = "{up}"
api_key = "env:ANT_KEY"
efforts = ["low", "medium", "high"]
"""


class Mux:
    def __init__(self, cmd, cwd, up_url):
        self.port, self.home = free_port(), Path(tempfile.mkdtemp())
        (self.home / "config.toml").write_text(CONFIG.format(port=self.port, up=up_url))
        (self.home / "token").write_text(TOKEN)
        env = {**os.environ, **KEYS, "ROUTER_MUX_HOME": str(self.home), "HOME": str(self.home)}
        self.p = subprocess.Popen(shlex.split(cmd) + ["serve", "--port", str(self.port)], cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        for _ in range(100):
            try: socket.create_connection(("127.0.0.1", self.port), 0.2).close(); return
            except OSError: time.sleep(0.1)
        raise SystemExit(f"{cmd}: did not start: {self.p.stderr.read(500)!r}")

    def stop(self):
        self.p.terminate()
        try: self.p.wait(3)
        except Exception: self.p.kill()


def call(port, method, path, body=None, headers=None, token=TOKEN, host=None):
    h = {"Content-Type": "application/json"}
    if token: h["Authorization"] = f"Bearer {token}"
    h.update(headers or {})
    if host: h["Host"] = host
    c = http.client.HTTPConnection("127.0.0.1", port, timeout=15)
    data = json.dumps(body) if isinstance(body, (dict, list)) else body
    c.request(method, path, body=data, headers=h)
    r = c.getresponse(); raw = r.read(); c.close()
    return r.status, {k.lower(): v for k, v in r.getheaders()}, raw


import re
_VOLATILE = [(re.compile(r"chatcmpl-[0-9a-f]{12,}"), "chatcmpl-X"), (re.compile(r"\b([a-z]+)_[0-9a-f]{16,}"), r"\1_X"),
             (re.compile(r'"(created|created_at)": \d+'), r'"\1": T')]


def vol(s):
    for rx, to in _VOLATILE: s = rx.sub(to, s)
    return s


def norm(raw):
    if raw is None: return None
    try: return vol(json.dumps(json.loads(raw), ensure_ascii=False))  # order-sensitive
    except (ValueError, TypeError): return raw if isinstance(raw, str) else raw.decode("utf-8", "replace")


def sse_norm(raw):
    out = []
    for blk in raw.decode("utf-8", "replace").split("\n\n"):
        blk = blk.strip("\n")
        if not blk: continue
        lines = []
        for ln in blk.split("\n"):
            if ln.startswith("data:") and ln[5:].strip() not in ("[DONE]",):
                try: ln = "data: " + json.dumps(json.loads(ln[5:]), ensure_ascii=False)
                except ValueError: pass
            lines.append(vol(ln))
        out.append("\n".join(lines))
    return out


U = [{"role": "user", "content": "hi"}]
def chat(model, **kw): return ("POST", "/v1/chat/completions", {"model": model, "messages": U, **kw}, {})
def resp(model, **kw): return ("POST", "/v1/responses", {"model": model, "input": "hi", **kw}, {})
def msgs(model, **kw): return ("POST", "/v1/messages", {"model": model, "max_tokens": 40, "messages": U, **kw}, {"anthropic-version": "2023-06-01"})
TOOLS = [{"type": "function", "function": {"name": "echo", "description": "d", "parameters": {"type": "OBJECT", "properties": {"text": {"type": "STRING"}, "n": {"type": "INTEGER"}}, "required": ["text"]}}}]
CASES = {
    "chat bare": chat("gpt-6-luna"), "chat cx": chat("cx/gpt-6-luna"), "chat al/cx": chat("al/cx/gpt-6-luna"),
    "chat gemini default effort": chat("al/ag/gemini-3.8-flash"), "chat gemini client suffix": chat("al/ag/gemini-3.8-flash-low"),
    "chat gemini marker": ("POST", "/v1/chat/completions", {"model": "al/ag/gemini-3.8-flash-low", "messages": [{"role": "user", "content": "#high hi"}]}, {}),
    "chat marker low": ("POST", "/v1/chat/completions", {"model": "al/cx/gpt-6-luna", "messages": [{"role": "user", "content": "#low hi"}]}, {}),
    "chat marker multipart": ("POST", "/v1/chat/completions", {"model": "al/cx/gpt-6-luna", "messages": [{"role": "user", "content": [{"type": "text", "text": "#xhigh hi"}, {"type": "text", "text": "x"}]}]}, {}),
    "chat client effort": chat("al/cx/gpt-6-luna", reasoning_effort="high"),
    "chat suffix @high": chat("al/cx/gpt-6-luna@high"), "chat header effort": ("POST", "/v1/chat/completions", {"model": "al/cx/gpt-6-luna", "messages": U}, {"x-mux-effort": "low"}),
    "chat alias": chat("claude-luna"), "chat alias fast": chat("luna-fast"), "chat -fast suffix": chat("al/cx/gpt-6-luna-fast"),
    "chat @slow": chat("al/cx/gpt-6-luna@slow", service_tier="priority"), "chat flex kept": chat("al/cx/gpt-6-luna@fast", service_tier="flex"),
    "chat tier fast spelling": chat("al/cx/gpt-6-luna@fast", service_tier="fast"), "chat x-mux-fast": ("POST", "/v1/chat/completions", {"model": "al/cx/gpt-6-luna", "messages": U}, {"x-mux-fast": "1"}),
    "chat codex_desktop off": ("POST", "/v1/chat/completions", {"model": "al/cx/gpt-6-luna@fast", "messages": U}, {"originator": "Codex Desktop"}),
    "chat non-fast model": chat("al/ag/gemini-3.8-flash@fast"),
    "chat nr": chat("nr/anything"), "chat nr fast": chat("nr/anything@fast"), "chat hidden": chat("al/secret-model"), "chat unknown prefix": chat("zz/foo"),
    "chat err429": chat("al/err429"), "chat stream": chat("al/cx/gpt-6-luna", stream=True), "chat stream empty fix": chat("al/cx/empty", stream=True),
    "chat tools gemini enum": chat("al/ag/gemini-3.8-flash", tools=TOOLS),
    "chat cl bridge": chat("cl/claude-haiku-5-5"), "chat cl bridge stream": chat("cl/claude-haiku-5-5", stream=True, max_tokens=20),
    "chat cl bridge tools": chat("cl/claude-tool-5", tools=TOOLS, tool_choice="required"), "chat cl bridge tools stream": chat("cl/claude-tool-5", tools=TOOLS, stream=True),
    "chat cl normalized": chat("cl/haiku-5.5"), "chat cl effort high": chat("cl/claude-sonnet-5-5@high"),
    "responses al": resp("al/cx/gpt-6-luna"), "responses al effort": resp("al/cx/gpt-6-luna", reasoning={"effort": "high"}),
    "responses codex_exec fast": ("POST", "/v1/responses", {"model": "al/cx/gpt-6-luna@fast", "input": "hi"}, {"originator": "codex_exec"}),
    "responses cl stream": resp("cl/claude-haiku-5-5", stream=True), "responses cl": resp("cl/claude-haiku-5-5"),
    "responses cl tool stream": ("POST", "/v1/responses", {"model": "cl/claude-tool-5", "stream": True, "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "x"}]}],
                                                          "tools": [{"type": "function", "name": "echo", "description": "d", "parameters": {"type": "object", "properties": {"text": {"type": "string"}}}}]}, {}),
    "responses cl history": ("POST", "/v1/responses", {"model": "cl/claude-haiku-5-5", "input": [
        {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "q"}]},
        {"type": "function_call", "call_id": "c1", "name": "echo", "arguments": "{\"text\":\"a\"}"},
        {"type": "function_call_output", "call_id": "c1", "output": "done"},
        {"type": "function_call_output", "output": "orphan"},
        {"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "a"}]}], "instructions": "be brief"}, {}),
    "messages cl": msgs("cl/claude-haiku-5-5"), "messages bare claude": msgs("claude-sonnet-5-5"), "messages alias haiku": msgs("haiku"),
    "messages stream": msgs("cl/claude-haiku-5-5", stream=True), "messages effort": msgs("cl/claude-sonnet-5-5@high"), "messages tier stripped": msgs("cl/claude-haiku-5-5", service_tier="priority"),
    "messages beta": ("POST", "/v1/messages", {"model": "cl/claude-haiku-5-5", "max_tokens": 5, "messages": U}, {"anthropic-version": "2023-06-01", "anthropic-beta": "context-1m-2025-08-07"}),
    "messages count_tokens": ("POST", "/v1/messages/count_tokens", {"model": "cl/claude-haiku-5-5", "messages": U}, {"anthropic-version": "2023-06-01"}),
    "messages on openai provider": msgs("al/cx/gpt-6-luna"),
    "embeddings passthrough": ("POST", "/v1/embeddings", {"model": "al/text-embedding", "input": "hi"}, {}),
    "no model": ("POST", "/v1/chat/completions", {"messages": U}, {}), "bad json": ("POST", "/v1/chat/completions", "{not json", {}),
    "auth wrong": ("POST", "/v1/chat/completions", {"model": "gpt-6-luna", "messages": U}, {"Authorization": "Bearer nope"}),
    "auth x-api-key": ("POST", "/v1/chat/completions", {"model": "gpt-6-luna", "messages": U}, {"Authorization": "", "x-api-key": TOKEN}),
    "auth none": ("POST", "/v1/chat/completions", {"model": "gpt-6-luna", "messages": U}, {"Authorization": ""}),
    "host evil": ("GET", "/v1/models", None, {"Host": "evil.example.com"}), "origin browser": ("GET", "/v1/models", None, {"Origin": "http://evil.example.com"}),
    "options": ("OPTIONS", "/v1/chat/completions", None, {}), "healthz": ("GET", "/healthz", None, {"Authorization": ""}),
    "models": ("GET", "/v1/models", None, {}), "models anthropic": ("GET", "/v1/models", None, {"anthropic-version": "2023-06-01"}),
    "provider models al": ("GET", "/v1/al/models", None, {}), "provider models cl": ("GET", "/v1/cl/models", None, {}), "provider models nr": ("GET", "/v1/nr/models", None, {}),
    "unknown path": ("GET", "/v1/nope/thing", None, {}), "mux status": ("GET", "/v1/mux/status", None, {}),
    "big body 413": ("POST", "/v1/chat/completions", "x" * 10, {"Content-Length": "999999999999"}),
}

def _scn_cases():
    c = {}
    for n in ["think", "redacted", "multitool", "toolempty", "maxtok", "stopseq", "refusal", "ping", "cache", "unicode", "empty", "nostop", "nodelta", "err", "errfirst", "badjson",
              "unknownblock", "textinstart", "comment", "crlf", "nodata", "dataonly", "indexgap", "bigtext"]:
        m = "cl/claude-scn-" + n
        c[f"scn messages stream {n}"] = msgs(m, stream=True)
        c[f"scn chat bridge stream {n}"] = chat(m, stream=True, tools=TOOLS)
        c[f"scn responses stream {n}"] = resp(m, stream=True)
    for n in ["think", "multitool", "ping", "cache", "err", "nostop", "crlf"]:
        m = "cl/claude-scn-" + n
        c[f"scn messages stream {n} split"] = msgs(m + "-split", stream=True)
        c[f"scn chat bridge stream {n} split"] = chat(m + "-split", stream=True)
    for n in ["think", "multitool", "maxtok", "cache", "empty", "unicode", "http400", "http529", "http500text", "badbody"]:
        m = "cl/claude-scn-" + n
        c[f"scn messages json {n}"] = msgs(m)
        c[f"scn chat bridge json {n}"] = chat(m, tools=TOOLS)
        c[f"scn responses json {n}"] = resp(m)
    for n in ["http400", "http529", "http500text"]:
        c[f"scn messages stream {n}"] = msgs("cl/claude-scn-" + n, stream=True)
        c[f"scn chat bridge stream {n}"] = chat("cl/claude-scn-" + n, stream=True)
    for n in ["usage", "reasoning", "toolcalls", "nodone", "crlf", "comment", "err", "badjson", "unicode", "emptyfirst"]:
        c[f"scn chat passthrough {n}"] = chat("al/gpt-scn-" + n, stream=True)
        c[f"scn chat passthrough {n} split"] = chat("al/gpt-scn-" + n + "-split", stream=True)
    for n in ["think", "multitool", "nostop"]:  # upstream drops the connection mid-stream
        c[f"scn messages stream {n} abort"] = msgs(f"cl/claude-scn-{n}-abort", stream=True)
        c[f"scn chat bridge stream {n} abort"] = chat(f"cl/claude-scn-{n}-abort", stream=True)
        c[f"scn responses stream {n} abort"] = resp(f"cl/claude-scn-{n}-abort", stream=True)
    for n in ["usage", "toolcalls"]:
        c[f"scn chat passthrough {n} abort"] = chat(f"al/gpt-scn-{n}-abort", stream=True)
    return c


CASES.update(_scn_cases())
SKIP_RESP_HEADERS = {"date", "server", "connection", "content-length", "transfer-encoding", "keep-alive", "x-request-id"}


def run(mux, fake):
    out = {}
    for name, (m, path, body, hdr) in CASES.items():
        fake.reqs.clear()
        try:
            st, h, raw = call(mux.port, m, path, body, hdr)
        except Exception as e:
            out[name] = {"client": f"EXC {type(e).__name__}"}; continue
        time.sleep(0.03)
        ct = h.get("content-type", "")
        out[name] = {"status": st, "ctype": ct.split(";")[0], "retry": h.get("retry-after"),
                     "body": sse_norm(raw) if "event-stream" in ct else norm(raw),
                     "up": sorted(([{k: v for k, v in r.items() if k != "body"} | {"body": norm(r["body"])} for r in fake.reqs]), key=lambda r: json.dumps(r, sort_keys=True))}
    return out


def models_view(out):
    # /v1/models comparison ignores order of providers only when both sides produce the same set
    return out


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--py", required=True); ap.add_argument("--py-cwd", default="."); ap.add_argument("--go"); ap.add_argument("--py2")
    ap.add_argument("--only"); ap.add_argument("-v", action="store_true")
    a = ap.parse_args()
    fake = Fake()
    A = Mux(a.py, a.py_cwd, fake.url)
    other = Mux(a.go, ".", fake.url) if a.go else Mux(a.py2, a.py_cwd, fake.url)
    try:
        ra, rb = run(A, fake), run(other, fake)
    finally:
        A.stop(); other.stop()
    bad = 0
    for k in CASES:
        if a.only and a.only not in k: continue
        x, y = ra[k], rb[k]
        # the status body of /v1/mux/status and the ports differ by construction
        if k == "mux status":
            x, y = {**x, "body": None}, {**y, "body": None}
        if x == y:
            if a.v: print("SAME", k)
            continue
        bad += 1
        print("DIFF", k)
        for key in ("status", "ctype", "retry", "body", "client"):
            if x.get(key) != y.get(key): print(f"   {key}: py={str(x.get(key))[:300]}\n   {'':{len(key)}}  go={str(y.get(key))[:300]}")
        if x.get("up") != y.get("up"):
            print(f"   upstream py={json.dumps(x.get('up'))[:700]}\n   upstream go={json.dumps(y.get('up'))[:700]}")
    print(f"\n{len(CASES) - bad}/{len(CASES)} identical")
    sys.exit(1 if bad else 0)


main()
