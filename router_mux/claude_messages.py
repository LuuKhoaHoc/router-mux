"""OpenAI Responses / chat <-> Anthropic Messages translation for router-mux.

One `Upstream` per Anthropic-style provider carries its base URL, its auth headers and whether it is the OAuth
(Claude Code login) flavour. OAuth needs the Claude Code identity: a fixed system prefix and `mcp__`-prefixed tool names.
An API-key upstream sends neither.
"""
import base64, hashlib, json, time, urllib.error, uuid

from . import upstream as pool

CC_PREFIX = "You are Claude Code, Anthropic's official CLI for Claude."
TAG = "claude:"  # marks reasoning.encrypted_content we produced (thinking blocks + signatures)


class Upstream:
    def __init__(self, base, headers_fn, oauth=False):
        self.api = base.rstrip("/").removesuffix("/v1") + "/v1"
        self.headers, self.oauth, self.limits = headers_fn, oauth, {}  # limits: model -> (max_input_tokens, max_tokens)

    def list_models(self):
        r = pool.open(self.api + "/models?limit=100", headers=self.headers(), timeout=30)
        data = json.load(r)["data"]
        self.limits.update({m["id"]: (m.get("max_input_tokens") or 200000, m.get("max_tokens") or 64000) for m in data})
        return {"object": "list", "data": [{"id": m["id"], "object": "model", "max_input_tokens": self.limits[m["id"]][0],
                                            "max_tokens": self.limits[m["id"]][1]} for m in data]}


def relay(j, handler, up):
    """Native Messages passthrough (Claude Desktop/Code): the model id is already the upstream id; swap in the provider's auth, stream back as-is."""
    j.pop("service_tier", None)
    if up.oauth:
        sys_ = j.get("system") or []
        if isinstance(sys_, str):
            sys_ = [{"type": "text", "text": sys_}]
        if not (sys_ and sys_[0].get("text", "").startswith(CC_PREFIX)):  # OAuth answers 429 "Error" without it
            j["system"] = [{"type": "text", "text": CC_PREFIX}] + sys_
    h = up.headers()
    extra = handler.headers.get("anthropic-beta")
    if extra:  # keep the client's betas (context-1m, effort, ...) on top of the OAuth ones
        h["anthropic-beta"] = ",".join(dict.fromkeys(b for b in (h.get("anthropic-beta") or "").split(",") + extra.split(",") if b))
    path = handler.path[handler.path.index("/messages"):]  # /messages or /messages/count_tokens
    try:
        r = pool.open(up.api + path, json.dumps(j).encode(), h)
    except urllib.error.HTTPError as e:
        r = e
    handler.send_response(r.status)
    handler.send_header("Content-Type", r.headers.get("Content-Type", "application/json"))
    handler.end_headers()
    while chunk := r.read1(65536):
        handler.wfile.write(chunk)
        handler.wfile.flush()


# ---------- request ----------

def _wire(name, oauth):  # OAuth billing classifier wants mcp__-prefixed tool names; API keys keep the name
    w = name if (name.startswith("mcp__") or not oauth) else "mcp__" + name
    return w if len(w) <= 64 else w[:55] + "_" + hashlib.sha1(w.encode()).hexdigest()[:8]


def _schema(sc):
    """Anthropic rejects oneOf/allOf/anyOf at the top level of input_schema: flatten branches into one object."""
    sc = dict(sc or {})
    branches = [b for k in ("oneOf", "anyOf", "allOf") for b in sc.pop(k, []) or [] if isinstance(b, dict)]
    if branches:
        props = dict(sc.get("properties") or {})
        for b in branches:
            props.update(b.get("properties") or {})
        sc["properties"] = props
        sc.pop("required", None)  # ponytail: branch-specific required can't be merged; the tool validates itself
        alts = " | ".join(",".join(b.get("required") or []) for b in branches if b.get("required"))
        if alts:
            sc["description"] = (sc.get("description", "") + f" Required field sets (one of): {alts}").strip()
    sc["type"] = "object"
    sc.setdefault("properties", {})
    return sc


def _loose(schema):
    """Top-level properties with no declared type (e.g. call_mcp_tool.Arguments): Claude may send them as a JSON string."""
    return frozenset(k for k, v in (schema.get("properties") or {}).items()
                     if isinstance(v, dict) and not {"type", "anyOf", "oneOf", "allOf", "$ref", "enum"} & v.keys())


