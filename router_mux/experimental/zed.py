#!/usr/bin/env python3
"""EXPERIMENTAL. Zed hosted models (cloud.zed.dev, Zed student/Pro plan) as a Responses-API upstream (provider kind "zed").

Flow (same as the Zed editor): access token from the desktop keyring (written when you sign in to Zed)
-> POST /client/llm_tokens -> short-lived LLM JWT -> POST /completions {provider, model, provider_request}.
For provider "open_ai" provider_request is a plain OpenAI Responses request and the reply is NDJSON
{"event": <Responses event>} / {"status": ...}, which we turn back into SSE.
Requests go through the provider's `proxy` (or ZED_PROXY, or the proxy from Zed's settings.json; none by default)
because OpenAI models are geo-blocked from some edges (HTTP 451).
MCP tools are dropped from zed/ requests (they are ~25% of every turn's input, billed against the plan);
set ZED_MCP_ALLOW=agentmemory,codegraph (server names, comma-separated) in the mux environment to keep some.
Needs `curl` and `secret-tool` (libsecret, Linux). Not an official API: Zed may change or block it, and using the
Zed login outside the editor may violate its terms.
"""
import base64, json, os, re, subprocess, sys, threading, time, uuid

CLOUD = "https://cloud.zed.dev"
VERSION = os.environ.get("ZED_VERSION", "1.28.1")
_lock = threading.Lock()
_llm = {"token": None, "exp": 0.0}
_models = {"data": None, "at": 0.0}
_MCP_GENERIC = {"list_mcp_resources", "list_mcp_resource_templates", "read_mcp_resource"}
_ITEMS = {"message", "function_call", "function_call_output", "custom_tool_call", "custom_tool_call_output",
          "reasoning", "compaction", "compaction_summary"}


PROXY = None  # set by configure(); None = fall back to ZED_PROXY, then Zed's own settings, then no proxy


def configure(proxy=None, mcp_allow=None):
    global PROXY, MCP_ALLOW
    PROXY = proxy
    if mcp_allow is not None:
        MCP_ALLOW = ",".join(mcp_allow) if isinstance(mcp_allow, (list, tuple)) else str(mcp_allow)


MCP_ALLOW = None


def _proxy():
    if PROXY is not None:
        return PROXY
    if os.environ.get("ZED_PROXY") is not None:
        return os.environ["ZED_PROXY"]
    try:
        m = re.search(r'^\s*"proxy"\s*:\s*"([^"]+)"', open(os.path.expanduser("~/.config/zed/settings.json")).read(), re.M)
        if m:
            return m.group(1)
    except OSError:
        pass
    return ""


def _creds():
    r = subprocess.run(["secret-tool", "search", "url", "https://zed.dev"], capture_output=True, text=True)
    out = r.stdout + r.stderr  # secret-tool prints item attributes on stderr
    uid = re.search(r"attribute\.username = (\d+)", out)
    if not uid:
        raise RuntimeError("no Zed credential in the keyring: sign in to Zed once")
    tok = subprocess.run(["secret-tool", "lookup", "url", "https://zed.dev", "username", uid.group(1)],
                         capture_output=True, text=True).stdout.strip()
    return uid.group(1), tok


def _q(s):  # curl config-file string escaping
    return '"' + s.replace("\\", "\\\\").replace('"', '\\"') + '"'


