#!/usr/bin/env python3
"""chat/completions <-> Responses bridge for Responses-only upstreams (openai-codex/, zed/) in router-mux.

serve(j, handler, upstream) converts a chat request to a Responses request, calls
upstream(responses_request, proxy_handler) and turns the Responses SSE / JSON back into chat/completions
chunks (stream) or one chat.completion object (non-stream). Reasoning summaries are returned as `reasoning_content` (DeepSeek/OpenRouter style) in deltas and messages.
`python3 chat_bridge.py` runs an offline self-check.
"""
import json, sys, time, uuid

_GEMINI_TYPES = {1: "string", 2: "number", 3: "integer", 4: "boolean", 5: "array", 6: "object"}


def fix_tool_schemas(j):
    """Antigravity sometimes sends Gemini type enums in tool schemas ("type": 3 or "INTEGER"); OpenAI-style upstreams reject
    them (Invalid schema for function 'read_file': 3 is not valid under any of the schemas listed in the 'anyOf' keyword),
    and 9Router returns that as a 200 SSE error. Normalise to JSON-Schema type names in place. Returns the fix count."""
    n = 0

    def walk(o):
        nonlocal n
        if isinstance(o, dict):
            t = o.get("type")
            if isinstance(t, bool):
                pass
            elif isinstance(t, int) and t in _GEMINI_TYPES:
                o["type"] = _GEMINI_TYPES[t]; n += 1
            elif isinstance(t, str) and t != t.lower():
                o["type"] = t.lower(); n += 1
            for v in o.values():
                walk(v)
        elif isinstance(o, list):
            for v in o:
                walk(v)

    if isinstance(j, dict):
        walk(j.get("tools"))
    if n:
        print(f"[mux] normalised {n} Gemini type enum(s) in tool schemas", file=sys.stderr, flush=True)
    return n


EMPTY_REPLY = "Done."  # sent when a turn ends with no text and no tool call, see router-mux _relay_sse


def _parts(content, assistant=False):
    if isinstance(content, str):
        return [{"type": "output_text" if assistant else "input_text", "text": content}]
    out = []
    for p in content or []:
        if not isinstance(p, dict):
            continue
        if p.get("type") in ("text", "input_text", "output_text"):
            out.append({"type": "output_text" if assistant else "input_text", "text": p.get("text", "")})
        elif p.get("type") == "image_url" and not assistant:
            url = p["image_url"]["url"] if isinstance(p.get("image_url"), dict) else p.get("image_url")
            out.append({"type": "input_image", "image_url": url})
    return out


def _text(content):
    if isinstance(content, str):
        return content
    return "\n".join(p.get("text", "") for p in content or [] if isinstance(p, dict))


def to_responses(j, default_effort=None):
    instructions, items = [], []
    for m in j.get("messages", []):
        role, content = m.get("role"), m.get("content")
        if role in ("system", "developer"):
            instructions.append(_text(content))
        elif role == "user":
            items.append({"type": "message", "role": "user", "content": _parts(content)})
        elif role == "assistant":
            if content:
                items.append({"type": "message", "role": "assistant", "content": _parts(content, True)})
            for tc in m.get("tool_calls") or []:
                f = tc.get("function", {})
                items.append({"type": "function_call", "call_id": tc.get("id"), "name": f.get("name"),
                              "arguments": f.get("arguments") or "{}"})
        elif role == "tool":
            items.append({"type": "function_call_output", "call_id": m.get("tool_call_id"), "output": _text(content)})
    r = {"model": j["model"], "input": items, "stream": True, "store": False}  # always stream upstream; serve() folds it for non-stream clients
    if instructions:
        r["instructions"] = "\n\n".join(instructions)
    tools = [{"type": "function", "name": t["function"]["name"], "description": t["function"].get("description", ""),
              "parameters": t["function"].get("parameters") or {"type": "object", "properties": {}}}
             for t in j.get("tools") or [] if t.get("type") == "function"]
    if tools:
        r["tools"] = tools
        tc = j.get("tool_choice")
        if isinstance(tc, dict) and tc.get("function"):
            r["tool_choice"] = {"type": "function", "name": tc["function"]["name"]}
        elif tc:
            r["tool_choice"] = tc
        if "parallel_tool_calls" in j:
            r["parallel_tool_calls"] = j["parallel_tool_calls"]
    r["reasoning"] = {"summary": "auto"}
    if j.get("reasoning_effort") or default_effort:  # zed/ rejects a reasoning object without effort
        r["reasoning"]["effort"] = j.get("reasoning_effort") or default_effort
    if j.get("service_tier"):
        r["service_tier"] = j["service_tier"]
    cap = j.get("max_completion_tokens") or j.get("max_tokens")
    if cap:
        r["max_output_tokens"] = cap
    return r


