import json

from .helpers import FakeUpstream, call, mux

CFG = """
[providers.up]
kind = "openai"
base_url = "{url}/v1"
api_key = "env:UP_KEY"
efforts = ["low", "medium", "high"]
effort = "medium"
fast = true
fast_models = ["gpt*"]
hide_models = ["secret*"]

[defaults]
provider = "up"

[aliases]
quick = "up/gpt-x@low"
"""


def start(tmp_path, monkeypatch, extra=""):
    monkeypatch.setenv("UP_KEY", "sk-upstream-1234567890abcdef")
    fake = FakeUpstream()
    return fake, mux(tmp_path / "home", CFG.format(url=fake.url) + extra)


def test_auth_required_and_key_injected(tmp_path, monkeypatch):
    fake, ctx = start(tmp_path, monkeypatch)
    with ctx as (port, _):
        assert call(port, "POST", "/v1/chat/completions", {"model": "up/gpt-x", "messages": []}, token=None)[0] == 401
        assert call(port, "POST", "/v1/chat/completions", {"model": "up/gpt-x", "messages": []}, token="wrong")[0] == 401
        st, _, j = call(port, "POST", "/v1/chat/completions", {"model": "up/gpt-x", "messages": [{"role": "user", "content": "hi"}]})
        assert st == 200 and j["model"] == "gpt-x"  # provider prefix stripped
        sent = fake.requests[-1]
        assert sent["headers"]["Authorization"] == "Bearer sk-upstream-1234567890abcdef"  # the client token never goes upstream
        assert "test-token" not in json.dumps(sent["headers"])
        assert sent["path"] == "/v1/chat/completions"
    fake.close()


def test_host_and_origin_gates(tmp_path, monkeypatch):
    fake, ctx = start(tmp_path, monkeypatch)
    with ctx as (port, _):
        body = {"model": "up/gpt-x", "messages": []}
        assert call(port, "POST", "/v1/chat/completions", body, host="evil.example.com")[0] == 403  # DNS rebinding
        assert call(port, "POST", "/v1/chat/completions", body, headers={"Origin": "https://evil.example.com"})[0] == 403
        assert call(port, "OPTIONS", "/v1/chat/completions", headers={"Origin": "https://x.example"})[0] == 403
        assert call(port, "POST", "/v1/chat/completions", body, host=f"localhost:{port}")[0] == 200
        assert call(port, "GET", "/healthz", token=None)[0] == 200
    fake.close()


def test_models_listing_hides_and_aliases(tmp_path, monkeypatch):
    fake, ctx = start(tmp_path, monkeypatch)
    with ctx as (port, _):
        st, _, j = call(port, "GET", "/v1/models")
        ids = [m["id"] for m in j["data"]]
        assert st == 200 and "up/m1" in ids and "quick" in ids and "up/secret-model" not in ids
        st, _, a = call(port, "GET", "/v1/models", headers={"anthropic-version": "2023-06-01"})
        assert a["data"][0]["type"] == "model"
        assert call(port, "POST", "/v1/chat/completions", {"model": "up/secret-model", "messages": []})[0] == 404
        assert call(port, "POST", "/v1/chat/completions", {"model": "nosuch/zzz", "messages": []})[0] == 200  # unknown prefix -> default provider, whole id as model
        assert fake.requests[-1]["body"]["model"] == "nosuch/zzz"
    fake.close()