def _curl(path, headers, body=None, timeout=900):
    """Start curl (secrets go through stdin config, not argv). Returns (status, header_lines, Popen)."""
    cfg = [f"url = {_q(CLOUD + path)}", "silent", "no-buffer", "dump-header = -", f"max-time = {timeout}"]
    if _proxy():
        cfg.append(f"proxy = {_q(_proxy())}")
    cfg += [f"header = {_q(f'{k}: {v}')}" for k, v in headers.items()]
    if body is not None:
        cfg.append(f"data-binary = {_q(json.dumps(body))}")
    p = subprocess.Popen(["curl", "-K", "-"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
    p.stdin.write("\n".join(cfg).encode())
    p.stdin.close()
    status, hdrs = 0, []
    while True:  # header block(s); a body line never starts with "HTTP/"
        line = p.stdout.readline().decode(errors="replace").rstrip("\r\n")
        if line.startswith("HTTP/"):
            status, hdrs = int(line.split()[1]), []
        elif line == "":
            break
        else:
            hdrs.append(line.lower())
    return status, hdrs, p


def _json(path, headers, body=None):
    status, _, p = _curl(path, headers, body, timeout=60)
    data = p.stdout.read()
    p.wait()
    return status, data


def _jwt_exp(tok):
    try:
        pl = tok.split(".")[1]
        return float(json.loads(base64.urlsafe_b64decode(pl + "=" * (-len(pl) % 4)))["exp"])
    except Exception:
        return time.time() + 300


def llm_token(force=False):
    with _lock:
        if not force and _llm["token"] and _llm["exp"] - 60 > time.time():
            return _llm["token"]
        uid, tok = _creds()
        h = {"Authorization": f"{uid} {tok}", "Content-Type": "application/json", "User-Agent": f"Zed/{VERSION}"}
        status, data = _json("/client/users/me", h)
        if status != 200:
            raise RuntimeError(f"Zed access token rejected (HTTP {status}): sign in to Zed again")
        org = json.loads(data).get("default_organization_id")
        status, data = _json("/client/llm_tokens", h, {"organization_id": org})
        if status != 200:
            raise RuntimeError(f"llm_tokens HTTP {status}: {data[:160].decode(errors='replace')}")
        _llm["token"] = json.loads(data)["token"]
        _llm["exp"] = _jwt_exp(_llm["token"])
        return _llm["token"]


def _headers(tok):
    return {"Authorization": f"Bearer {tok}", "Content-Type": "application/json", "User-Agent": f"Zed/{VERSION}",
            "x-zed-version": VERSION, "x-zed-client-supports-status-messages": "true",
            "x-zed-client-supports-stream-ended-request-completion-status": "true"}


def raw_models():
    if _models["data"] is None or time.time() - _models["at"] > 300:
        for force in (False, True):
            status, data = _json("/models", _headers(llm_token(force)))
            if status != 401:
                break
        if status != 200:
            raise RuntimeError(f"/models HTTP {status}: {data[:160].decode(errors='replace')}")
        _models["data"], _models["at"] = json.loads(data)["models"], time.time()
    return _models["data"]


def list_models():
    """/v1/zed/models (only OpenAI-provider models are supported)."""
    return {"object": "list", "data": [
        {"id": m["id"], "context_length": m.get("max_token_count"), "capabilities": {"vision": bool(m.get("supports_images"))}}
        for m in raw_models() if m.get("provider") == "open_ai"]}


def _err(handler, code, msg, typ="upstream_error"):
    print(f"[mux] zed error {code}: {msg[:400]}", file=sys.stderr, flush=True)
    handler.send_response(code)
    handler.send_header("Content-Type", "application/json")
    handler.end_headers()
    handler.wfile.write(json.dumps({"error": {"message": msg, "type": typ}}).encode())


def _sse(w, ev):
    w.write(f"event: {ev['type']}\ndata: {json.dumps(ev)}\n\n".encode())
    w.flush()


def _item(i):
    """Short-hand {"role", "content": str} items -> typed message items, which is all Zed's parser accepts."""
    if "type" not in i and "role" in i:
        i = {**i, "type": "message"}
    if i.get("type") == "reasoning" and i.get("content") is None:  # Codex replays reasoning with content: null
        i = {k: v for k, v in i.items() if k != "content"}
    if i.get("type") in ("function_call", "custom_tool_call") and i.get("namespace"):  # see _tools: namespaces are folded into the name
        i = {**{k: v for k, v in i.items() if k != "namespace"}, "name": f"{i['namespace']}__{i['name']}"}
    if i.get("type") == "message" and isinstance(i.get("content"), str):
        kind = "output_text" if i.get("role") == "assistant" else "input_text"
        i = {**i, "content": [{"type": kind, "text": i["content"]}]}
    return i


def _tools(tools):
    """Zed's parser takes only function/custom tools: flatten Codex namespaces into "<namespace>__<name>"
    (amap remembers the split so replies can be mapped back), drop built-in tool types."""
    allow = {x.strip() for x in (MCP_ALLOW if MCP_ALLOW is not None else os.environ.get("ZED_MCP_ALLOW", "")).split(",") if x.strip()}
    out, amap = [], {}
    for t in tools or []:
        ns = t.get("name") if t.get("type") == "namespace" else None
        if ns and ns.startswith("mcp__") and ns[5:].strip("_") not in allow:  # MCP schemas cost credit every turn
            continue
        if not allow and t.get("name") in _MCP_GENERIC:
            continue
        for u in (t.get("tools", []) if ns else [t]):
            if u.get("type") in ("function", "custom"):
                flat = f"{ns}__{u['name']}" if ns else u["name"]
                if flat not in {x["name"] for x in out}:
                    out.append({**u, "name": flat})
                    if ns:
                        amap[flat] = (ns, u["name"])
    return out, amap


def _back(ev, amap):
    """Restore namespace/name on tool calls coming back from Zed so Codex can route them to the MCP server."""
    def fix(it):
        if isinstance(it, dict) and it.get("type") in ("function_call", "custom_tool_call") and it.get("name") in amap:
            it["namespace"], it["name"] = amap[it["name"]]
    fix(ev.get("item"))
    if isinstance(ev.get("response"), dict):
        for o in ev["response"].get("output") or []:
            fix(o)
    if ev.get("name") in amap:
        ev["name"] = amap[ev["name"]][1]


def _open(j):
    model = j["model"].removeprefix("zed/")
    known = {m["id"]: m.get("provider") for m in raw_models()}
    if model not in known:
        raise ValueError(f"unknown Zed model {model!r}; available: {sorted(known)}")
    if known[model] != "open_ai":
        raise ValueError(f"Zed provider {known[model]!r} is not supported by the mux (open_ai only)")
    if isinstance(j.get("input"), str):  # Zed's parser only takes the item-list form
        j = {**j, "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": j["input"]}]}]}
    tools, amap = _tools(j.get("tools"))
    j = {**j, "input": [i for i in map(_item, j.get("input", [])) if i.get("type") in _ITEMS], "tools": tools}  # Zed's parser rejects other item types
    body = {"thread_id": str(uuid.uuid4()), "prompt_id": str(uuid.uuid4()), "intent": "user_prompt",
            "provider": "open_ai", "model": model, "provider_request": {**j, "model": model, "stream": True}}
    if os.environ.get("ZED_DEBUG"):  # dump the outgoing provider_request (no credentials in it) for payload debugging
        open(os.environ["ZED_DEBUG"], "w").write(json.dumps(body["provider_request"]))
    for force in (False, True):  # one retry with a fresh LLM token when the JWT is rejected
        status, hdrs, p = _curl("/completions", _headers(llm_token(force)), body)
        if status != 401 or force:
            return status, hdrs, p, amap
        p.stdout.read()
        p.wait()


