import json

from router_mux import router

from .helpers import FakeUpstream, call, mux

P = {"a": object(), "b": object()}


def test_route_resolution():
    al = {"fast": "a/m1@low", "plain": "m9"}
    r = router.resolve("a/cx/gpt-6", {}, P, None)
    assert (r.provider, r.model) == ("a", "cx/gpt-6")  # only the first segment is the provider
    r = router.resolve("fast", al, P, None)
    assert (r.provider, r.model, r.effort) == ("a", "m1", "low")
    r = router.resolve("b/m@high@fast", {}, P, None)
    assert (r.model, r.effort, r.fast) == ("m", "high", True)
    assert router.resolve("zzz/m", {}, P, None) is None
    r = router.resolve("zzz/m", {}, P, "b")
    assert (r.provider, r.model) == ("b", "zzz/m")  # default provider takes the whole id
    assert router.resolve("plain", al, P, "b").model == "m9"
    assert router.resolve("", {}, P, "a") is None


ANTHROPIC = """
[providers.claude]
kind = "anthropic"
base_url = "{url}"
api_key = "env:ANT_KEY"
"""


def test_anthropic_messages_passthrough_with_effort_and_key(tmp_path, monkeypatch):
    monkeypatch.setenv("ANT_KEY", "ant-key-0123456789")
    fake = FakeUpstream()
    with mux(tmp_path / "h", ANTHROPIC.format(url=fake.url)) as (port, _):
        st, _, j = call(port, "POST", "/v1/messages", {"model": "claude/claude-sonnet-5-5", "max_tokens": 5, "messages": [{"role": "user", "content": "#high think"}]},
                        headers={"anthropic-version": "2023-06-01"})
        assert st == 200
        sent = fake.requests[-1]
        assert sent["path"] == "/v1/messages" and sent["headers"]["x-api-key"] == "ant-key-0123456789"
        assert sent["body"]["model"] == "claude-sonnet-5-5" and sent["body"]["output_config"] == {"effort": "high"}
        assert sent["body"]["messages"][0]["content"] == "think"  # marker stripped
        assert "test-token" not in json.dumps(sent["headers"])
        # x-api-key is also accepted from the client as the mux token (Anthropic SDKs)
        st, _, _ = call(port, "POST", "/v1/messages", {"model": "claude/claude-haiku-5-5", "max_tokens": 5, "messages": []}, token=None, headers={"x-api-key": "test-token"})
        assert st == 200
    fake.close()


def test_no_default_provider_and_unknown_model(tmp_path, monkeypatch):
    monkeypatch.setenv("ANT_KEY", "ant-key-0123456789")
    fake = FakeUpstream()
    two = ANTHROPIC.format(url=fake.url) + '\n[providers.other]\nkind = "openai"\nbase_url = "{u}/v1"\n'.format(u=fake.url)
    with mux(tmp_path / "h", two) as (port, _):
        st, _, j = call(port, "POST", "/v1/chat/completions", {"model": "gpt-x", "messages": []})
        assert st == 404 and j["error"]["type"] == "model_not_found"  # two providers, no default: no guessing
        assert call(port, "POST", "/v1/chat/completions", {"messages": []})[0] == 400
        st, _, j = call(port, "GET", "/v1/mux/status")
        assert st == 200 and j["providers"] == {"claude": "anthropic", "other": "openai"}
    fake.close()


def test_config_hot_reload(tmp_path, monkeypatch):
    import os, time
    monkeypatch.setenv("ANT_KEY", "ant-key-0123456789")
    fake = FakeUpstream()
    with mux(tmp_path / "h", ANTHROPIC.format(url=fake.url)) as (port, app):
        app._fixed = None  # behave like the real server: watch the file
        app._checked = 0
        cf = app.cfg.path
        cf.write_text(ANTHROPIC.format(url=fake.url) + '\n[providers.extra]\nkind = "openai"\nbase_url = "{u}/v1"\n'.format(u=fake.url))
        os.utime(cf, ns=(time.time_ns() + 10**9, time.time_ns() + 10**9))
        st, _, j = call(port, "GET", "/v1/mux/status")
        assert "extra" in j["providers"]
        cf.write_text("[providers.broken\n")  # a bad edit keeps the running config
        os.utime(cf, ns=(time.time_ns() + 2 * 10**9, time.time_ns() + 2 * 10**9))
        app._checked = 0
        st, _, j = call(port, "GET", "/v1/mux/status")
        assert st == 200 and "extra" in j["providers"]
    fake.close()
