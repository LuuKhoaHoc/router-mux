#!/usr/bin/env python3
"""Golden vectors for claudemsg (Responses <-> Messages), chatbridge and fix_tool_schemas, produced by the Python reference.
Run: python3 internal/golden/gen_claude.py > internal/golden/claude.json"""
import base64, copy, io, itertools, json, os, re, sys
sys.path.insert(0, os.environ["ROUTER_MUX_PY"])  # checkout of tag python-v0.1.1
from router_mux import chat_bridge, claude_messages as cm  # noqa

out = {}
LIM = {"claude-sonnet-5-5": (200000, 64000), "claude-haiku-5-5": (200000, 32000), "claude-opus-4-5": (200000, 8192)}


def up(oauth):
    u = cm.Upstream("https://x.test", lambda: {}, oauth=oauth)
    u.limits = dict(LIM)
    return u


# ---- effort_fields
levels = ["none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra", "HIGH", "bogus"]
models = ["claude-sonnet-5-5", "claude-opus-5-5", "claude-fable-1", "claude-haiku-4-5", "claude-sonnet-4-5", "claude-opus-4-6", "claude-sonnet-3-7", "claude-opus-5", "claude-3-haiku"]
out["effort_fields"] = [{"level": l, "model": m, "out": cm.effort_fields(l, m)} for l in levels for m in models]

# ---- wire
names = ["shell", "mcp__x__y", "a" * 64, "a" * 65, "b" * 80, "mcp__" + "c" * 70, "é" * 70, ""]
out["wire"] = [{"name": n, "oauth": o, "out": cm._wire(n, o)} for n in names for o in (True, False)]

# ---- schema
SC = [None, {}, {"type": "object", "properties": {"a": {"type": "string"}}},
      {"oneOf": [{"properties": {"a": {"type": "string"}}, "required": ["a"]}, {"properties": {"b": {"type": "integer"}}, "required": ["b", "c"]}]},
      {"anyOf": [{"properties": {"x": {"type": "string"}}}], "description": "base", "required": ["x"]},
      {"allOf": [{"required": ["q"]}, "junk", {"properties": {"z": {}}}], "properties": {"keep": {"type": "string"}}, "description": " d "},
      {"type": "array", "oneOf": []}, {"oneOf": [{"properties": {"a": 1}}], "properties": {"a": {"type": "string"}, "b": {}}}]
out["schema"] = [{"in": s, "out": cm._schema(s)} for s in SC]
out["loose"] = [{"in": cm._schema(s), "out": sorted(cm._loose(cm._schema(s)))} for s in SC]
cm_args = [('{"a": "{\\"x\\": 1}", "b": 2}', ["a"]), ('{"a": " [1,2]"}', ["a"]), ('{"a": "{bad"}', ["a"]), ('not json', ["a"]), ('[1]', ["a"]), ('{"a": "plain"}', ["a"]),
           ('{"a": "{\\"é\\": 1}", "k": 1.5}', ["a"]), ('{"a": "{}", "b": "[]"}', ["a", "b"]), ('{"a":"{\\"n\\":[1,2,{\\"m\\":null}]}"}', ["a"]), ("{}", [])]
out["unstring"] = [{"args": a, "loose": l, "out": cm._unstring(a, frozenset(l))} for a, l in cm_args]

# ---- tools
TOOLS = [
    [], None,
    [{"type": "function", "name": "shell", "description": "run", "parameters": {"type": "object", "properties": {"cmd": {"type": "string"}}}}],
    [{"type": "function", "name": "t1", "parameters": None}, {"type": "custom", "name": "apply_patch", "description": "d" * 10050}, {"type": "web_search"}],
    [{"type": "namespace", "name": "ns", "tools": [{"type": "function", "name": "f", "parameters": {"oneOf": [{"properties": {"a": {}}}]}}, {"type": "custom", "name": "c"}]}],
]
rows = []
for t in TOOLS:
    for o in (True, False):
        tools, back = cm._tools(copy.deepcopy(t), o)
        rows.append({"tools": t, "oauth": o, "out": tools, "back": {k: [v[0], v[1], v[2], sorted(v[3])] for k, v in back.items()}})
out["tools"] = rows