def stream(j, handler):
    """Serve a Responses request from Zed; writes SSE (stream) or one JSON response (non-stream)."""
    want_stream = bool(j.get("stream"))
    try:
        status, hdrs, p, amap = _open(j)
    except ValueError as e:
        return _err(handler, 400, str(e), "invalid_request_error")
    except Exception as e:
        return _err(handler, 502, f"[zed] {type(e).__name__}: {e}")
    if status != 200:
        msg = p.stdout.read().decode(errors="replace")
        p.wait()
        return _err(handler, status or 502, f"[zed {status}] {msg[:600]}")
    w = handler.wfile
    if want_stream:
        handler.send_response(200)
        handler.send_header("Content-Type", "text/event-stream")
        handler.end_headers()
    final = None
    for raw in p.stdout:
        line = raw.decode(errors="replace").strip()
        if not line:
            continue
        try:
            obj = json.loads(line)
        except ValueError:
            continue
        if "event" in obj:
            ev = obj["event"]
            _back(ev, amap)
            if ev.get("type") == "response.completed":
                final = ev["response"]
            if want_stream:
                _sse(w, ev)
        elif "status" in obj:
            st = obj["status"]
            name, data = (st, obj) if isinstance(st, str) else next(iter(st.items()))
            if name == "failed":
                msg = data.get("message") if isinstance(data, dict) else str(data)
                if want_stream:
                    _sse(w, {"type": "response.failed", "response": {"status": "failed", "error": {"code": "zed_failed", "message": msg}}})
                    p.kill()
                    return
                p.kill()
                return _err(handler, 502, f"[zed] {msg}")
    p.wait()
    if not want_stream:
        handler.send_response(200)
        handler.send_header("Content-Type", "application/json")
        handler.end_headers()
        w.write(json.dumps(final or {"error": "no response.completed from Zed"}).encode())
