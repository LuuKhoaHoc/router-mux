import json

from router_mux import claude_messages, router, state
from router_mux.providers.anthropic import AnthropicProvider

from .helpers import FakeUpstream, call, mux


class P:
    def __init__(self, **cfg):
        self.cfg = cfg


def test_fast_suffix_is_opt_in():
    provs = {"a": P(fast_suffix=True), "b": P()}
    r = router.resolve("a/cx/gpt-6-luna-fast", {}, provs, None)
    assert (r.model, r.fast) == ("cx/gpt-6-luna", True)
    assert router.resolve("a/cx/x-fast@slow", {}, provs, None).fast is False  # explicit @slow wins
    r = router.resolve("b/m-fast", {}, provs, None)
    assert (r.model, r.fast) == ("m-fast", None)  # provider without the option keeps the literal id
    r = router.resolve("luna-fast", {"luna-fast": "a/cx/gpt-6-luna@fast"}, provs, None)
    assert (r.model, r.fast) == ("cx/gpt-6-luna", True)


def test_claude_model_ids_are_normalised():
    p = AnthropicProvider("c", {"api_key": "env:K"})
    assert p.normalize_model("haiku-5.5") == "claude-haiku-5-5"
    assert p.normalize_model("claude-haiku-5.5") == "claude-haiku-5-5"
    assert p.normalize_model("claude-sonnet-5-5") == "claude-sonnet-5-5"


def test_legacy_fast_json_is_a_client_switch(tmp_path, monkeypatch):
    monkeypatch.setenv("ROUTER_MUX_HOME", str(tmp_path))
    sf = tmp_path / "state" / "state.json"
    sf.parent.mkdir(parents=True)
    (sf.parent / "fast.json").write_text(json.dumps({"codex_desktop": False, "other": True, "junk": "x"}))
    assert state.load(sf, max_age=0)["fast"]["clients"] == {"codex_desktop": False, "other": True}
    sf.write_text(json.dumps({"fast": {"default": True, "clients": {"codex_desktop": True}}}))
    st = state.load(sf, max_age=0)["fast"]
    assert st["default"] is True and st["clients"] == {"codex_desktop": True, "other": True}  # state.json wins per key


def test_provider_models_endpoint(tmp_path, monkeypatch):
    fake = FakeUpstream()
    cfg = f'[providers.up]\nkind = "openai"\nbase_url = "{fake.url}/v1"\nhide_models = ["secret*"]\n'
    with mux(tmp_path / "h", cfg) as (port, _):
        st, _, j = call(port, "GET", "/v1/up/models")
        assert st == 200 and j["object"] == "list" and "m1" in [m["id"] for m in j["data"]]
        assert call(port, "GET", "/v1/up/models", token=None)[0] == 401
    fake.close()


def test_messages_provider_and_unlisted(tmp_path, monkeypatch):
    monkeypatch.setenv("ANT_KEY", "ant-key-0123456789")
    fake = FakeUpstream()
    cfg = (f'[defaults]\nprovider = "o"\nmessages_provider = "c"\n[providers.o]\nkind = "openai"\nbase_url = "{fake.url}/v1"\n'
           f'[providers.hid]\nkind = "openai"\nbase_url = "{fake.url}/v1"\nlisted = false\n'
           f'[providers.c]\nkind = "anthropic"\nbase_url = "{fake.url}"\napi_key = "env:ANT_KEY"\n')
    with mux(tmp_path / "h", cfg) as (port, _):
        st, _, _ = call(port, "POST", "/v1/messages", {"model": "claude-sonnet-5-5", "max_tokens": 5, "messages": []}, headers={"anthropic-version": "2023-06-01"})
        assert st == 200 and fake.requests[-1]["path"] == "/v1/messages" and fake.requests[-1]["body"]["model"] == "claude-sonnet-5-5"
        ids = [m["id"] for m in call(port, "GET", "/v1/models")[2]["data"]]
        assert "o/m1" in ids and not any(i.startswith("hid/") for i in ids)  # unlisted, but still routable:
        assert call(port, "POST", "/v1/chat/completions", {"model": "hid/x", "messages": []})[0] == 200
        assert call(port, "GET", "/v1/hid/models")[0] == 200
    from router_mux import config
    assert config.parse('[defaults]\nmessages_provider = "o"\n[providers.o]\nkind = "openai"\nbase_url = "http://127.0.0.1:1/v1"\n').errors
    fake.close()