def _unstring(args, loose):
    """Re-parse JSON-in-a-string values of untyped properties so hosts expecting an object/array accept them."""
    try:
        d = json.loads(args)
    except ValueError:
        return args
    if not isinstance(d, dict):
        return args
    changed = False
    for k in loose:
        v = d.get(k)
        if isinstance(v, str) and v.lstrip()[:1] in ("{", "["):
            try:
                d[k], changed = json.loads(v), True
            except ValueError:
                pass
    return json.dumps(d) if changed else args


def _tools(tools, oauth=False):
    out, back = [], {}  # back: wire name -> (namespace, name, kind, untyped top-level props)

    def add(t, ns=None):
        flat = f"{ns}__{t['name']}" if ns else t["name"]
        w = _wire(flat, oauth)
        if t.get("type") == "custom":
            schema = {"type": "object", "properties": {"input": {"type": "string"}}, "required": ["input"]}
            back[w] = (ns, t["name"], "custom", frozenset())
        else:
            schema = _schema(t.get("parameters"))
            back[w] = (ns, t["name"], "function", _loose(schema))
        out.append({"name": w, "description": (t.get("description") or "")[:10000], "input_schema": schema})

    for t in tools or []:
        if t.get("type") == "namespace":
            for c in t.get("tools", []):
                add(c, t["name"])
        elif t.get("type") in ("function", "custom"):
            add(t)
    return out, back  # ponytail: web_search/hosted tools dropped, Claude has no Responses-hosted equivalent


def _parts(content):
    if isinstance(content, str):
        return [{"type": "text", "text": content}] if content else []
    out = []
    for p in content or []:
        t = p.get("type")
        if t in ("input_text", "output_text", "text") and p.get("text"):
            out.append({"type": "text", "text": p["text"]})
        elif t == "input_image" and p.get("image_url"):
            u = p["image_url"]
            if u.startswith("data:"):
                mt, data = u[5:].split(";base64,", 1)
                out.append({"type": "image", "source": {"type": "base64", "media_type": mt, "data": data}})
            else:
                out.append({"type": "image", "source": {"type": "url", "url": u}})
    return out


def _effort(j, model):
    return effort_fields(((j.get("reasoning") or {}).get("effort") or "medium"), model)


def effort_fields(e, model):
    """Thinking/effort fields of a Messages body for one level, per model family (empty when the model takes none)."""
    e = e.lower()
    if "haiku-4" in model or "-3-" in model:
        return {}
    if e == "none":
        if "sonnet-5-5" in model:  # API rejects "disabled" here; between_tools = no thinking before the answer
            return {"thinking": {"type": "between_tools"}}
        return {} if ("opus-5-5" in model or "fable" in model) else {"thinking": {"type": "disabled"}}
    if "4-5" in model:  # legacy manual-thinking family
        b = {"minimal": 2000, "low": 4000, "medium": 8000, "high": 16000}.get(e, 32000)
        return {"thinking": {"type": "enabled", "budget_tokens": b}}
    e = {"minimal": "low", "ultra": "max"}.get(e, e)
    if e == "xhigh" and "4-6" in model:
        e = "max"
    return {"thinking": {"type": "adaptive", "display": "summarized"}, "output_config": {"effort": e}}