# ---- to_messages
img = "data:image/png;base64,AAAA"
FN_TOOLS = [{"type": "function", "name": "shell", "description": "run", "parameters": {"type": "object", "properties": {"cmd": {"type": "string"}, "args": {}}}},
            {"type": "custom", "name": "apply_patch"},
            {"type": "namespace", "name": "mcp", "tools": [{"type": "function", "name": "read", "parameters": {"type": "object", "properties": {"p": {"type": "string"}}}}]}]
M = lambda role, c: {"type": "message", "role": role, "content": c}
enc = cm.TAG + base64.b64encode(json.dumps([{"type": "thinking", "thinking": "hmm é", "signature": "sig"}]).encode()).decode()
CASES = [
    {"model": "claude-sonnet-5-5", "input": "hello"},
    {"model": "claude-sonnet-5-5", "input": ""},
    {"model": "claude-sonnet-5-5", "input": []},
    {"model": "claude-sonnet-5-5", "instructions": "be brief", "input": [M("user", "hi"), M("assistant", "yo"), M("user", [{"type": "input_text", "text": "again"}, {"type": "input_image", "image_url": img}, {"type": "input_image", "image_url": "https://i/x.png"}])]},
    {"model": "claude-sonnet-5-5", "input": [M("developer", "rules"), M("system", [{"type": "input_text", "text": "sys2"}]), M("user", "q")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("user", "run it"), {"type": "function_call", "call_id": "c1", "name": "shell", "arguments": "{\"cmd\":\"ls\"}"}, {"type": "function_call_output", "call_id": "c1", "output": "a b"}, M("assistant", "done")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("user", "go"), {"type": "function_call", "call_id": "c1", "name": "shell", "arguments": "{bad"}, {"type": "function_call", "call_id": "c2", "name": "read", "namespace": "mcp", "arguments": ""}, {"type": "custom_tool_call", "call_id": "c3", "name": "apply_patch", "input": "*** patch"}]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("user", "go"), {"type": "function_call", "call_id": "c1", "name": "shell", "arguments": "{}"}, {"type": "function_call_output", "call_id": "c1", "output": [{"type": "input_text", "text": "t"}, {"type": "input_image", "image_url": img}]}, {"type": "custom_tool_call_output", "call_id": "c3", "output": ""}]},
    {"model": "claude-sonnet-5-5", "input": [M("user", "a"), {"type": "function_call_output", "name": "browser", "output": "snap"}, {"type": "function_call_output", "output": [{"type": "input_text", "text": "x"}, {"type": "input_text", "text": "y"}]}]},
    {"model": "claude-sonnet-5-5", "input": [{"type": "reasoning", "encrypted_content": enc, "summary": []}, M("assistant", "text"), M("user", "next")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [{"type": "reasoning", "encrypted_content": enc}, {"type": "function_call", "call_id": "z", "name": "shell", "arguments": "{}"}, M("assistant", "late text"), M("user", "u")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("user", "a"), {"type": "function_call", "call_id": "o1", "name": "shell", "arguments": "{}"}, {"type": "function_call", "call_id": "o2", "name": "shell", "arguments": "{}"}, M("user", "interrupted, new msg")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("user", "a"), {"type": "function_call", "call_id": "o1", "name": "shell", "arguments": "{}"}]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("assistant", "start"), M("user", "x")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "parallel_tool_calls": False, "input": [M("user", "a")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "parallel_tool_calls": None, "input": [M("user", "a")]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "parallel_tool_calls": True, "input": [M("user", "a")]},
    {"model": "claude-sonnet-5-5", "text": {"format": {"type": "json_schema", "schema": {"type": "object", "properties": {"é": {"type": "string"}}}}}, "input": "j"},
    {"model": "claude-sonnet-5-5", "reasoning": {"effort": "high"}, "input": "r"},
    {"model": "claude-sonnet-5-5", "reasoning": {"effort": "none"}, "input": "r"},
    {"model": "claude-opus-4-5", "reasoning": {"effort": "low"}, "input": "r"},
    {"model": "claude-haiku-5-5", "reasoning": {"effort": "xhigh"}, "input": "r"},
    {"model": "claude-unknown", "input": "r"},
    {"model": "claude-sonnet-5-5", "input": [M("user", [{"type": "input_text", "text": ""}, {"type": "input_file", "file_id": "f"}])]},
    {"model": "claude-sonnet-5-5", "input": [M("user", "a"), M("user", "b"), M("assistant", "c"), M("assistant", "d"), M("user", [{"type": "input_text", "text": "e"}])]},
    {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": [M("user", "a"), {"type": "function_call", "call_id": "k", "name": "shell", "arguments": "{}"}, {"type": "function_call_output", "call_id": "k", "output": "r"}, M("user", "follow"), {"type": "function_call_output", "call_id": "k2", "output": "late"}]},
]
rows = []
for c in CASES:
    for o in (True, False):
        try:
            body, back = cm.to_messages(copy.deepcopy(c), up(o))
            rows.append({"in": c, "oauth": o, "out": body, "back": {k: [v[0], v[1], v[2], sorted(v[3])] for k, v in back.items()}})
        except Exception as e:  # noqa
            rows.append({"in": c, "oauth": o, "error": type(e).__name__})
out["to_messages"] = rows


# ---- stream (Anthropic SSE -> Responses SSE), ids and clock normalised
class Body:
    def __init__(self, lines): self.lines, self.status, self.headers = lines, 200, {}
    def __iter__(self): return iter(self.lines)
    def read(self): return b"".join(self.lines)
    def close(self): pass


class H:
    def __init__(self): self.code, self.buf, self.hdr = None, io.BytesIO(), {}; self.wfile = self
    def send_response(self, c): self.code = c
    def send_header(self, k, v): self.hdr[k] = v
    def end_headers(self): pass
    def write(self, b): self.buf.write(b)
    def flush(self): pass


def norm(b):
    s = b.decode()
    seen = {}
    def r(m):
        seen.setdefault(m.group(0), f"{m.group(1)}<{len(seen)}>")
        return seen[m.group(0)]
    s = re.sub(r"\b(resp_|msg_|rs_|fc_|ctc_)[0-9a-f]{32}\b", r, s)
    return re.sub(r'"created_at": \d+', '"created_at": 0', s)


def ev(t, **k): return {"type": t, **k}
def sse_lines(evs): return [(f"event: {e['type']}\n").encode() if False else b"" for e in evs] and [l for e in evs for l in (f"event: {e['type']}\n".encode(), f"data: {json.dumps(e)}\n".encode(), b"\n")]


def start(usage=None): return ev("message_start", message={"id": "m", "usage": usage or {"input_tokens": 10, "cache_read_input_tokens": 3, "cache_creation_input_tokens": 2, "output_tokens": 1}})
STREAMS = {
    "text": [start(), ev("content_block_start", index=0, content_block={"type": "text", "text": ""}), ev("content_block_delta", index=0, delta={"type": "text_delta", "text": "Hel"}),
             ev("content_block_delta", index=0, delta={"type": "text_delta", "text": "lo é"}), ev("content_block_stop", index=0), ev("message_delta", delta={"stop_reason": "end_turn"}, usage={"output_tokens": 7}), ev("message_stop")],
    "thinking_tool": [start(), ev("content_block_start", index=0, content_block={"type": "thinking", "thinking": ""}), ev("content_block_delta", index=0, delta={"type": "thinking_delta", "thinking": "plan "}),
                      ev("content_block_delta", index=0, delta={"type": "thinking_delta", "thinking": "it"}), ev("content_block_delta", index=0, delta={"type": "signature_delta", "signature": "AB"}),
                      ev("content_block_delta", index=0, delta={"type": "signature_delta", "signature": "CD"}), ev("content_block_stop", index=0),
                      ev("content_block_start", index=1, content_block={"type": "tool_use", "id": "toolu_1", "name": "mcp__shell", "input": {}}),
                      ev("content_block_delta", index=1, delta={"type": "input_json_delta", "partial_json": "{\"cmd\":"}), ev("content_block_delta", index=1, delta={"type": "input_json_delta", "partial_json": "\"ls\"}"}),
                      ev("content_block_stop", index=1),
                      ev("content_block_start", index=2, content_block={"type": "tool_use", "id": "toolu_2", "name": "mcp__apply_patch", "input": {}}),
                      ev("content_block_delta", index=2, delta={"type": "input_json_delta", "partial_json": "{\"input\":\"*** p\"}"}), ev("content_block_stop", index=2),
                      ev("content_block_start", index=3, content_block={"type": "tool_use", "id": "toolu_3", "name": "mcp__mcp__read", "input": {}}), ev("content_block_stop", index=3),
                      ev("content_block_start", index=4, content_block={"type": "tool_use", "id": "toolu_4", "name": "mystery", "input": {}}), ev("content_block_delta", index=4, delta={"type": "input_json_delta", "partial_json": "{}"}), ev("content_block_stop", index=4),
                      ev("message_delta", delta={"stop_reason": "tool_use"}, usage={"output_tokens": 30}), ev("message_stop")],
    "redacted": [start(), ev("content_block_start", index=0, content_block={"type": "redacted_thinking", "data": "xyz"}), ev("content_block_stop", index=0),
                 ev("content_block_start", index=1, content_block={"type": "text", "text": ""}), ev("content_block_stop", index=1), ev("message_stop")],
    "error": [start(), ev("content_block_start", index=0, content_block={"type": "text", "text": ""}), ev("error", error={"type": "overloaded_error", "message": "Overloaded"})],
    "empty": [],
    "no_usage": [ev("content_block_start", index=0, content_block={"type": "text", "text": ""}), ev("content_block_delta", index=0, delta={"type": "text_delta", "text": "x"}), ev("content_block_stop", index=0)],
}
IN = {"model": "claude-sonnet-5-5", "tools": FN_TOOLS, "input": "hi"}
rows = []
for name, evs in STREAMS.items():
    for o in (True, False):
        raw = []
        for e in evs:
            raw += [f"event: {e['type']}\n".encode(), f"data: {json.dumps(e)}\n".encode(), b"\n"]
        orig = cm.pool.open
        cm.pool.open = lambda url, data=None, headers=None, **k: Body(raw)
        h = H()
        try:
            cm.stream(copy.deepcopy(IN), h, up(o))
        finally:
            cm.pool.open = orig
        rows.append({"name": name, "oauth": o, "in": IN, "upstream": b"".join(raw).decode(), "code": h.code, "out": norm(h.buf.getvalue())})
# upstream HTTP error
import urllib.error
def boom(url, data=None, headers=None, **k):
    raise urllib.error.HTTPError(url, 429, "x", {}, io.BytesIO(b'{"type":"error","error":{"message":"slow down \xc3\xa9"}}'))
orig = cm.pool.open; cm.pool.open = boom
h = H(); cm.stream(copy.deepcopy(IN), h, up(False)); cm.pool.open = orig
rows.append({"name": "http429", "oauth": False, "in": IN, "upstream": "", "http_status": 429, "code": h.code, "out": norm(h.buf.getvalue())})
out["stream"] = rows

# ---- chat bridge pure functions
U = lambda c: {"role": "user", "content": c}
CHAT = [
    {"model": "m", "messages": [U("hi")]},
    {"model": "m", "stream": True, "messages": [{"role": "system", "content": "s"}, U("hi"), {"role": "assistant", "content": "yo"}, U([{"type": "text", "text": "a"}, {"type": "image_url", "image_url": {"url": "data:image/png;base64,AA"}}])]},
    {"model": "m", "messages": [U("x"), {"role": "assistant", "content": None, "tool_calls": [{"id": "c1", "type": "function", "function": {"name": "f", "arguments": "{\"a\":1}"}}]}, {"role": "tool", "tool_call_id": "c1", "content": "res"}]},
    {"model": "m", "tools": [{"type": "function", "function": {"name": "f", "description": "d", "parameters": {"type": "object", "properties": {"a": {"type": "string"}}}}}], "tool_choice": "auto", "messages": [U("x")]},
    {"model": "m", "tools": [{"type": "function", "function": {"name": "f"}}], "tool_choice": {"type": "function", "function": {"name": "f"}}, "parallel_tool_calls": False, "messages": [U("x")]},
    {"model": "m", "max_tokens": 50, "temperature": 0.5, "top_p": 0.9, "stop": ["x"], "response_format": {"type": "json_object"}, "messages": [U("x")]},
    {"model": "m", "max_completion_tokens": 60, "response_format": {"type": "json_schema", "json_schema": {"name": "n", "schema": {"type": "object"}, "strict": True}}, "messages": [U("x")]},
    {"model": "m", "reasoning_effort": "high", "messages": [U("x")]}, {"model": "m", "reasoning": {"effort": "low"}, "messages": [U("x")]},
    {"model": "m", "stream_options": {"include_usage": True}, "stream": True, "user": "u1", "messages": [{"role": "developer", "content": "dev"}, U("x")]},
    {"model": "m", "messages": [{"role": "tool", "tool_call_id": "t", "content": [{"type": "text", "text": "part"}]}, {"role": "assistant", "content": [{"type": "text", "text": "ans"}]}]},
    {"model": "m", "messages": []}, {"model": "m"},
]
rows = []
for c in CHAT:
    for de in (None, "medium"):
        try: rows.append({"in": c, "default_effort": de, "out": chat_bridge.to_responses(copy.deepcopy(c), de)})
        except Exception as e: rows.append({"in": c, "default_effort": de, "error": type(e).__name__})
out["to_responses"] = rows
RESP = [
    {"id": "resp_1", "created_at": 5, "output": [{"type": "message", "content": [{"type": "output_text", "text": "hello"}]}], "usage": {"input_tokens": 3, "output_tokens": 4, "total_tokens": 7, "input_tokens_details": {"cached_tokens": 1}}},
    {"id": "resp_2", "output": [{"type": "function_call", "call_id": "c", "name": "f", "arguments": "{}"}, {"type": "reasoning", "summary": []}]},
    {"id": "resp_3", "output": [{"type": "message", "content": [{"type": "output_text", "text": "a"}, {"type": "output_text", "text": "b"}]}, {"type": "function_call", "call_id": "c", "name": "f", "arguments": "{\"x\":1}"}], "usage": {}},
    {"output": []}, {"id": "r", "output": [{"type": "message", "content": [{"type": "refusal", "refusal": "no"}]}]},
]
out["to_chat"] = []
for r in RESP:
    try:
        t = chat_bridge.to_chat(copy.deepcopy(r), "mm"); t = json.loads(re.sub(r'"created": \d+', '"created": 0', json.dumps(t)))
        t = json.loads(re.sub(r'chatcmpl-[0-9a-f]{32}', 'chatcmpl-X', json.dumps(t)))
        out["to_chat"].append({"in": r, "out": t})
    except Exception as e:
        out["to_chat"].append({"in": r, "error": type(e).__name__})
GEM = [{"tools": [{"type": "function", "function": {"name": "f", "parameters": {"type": "object", "properties": {"t": {"type": "Type.STRING"}, "u": {"type": "OBJECT", "properties": {"v": {"type": "ARRAY", "items": {"type": "INTEGER"}}}}}}}}]},
       {"tools": [{"type": "function", "name": "f", "parameters": {"type": "object", "properties": {"x": {"type": "string"}}}}]}, {"tools": []}, {}, {"tools": "bad"}]
out["fix_tool_schemas"] = []
for g in GEM:
    c = copy.deepcopy(g)
    try: n = chat_bridge.fix_tool_schemas(c); out["fix_tool_schemas"].append({"in": g, "n": n, "out": c})
    except Exception as e: out["fix_tool_schemas"].append({"in": g, "error": type(e).__name__})

# ---- ChatSSE: Responses SSE -> chat/completions SSE
RS = lambda *evs: "".join(f"event: {e['type']}\ndata: {json.dumps(e)}\n\n" for e in evs)
FC = {"type": "function_call", "id": "fc_1", "call_id": "call_1", "name": "shell", "arguments": ""}
CHAT_STREAMS = {
    "text": RS({"type": "response.created", "response": {}}, {"type": "response.output_text.delta", "delta": "Hel"}, {"type": "response.output_text.delta", "delta": "lo é"}, {"type": "response.completed", "response": {"usage": {"input_tokens": 5, "output_tokens": 2}}}),
    "empty": RS({"type": "response.completed", "response": {}}),
    "empty_text": RS({"type": "response.output_text.delta", "delta": ""}, {"type": "response.completed", "response": {"usage": {"input_tokens": 1, "output_tokens": 1, "total_tokens": 9}}}),
    "tool_openai": RS({"type": "response.output_item.added", "output_index": 0, "item": FC}, {"type": "response.function_call_arguments.delta", "item_id": "fc_1", "delta": "{\"c"}, {"type": "response.function_call_arguments.delta", "item_id": "fc_1", "delta": "md\":1}"},
                      {"type": "response.output_item.done", "output_index": 0, "item": {**FC, "arguments": "{\"cmd\":1}"}}, {"type": "response.completed", "response": {}}),
    "tool_once": RS({"type": "response.output_item.done", "output_index": 0, "item": {**FC, "arguments": "{\"a\":1}"}}, {"type": "response.output_item.done", "output_index": 1, "item": {**FC, "id": "", "call_id": "c2", "arguments": ""}}, {"type": "response.completed", "response": {}}),
    "tool_noid": RS({"type": "response.output_item.added", "output_index": 3, "item": {"type": "function_call", "call_id": "z", "name": "n"}}, {"type": "response.function_call_arguments.delta", "delta": "{}"}, {"type": "response.function_call_arguments.delta", "item_id": "unknown", "delta": "x"}, {"type": "response.completed"}),
    "reasoning_stream": RS({"type": "response.reasoning_summary_part.added"}, {"type": "response.reasoning_summary_text.delta", "delta": "think1"}, {"type": "response.reasoning_summary_part.added"}, {"type": "response.reasoning_summary_text.delta", "delta": "think2"},
                           {"type": "response.output_item.done", "item": {"type": "reasoning", "summary": [{"type": "summary_text", "text": "ignored"}]}}, {"type": "response.output_text.delta", "delta": "ans"}, {"type": "response.completed", "response": {}}),
    "reasoning_once": RS({"type": "response.output_item.done", "item": {"type": "reasoning", "summary": [{"type": "summary_text", "text": "a"}, {"type": "summary_text", "text": "b"}, "junk"]}}, {"type": "response.output_item.done", "item": {"type": "reasoning", "summary": []}}, {"type": "response.completed", "response": {}}),
    "failed": RS({"type": "response.output_text.delta", "delta": "x"}, {"type": "response.failed", "response": {"error": {"message": "boom é"}}}, {"type": "response.completed", "response": {}}),
    "incomplete": RS({"type": "response.incomplete", "response": {}}),
    "failed_nomsg": RS({"type": "response.failed", "response": {"error": {}}}),
    "double_done": RS({"type": "response.completed", "response": {}}, {"type": "response.completed", "response": {}}, {"type": "response.output_text.delta", "delta": "late"}),
    "garbage": "data: not json\n\ndata: [DONE]\n\n: comment\n\nevent: x\n\n" + RS({"type": "response.output_text.delta", "delta": None}, {"type": "response.completed", "response": {}}),
    "crlf": "event: response.output_text.delta\r\ndata: " + json.dumps({"type": "response.output_text.delta", "delta": "k"}) + "\n\n" + RS({"type": "response.completed", "response": {}}),
}
for name, e in STREAMS.items():  # the Anthropic -> Responses outputs above, re-translated
    pass
for r in out["stream"]:
    if r["name"] in ("text", "thinking_tool", "redacted") and not r["oauth"]:
        CHAT_STREAMS["from_claude_" + r["name"]] = r["out"]
rows = []
class Sink:
    def __init__(self): self.b = io.BytesIO()
    def write(self, b): self.b.write(b)
    def flush(self): pass
for name, txt in CHAT_STREAMS.items():
    for chunk in (0, 7):
        sink = Sink(); sse = chat_bridge.ChatSSE(sink, "mm"); data = txt.encode()
        if chunk:
            for i in range(0, len(data), chunk): sse.write(data[i:i + chunk])
        else: sse.write(data)
        o = sink.b.getvalue().decode()
        o = re.sub(r"chatcmpl-[0-9a-f]{24}", "chatcmpl-X", o); o = re.sub(r'"created": \d+', '"created": 0', o)
        rows.append({"name": name, "chunk": chunk, "in": txt, "out": o})
out["chat_sse"] = rows
json.dump(out, sys.stdout, ensure_ascii=False)