def _usage(resp):
    u = (resp or {}).get("usage") or {}
    return {"prompt_tokens": u.get("input_tokens", 0), "completion_tokens": u.get("output_tokens", 0),
            "total_tokens": u.get("total_tokens", u.get("input_tokens", 0) + u.get("output_tokens", 0))}


def to_chat(resp, model):
    text, calls, thought = "", [], ""
    for o in resp.get("output", []):
        if o.get("type") == "reasoning":
            thought += "\n\n".join(x.get("text", "") for x in o.get("summary") or [] if isinstance(x, dict))
        elif o.get("type") == "message":
            text += "".join(c.get("text", "") for c in o.get("content", []) if isinstance(c, dict))
        elif o.get("type") == "function_call":
            calls.append({"id": o.get("call_id"), "type": "function",
                          "function": {"name": o.get("name"), "arguments": o.get("arguments", "")}})
    msg = {"role": "assistant", "content": text or None}
    if calls:
        msg["tool_calls"] = calls
    if thought:
        msg["reasoning_content"] = thought
    return {"id": "chatcmpl-" + uuid.uuid4().hex[:24], "object": "chat.completion", "created": int(time.time()),
            "model": model, "choices": [{"index": 0, "message": msg, "finish_reason": "tool_calls" if calls else "stop"}],
            "usage": _usage(resp)}


class ChatSSE:
    """File-like sink: receives Responses SSE bytes, writes chat/completions SSE to `out`."""

    def __init__(self, out, model):
        self.out, self.model, self.buf = out, model, b""
        self.id, self.created, self.calls, self.cur = "chatcmpl-" + uuid.uuid4().hex[:24], int(time.time()), 0, {}
        self.done = False
        self.seen = False
        self.thought_parts = 0

    def _send(self, delta, finish=None, usage=None):
        self.seen = self.seen or bool(delta.get("content") or delta.get("tool_calls"))
        c = {"id": self.id, "object": "chat.completion.chunk", "created": self.created, "model": self.model,
             "choices": [{"index": 0, "delta": delta, "finish_reason": finish}]}
        if usage:
            c["usage"] = usage
        self.out.write(f"data: {json.dumps(c)}\n\n".encode()); self.out.flush()

    def write(self, b):
        self.buf += b
        while b"\n\n" in self.buf:
            block, self.buf = self.buf.split(b"\n\n", 1)
            for line in block.decode("utf-8", "replace").splitlines():
                if line.startswith("data:") and line[5:].strip() not in ("", "[DONE]"):
                    try:
                        self._event(json.loads(line[5:]))
                    except ValueError:
                        pass

    def flush(self):
        pass

    def _event(self, ev):
        t = ev.get("type")
        if t == "response.output_item.added" and ev["item"].get("type") == "function_call":
            idx = self.calls; self.calls += 1
            self.cur[ev["item"].get("id") or ev.get("output_index")] = idx
            self._send({"role": "assistant", "tool_calls": [{"index": idx, "id": ev["item"].get("call_id"), "type": "function",
                        "function": {"name": ev["item"].get("name"), "arguments": ""}}]})
        elif t == "response.output_item.done" and ev["item"].get("type") == "function_call" \
                and (ev["item"].get("id") or ev.get("output_index")) not in self.cur:
            # upstreams that send a tool call only once, complete (claude/)
            idx = self.calls; self.calls += 1
            self._send({"role": "assistant", "tool_calls": [{"index": idx, "id": ev["item"].get("call_id"), "type": "function",
                        "function": {"name": ev["item"].get("name"), "arguments": ev["item"].get("arguments") or "{}"}}]})
        elif t == "response.output_item.done" and ev["item"].get("type") == "reasoning" and not self.thought_parts:
            # upstreams that send the summary only once, at block end (claude/)
            text = "\n\n".join(x.get("text", "") for x in ev["item"].get("summary") or [] if isinstance(x, dict))
            if text:
                self._send({"reasoning_content": text})
        elif t == "response.output_text.delta":
            self._send({"content": ev.get("delta", "")})
        elif t == "response.reasoning_summary_text.delta":
            self._send({"reasoning_content": ev.get("delta", "")})
        elif t == "response.reasoning_summary_part.added" and self.thought_parts:
            self._send({"reasoning_content": "\n\n"})
            self.thought_parts += 1
        elif t == "response.reasoning_summary_part.added":
            self.thought_parts += 1
        elif t == "response.function_call_arguments.delta":
            idx = self.cur.get(ev.get("item_id"), self.calls - 1)
            self._send({"tool_calls": [{"index": idx, "function": {"arguments": ev.get("delta", "")}}]})
        elif t == "response.completed" and not self.done:
            self.done = True
            if not self.seen:  # Antigravity treats an empty stream as a 502 and kills the subagent
                self._send({"content": EMPTY_REPLY})
            self._send({}, "tool_calls" if self.calls else "stop", _usage(ev.get("response")))
            self.out.write(b"data: [DONE]\n\n"); self.out.flush()
        elif t in ("response.failed", "response.incomplete") and not self.done:
            self.done = True
            msg = ((ev.get("response") or {}).get("error") or {}).get("message") or t
            print(f"[mux] upstream stream {t}: {str(msg)[:400]}", file=sys.stderr, flush=True)
            self.out.write(f"data: {json.dumps({'error': {'message': msg, 'type': 'upstream_error'}})}\n\ndata: [DONE]\n\n".encode())
            self.out.flush()


