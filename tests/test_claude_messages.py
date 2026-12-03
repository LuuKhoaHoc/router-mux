import json

from router_mux import claude_messages as cm
from router_mux.claude_messages import _loose, _schema, _unstring


def test_schema_flattening_and_untyped_args():
    out = _schema({"oneOf": [{"type": "object", "properties": {"a": {"type": "string"}}, "required": ["a"]},
                             {"type": "object", "properties": {"b": {"type": "number"}}, "required": ["b"]}]})
    assert out["type"] == "object" and set(out["properties"]) == {"a", "b"} and "oneOf" not in out, out
    assert _schema(None) == {"type": "object", "properties": {}}
    mcp = {"properties": {"ServerName": {"type": "string"}, "Arguments": {"description": "any"}, "Typed": {"type": "string"}}}
    assert _loose(mcp) == {"Arguments"}, _loose(mcp)
    got = json.loads(_unstring('{"ServerName":"a","Arguments":"{\\"q\\":1}","Typed":"{\\"x\\":1}"}', _loose(mcp)))
    assert got == {"ServerName": "a", "Arguments": {"q": 1}, "Typed": '{"x":1}'}, got
    keep = '{"Arguments":{"q":1}}'
    assert _unstring(keep, _loose(mcp)) == keep and _unstring('{"Arguments":"hello"}', _loose(mcp)) == '{"Arguments":"hello"}'


def _up(oauth):
    return cm.Upstream("https://api.anthropic.com", lambda: {}, oauth=oauth)


REQ = {"model": "claude-sonnet-5-5", "instructions": "be brief", "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]}],
       "tools": [{"type": "function", "name": "run", "parameters": {"type": "object", "properties": {}}}]}


def test_api_key_upstream_sends_no_claude_code_identity():
    body, back = cm.to_messages(json.loads(json.dumps(REQ)), _up(False))
    assert [b["text"] for b in body["system"]] == ["be brief"]  # no Claude Code prefix
    assert body["tools"][0]["name"] == "run" and back["run"][1] == "run"  # no mcp__ prefix


def test_oauth_upstream_keeps_claude_code_identity():
    body, back = cm.to_messages(json.loads(json.dumps(REQ)), _up(True))
    assert body["system"][0]["text"] == cm.CC_PREFIX
    assert body["tools"][0]["name"] == "mcp__run"


def test_api_key_without_instructions_has_no_system_block():
    req = json.loads(json.dumps(REQ)); req.pop("instructions")
    body, _ = cm.to_messages(req, _up(False))
    assert "system" not in body


def test_effort_fields_per_model_family():
    assert cm.effort_fields("high", "claude-sonnet-5-5") == {"thinking": {"type": "adaptive", "display": "summarized"}, "output_config": {"effort": "high"}}
    assert cm.effort_fields("high", "claude-sonnet-4-5") == {"thinking": {"type": "enabled", "budget_tokens": 16000}}  # legacy manual budget
    assert cm.effort_fields("low", "claude-3-haiku") == {} and cm.effort_fields("high", "claude-haiku-4-5") == {}  # models without thinking