def test_effort_marker_header_suffix_and_default(tmp_path, monkeypatch):
    fake, ctx = start(tmp_path, monkeypatch)
    with ctx as (port, _):
        chat = lambda model, content="hi", **kw: call(port, "POST", "/v1/chat/completions", {"model": model, "messages": [{"role": "user", "content": content}], **kw.pop("body", {})}, **kw)
        chat("up/gpt-x")
        assert fake.requests[-1]["body"]["reasoning_effort"] == "medium"  # provider default
        chat("up/gpt-x", "#high review this")
        b = fake.requests[-1]["body"]
        assert b["reasoning_effort"] == "high" and b["messages"][0]["content"] == "review this"  # marker stripped
        chat("up/gpt-x@low")
        assert fake.requests[-1]["body"]["reasoning_effort"] == "low"
        chat("up/gpt-x", headers={"x-mux-effort": "high"})
        assert fake.requests[-1]["body"]["reasoning_effort"] == "high"
        chat("up/gpt-x", body={"reasoning_effort": "low"})
        assert fake.requests[-1]["body"]["reasoning_effort"] == "low"  # client's own value untouched
        chat("up/gpt-x", "#xhigh deep")
        assert fake.requests[-1]["body"]["reasoning_effort"] == "high"  # clamped to what the provider supports
        chat("quick")
        b = fake.requests[-1]["body"]
        assert b["model"] == "gpt-x" and b["reasoning_effort"] == "low"  # alias carries its suffix
    fake.close()


def test_fast_switches(tmp_path, monkeypatch):
    from router_mux import state
    fake, ctx = start(tmp_path, monkeypatch, "\n[fast.clients]\ncodex_desktop = false\n")
    with ctx as (port, _):
        chat = lambda model, **kw: call(port, "POST", "/v1/chat/completions", {"model": model, "messages": []}, **kw)
        chat("up/gpt-x")
        assert "service_tier" not in fake.requests[-1]["body"]  # auto: untouched
        chat("up/gpt-x@fast")
        assert fake.requests[-1]["body"]["service_tier"] == "priority"
        chat("up/other@fast")
        assert "service_tier" not in fake.requests[-1]["body"]  # fast_models glob: not supported on this model
        state.update("fast", "default", None, True)
        state.load(max_age=0)
        chat("up/gpt-x")
        assert fake.requests[-1]["body"]["service_tier"] == "priority"  # runtime switch, no restart
        chat("up/gpt-x", headers={"originator": "Codex Desktop"})
        assert "service_tier" not in fake.requests[-1]["body"]  # per-client off from config
        chat("up/gpt-x", headers={"x-mux-fast": "0"}, )
        assert "service_tier" not in fake.requests[-1]["body"]
    fake.close()


def test_redaction_and_ledger(tmp_path, monkeypatch):
    from router_mux import ledger
    fake, ctx = start(tmp_path, monkeypatch, "\n[security]\nredact_outbound = true\n")
    with ctx as (port, _):
        secret = "ghp_" + "a1B2c3D4e5" * 4
        st, _, _ = call(port, "POST", "/v1/chat/completions",
                        {"model": "up/gpt-x", "messages": [{"role": "user", "content": f"token {secret} and key sk-upstream-1234567890abcdef"}]})
        assert st == 200
        sent = json.dumps(fake.requests[-1]["body"])
        assert secret not in sent and "sk-upstream-1234567890abcdef" not in sent and "[REDACTED:" in sent
    entries = list(ledger.read(path=tmp_path / "home" / "state" / "ledger.jsonl"))
    assert entries and entries[-1]["provider"] == "up" and entries[-1]["redacted"] and "messages" not in json.dumps(entries[-1])
    fake.close()


def test_sse_stream_and_empty_fix(tmp_path, monkeypatch):
    fake, ctx = start(tmp_path, monkeypatch)
    with ctx as (port, _):
        st, hdr, raw = call(port, "POST", "/v1/chat/completions", {"model": "up/gpt-x", "stream": True, "messages": []}, raw=True)
        assert st == 200 and b"he" in raw and raw.rstrip().endswith(b"[DONE]")
    fake.close()


def test_messages_endpoint_unsupported_on_openai_kind(tmp_path, monkeypatch):
    fake, ctx = start(tmp_path, monkeypatch)
    with ctx as (port, _):
        st, _, j = call(port, "POST", "/v1/messages", {"model": "up/gpt-x", "messages": [], "max_tokens": 5})
        assert st == 400 and "does not support" in j["error"]["message"]
    fake.close()