class _Proxy:
    """Handler stand-in handed to the upstream: captures status for non-stream, translates SSE for stream."""

    def __init__(self, real, model, stream):
        self.real, self.model, self.want_stream, self.code, self.chunks, self.sse = real, model, stream, 200, [], None
        self.wfile = self

    def send_response(self, c):
        self.code = c
        if self.want_stream and c == 200:
            self.real.send_response(200)

    def send_header(self, k, v):
        if self.want_stream and self.code == 200:
            if k.lower() == "content-type":
                self.real.send_header("Content-Type", "text/event-stream")

    def end_headers(self):
        if self.want_stream and self.code == 200:
            self.real.end_headers(); self.sse = ChatSSE(self.real.wfile, self.model)
        else:
            self.sse = None

    def write(self, b):
        if self.sse:
            self.sse.write(b)
        else:
            self.chunks.append(b)

    def flush(self):
        pass


def _final(body):
    """Final response object from an SSE body (or plain JSON); (None, message) on failure."""
    if body.lstrip().startswith(b"{"):
        return json.loads(body), None
    final, err = None, None
    for line in body.decode("utf-8", "replace").splitlines():
        if not line.startswith("data:") or line[5:].strip() in ("", "[DONE]"):
            continue
        try:
            ev = json.loads(line[5:])
        except ValueError:
            continue
        if ev.get("type") == "response.completed":
            final = ev.get("response")
        elif ev.get("type") in ("response.failed", "response.incomplete"):
            err = ((ev.get("response") or {}).get("error") or {}).get("message") or ev["type"]
    return (final, None) if final else (None, err or "stream ended without response.completed")


def serve(j, handler, upstream, default_effort=None):
    model = j.get("model", "")
    req = to_responses(j, default_effort)
    proxy = _Proxy(handler, model, bool(j.get("stream")))
    upstream(req, proxy)
    if proxy.sse:
        return
    body = b"".join(proxy.chunks)
    if proxy.code != 200:
        handler.send_response(proxy.code); handler.send_header("Content-Type", "application/json"); handler.end_headers()
        return handler.wfile.write(body)
    try:
        final, err = _final(body)
    except ValueError:
        final, err = None, "bad upstream body"
    if final is None:
        print(f"[mux] chat_bridge 502: {str(err)[:400]}", file=sys.stderr, flush=True)
        handler.send_response(502); handler.send_header("Content-Type", "application/json"); handler.end_headers()
        return handler.wfile.write(json.dumps({"error": {"message": f"[chat_bridge] {err}", "type": "upstream_error"}}).encode())
    out = json.dumps(to_chat(final, model)).encode()
    handler.send_response(200); handler.send_header("Content-Type", "application/json"); handler.end_headers()
    handler.wfile.write(out)