def to_messages(j, up):
    model = j["model"]
    tools, back = _tools(j.get("tools"), up.oauth)
    rev = {(ns, n): w for w, (ns, n, *_) in back.items()}
    system = [{"type": "text", "text": CC_PREFIX}] if up.oauth else []
    if j.get("instructions"):
        system.append({"type": "text", "text": j["instructions"]})
    fmt = ((j.get("text") or {}).get("format") or {})
    if fmt.get("type") == "json_schema":
        system.append({"type": "text", "text": "Reply with only a JSON object matching this schema:\n"
                                                + json.dumps(fmt.get("schema"))})
    msgs, pending_thinking = [], []

    def push(role, blocks):
        if not blocks:
            return
        if msgs and msgs[-1]["role"] == role:
            cur = msgs[-1]["content"]
            if role == "assistant" and blocks[0]["type"] == "text":  # text must precede tool_use
                i = next((k for k, b in enumerate(cur) if b["type"] == "tool_use"), len(cur))
                cur[i:i] = blocks
            elif role == "user" and blocks[0]["type"] == "tool_result":  # tool_results go first
                i = next((k for k, b in enumerate(cur) if b["type"] != "tool_result"), len(cur))
                cur[i:i] = blocks
            else:
                cur.extend(blocks)
        else:
            msgs.append({"role": role, "content": list(blocks)})

    def assistant(blocks):
        nonlocal pending_thinking
        blocks, pending_thinking = pending_thinking + blocks, []
        push("assistant", blocks)

    items = j.get("input") or []
    if isinstance(items, str):  # Responses API also accepts a bare string
        items = [{"type": "message", "role": "user", "content": items}]
    for it in items:
        t = it.get("type", "message")
        if t == "message":
            role = it.get("role")
            if role in ("system", "developer"):
                system.extend(_parts(it.get("content")))
            elif role == "assistant":
                assistant(_parts(it.get("content")))
            else:
                push("user", _parts(it.get("content")))
        elif t == "reasoning":
            enc = it.get("encrypted_content") or ""
            if enc.startswith(TAG):
                pending_thinking += json.loads(base64.b64decode(enc[len(TAG):]))
        elif t in ("function_call", "custom_tool_call"):
            w = rev.get((it.get("namespace"), it["name"])) or _wire(
                f"{it['namespace']}__{it['name']}" if it.get("namespace") else it["name"], up.oauth)
            if t == "custom_tool_call":
                inp = {"input": it.get("input", "")}
            else:
                try:
                    inp = json.loads(it.get("arguments") or "{}")
                except ValueError:
                    inp = {"raw": it.get("arguments")}
            assistant([{"type": "tool_use", "id": it["call_id"], "name": w, "input": inp}])
        elif t in ("function_call_output", "custom_tool_call_output"):
            out = it.get("output")
            content = out if isinstance(out, str) else _parts(out)
            if not it.get("call_id"):  # Codex Desktop injects page snapshots with no call and no call_id
                text = content if isinstance(content, str) else "\n".join(b.get("text", "") for b in content or [] if isinstance(b, dict))
                push("user", [{"type": "text", "text": f"[{it.get('name') or 'tool'} output]\n{text}"}])
                continue
            push("user", [{"type": "tool_result", "tool_use_id": it["call_id"], "content": content or "(empty)"}])

    # every tool_use needs a tool_result right after it (interrupted turns leave orphans)
    fixed = []
    for k, m in enumerate(msgs):
        fixed.append(m)
        ids = [b["id"] for b in m["content"] if m["role"] == "assistant" and b["type"] == "tool_use"]
        if not ids:
            continue
        nxt = msgs[k + 1] if k + 1 < len(msgs) and msgs[k + 1]["role"] == "user" else None
        have = {b.get("tool_use_id") for b in (nxt or {}).get("content", [])}
        miss = [{"type": "tool_result", "tool_use_id": i, "content": "(no output: interrupted)"} for i in ids if i not in have]
        if miss and nxt:
            nxt["content"][0:0] = miss
        elif miss:
            fixed.append({"role": "user", "content": miss})
    msgs = fixed
    if not msgs or msgs[0]["role"] != "user":
        msgs.insert(0, {"role": "user", "content": [{"type": "text", "text": "(continue)"}]})

    # prompt caching: system, tools, last message
    if system:
        system[-1]["cache_control"] = {"type": "ephemeral"}
    if tools:
        tools[-1]["cache_control"] = {"type": "ephemeral"}
    msgs[-1]["content"][-1]["cache_control"] = {"type": "ephemeral"}
    if model not in up.limits:
        try:
            up.list_models()
        except Exception:
            pass
    body = {"model": model, "max_tokens": up.limits.get(model, (0, 32000))[1],
            "messages": msgs, "stream": True, **_effort(j, model)}
    if system:
        body["system"] = system
    if tools:
        body["tools"] = tools
        body["tool_choice"] = {"type": "auto", "disable_parallel_tool_use": not j.get("parallel_tool_calls", True)}
    return body, back


# ---------- response ----------

def _sse(wfile, ev):
    wfile.write(f"event: {ev['type']}\ndata: {json.dumps(ev)}\n\n".encode())
    wfile.flush()


def stream(j, handler, up):
    """Call Anthropic and write a Responses-API SSE stream to handler (BaseHTTPRequestHandler)."""
    try:
        body, back = to_messages(j, up)
    except Exception as e:  # surface translation bugs to Codex instead of an empty reply
        handler.send_response(400)
        handler.send_header("Content-Type", "application/json")
        handler.end_headers()
        handler.wfile.write(json.dumps({"error": {"message": f"[route_claude] {type(e).__name__}: {e}",
                                                  "type": "invalid_request_error"}}).encode())
        return
    try:
        r = pool.open(up.api + "/messages", json.dumps(body).encode(), up.headers())
    except urllib.error.HTTPError as e:
        msg = e.read().decode(errors="replace")
        handler.send_response(e.code)
        handler.send_header("Content-Type", "application/json")
        handler.end_headers()
        handler.wfile.write(json.dumps({"error": {"message": f"[anthropic {e.code}] {msg}", "type": "upstream_error"}}).encode())
        return
    handler.send_response(200)
    handler.send_header("Content-Type", "text/event-stream")
    handler.end_headers()
    w = handler.wfile
    rid = "resp_" + uuid.uuid4().hex
    resp = {"id": rid, "object": "response", "created_at": int(time.time()), "model": j["model"],
            "status": "in_progress", "output": []}
    _sse(w, {"type": "response.created", "response": resp})
    usage, blocks, out = {}, {}, []

    def done(item):
        out.append(item)
        _sse(w, {"type": "response.output_item.done", "output_index": len(out) - 1, "item": item})

    for raw in r:
        line = raw.decode(errors="replace").strip()
        if not line.startswith("data:"):
            continue
        ev = json.loads(line[5:])
        t = ev["type"]
        if t == "message_start":
            usage = ev["message"].get("usage", {})
        elif t == "content_block_start":
            b = dict(ev["content_block"])
            b["_json"] = ""
            blocks[ev["index"]] = b
            if b["type"] == "text":
                b["_id"] = "msg_" + uuid.uuid4().hex
                _sse(w, {"type": "response.output_item.added", "output_index": len(out), "item": {
                    "type": "message", "id": b["_id"], "role": "assistant", "status": "in_progress", "content": []}})
        elif t == "content_block_delta":
            b, d = blocks[ev["index"]], ev["delta"]
            if d["type"] == "text_delta":
                b["text"] = b.get("text", "") + d["text"]
                _sse(w, {"type": "response.output_text.delta", "item_id": b["_id"], "output_index": len(out),
                         "content_index": 0, "delta": d["text"]})
            elif d["type"] == "thinking_delta":
                b["thinking"] = b.get("thinking", "") + d["thinking"]
            elif d["type"] == "signature_delta":
                b["signature"] = b.get("signature", "") + d["signature"]
            elif d["type"] == "input_json_delta":
                b["_json"] += d["partial_json"]
        elif t == "content_block_stop":
            b = blocks.pop(ev["index"])
            if b["type"] in ("thinking", "redacted_thinking"):
                keep = {k: v for k, v in b.items() if not k.startswith("_")}
                summary = [{"type": "summary_text", "text": b["thinking"]}] if b.get("thinking") else []
                done({"type": "reasoning", "id": "rs_" + uuid.uuid4().hex, "summary": summary,
                      "encrypted_content": TAG + base64.b64encode(json.dumps([keep]).encode()).decode()})
            elif b["type"] == "text":
                done({"type": "message", "id": b["_id"], "role": "assistant", "status": "completed",
                      "content": [{"type": "output_text", "text": b.get("text", ""), "annotations": []}]})
            elif b["type"] == "tool_use":
                ns, name, kind, loose = back.get(b["name"], (None, b["name"].removeprefix("mcp__"), "function", frozenset()))
                args = _unstring(b["_json"] or "{}", loose)
                if kind == "custom":
                    item = {"type": "custom_tool_call", "id": "ctc_" + uuid.uuid4().hex, "call_id": b["id"],
                            "name": name, "input": json.loads(args).get("input", ""), "status": "completed"}
                else:
                    item = {"type": "function_call", "id": "fc_" + uuid.uuid4().hex, "call_id": b["id"],
                            "name": name, "arguments": args, "status": "completed"}
                if ns:
                    item["namespace"] = ns
                done(item)
        elif t == "message_delta":
            usage.update(ev.get("usage", {}))
        elif t == "error":
            resp.update(status="failed", error={"code": ev["error"].get("type"), "message": ev["error"].get("message")})
            _sse(w, {"type": "response.failed", "response": resp})
            return
    cached = usage.get("cache_read_input_tokens", 0) or 0
    inp = (usage.get("input_tokens", 0) or 0) + cached + (usage.get("cache_creation_input_tokens", 0) or 0)
    resp.update(status="completed", output=out, usage={
        "input_tokens": inp, "input_tokens_details": {"cached_tokens": cached},
        "output_tokens": usage.get("output_tokens", 0), "output_tokens_details": {"reasoning_tokens": 0},
        "total_tokens": inp + (usage.get("output_tokens", 0) or 0)})
    _sse(w, {"type": "response.completed", "response": resp})


if __name__ == "__main__":  # self-check for schema flattening
    raise SystemExit("run the tests: python -m pytest")
