from router_mux import effort as e, fast as f


def strip(msgs):
    j = {"messages": msgs}
    return e.strip_markers(j), j["messages"]


def test_marker_stripped_and_latest_wins():
    lvl, m = strip([{"role": "user", "content": "#low a"}, {"role": "assistant", "content": "x"}, {"role": "user", "content": "#HIGH b"}])
    assert lvl == "high" and [x["content"] for x in m] == ["a", "x", "b"]


def test_marker_sticky_until_changed():
    lvl, m = strip([{"role": "user", "content": "#low a"}, {"role": "assistant", "content": "x"}, {"role": "user", "content": "b"}])
    assert lvl == "low" and m[2]["content"] == "b"


def test_marker_only_at_message_start():
    lvl, m = strip([{"role": "user", "content": "# heading\n#hashtag #low inside"}])
    assert lvl is None and m[0]["content"] == "# heading\n#hashtag #low inside"


def test_marker_in_first_text_part_and_responses_shape():
    lvl, m = strip([{"role": "user", "content": [{"type": "text", "text": "#high see"}, {"type": "image_url", "image_url": {"url": "u"}}]}])
    assert lvl == "high" and m[0]["content"][0]["text"] == "see"
    j = {"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "#xhigh go"}]}]}
    assert e.strip_markers(j) == "xhigh" and j["input"][0]["content"][0]["text"] == "go"
    j = {"input": "#low plain string"}
    assert e.strip_markers(j) == "low" and j["input"] == "plain string"


def test_suffix_parsing():
    assert e.parse_suffix("gpt-6@high@fast") == ("gpt-6", "high", True)
    assert e.parse_suffix("gpt-6@slow") == ("gpt-6", None, False)
    assert e.parse_suffix("user@example.com") == ("user@example.com", None, None)  # unknown token: untouched


def test_clamp_to_supported_levels():
    sup = ["low", "medium", "high"]
    assert e.clamp("xhigh", sup) == "high" and e.clamp("minimal", sup) == "low" and e.clamp("medium", sup) == "medium"
    assert e.clamp("max", None) == "max"


def resolve(j, endpoint="chat", headers=None, model_effort=None, cfg=None, st=None, prov=None, client="c"):
    return e.resolve(j, endpoint, headers or {}, model_effort, provider="p", model="m", client=client, cfg_effort=cfg or {}, st_effort=st or {}, provider_cfg=prov or {})


def test_precedence_marker_header_suffix_client_config():
    j = {"messages": [{"role": "user", "content": "#low hi"}]}
    assert resolve(j, headers={"x-mux-effort": "high"}, model_effort="medium", cfg={"default": "max"}) == ("low", "marker")
    j = {"messages": [{"role": "user", "content": "hi"}]}
    assert resolve(j, headers={"x-mux-effort": "high"}, model_effort="medium") == ("high", "header")
    assert resolve(dict(j), model_effort="medium", cfg={"default": "max"}) == ("medium", "suffix")
    assert resolve({**j, "reasoning_effort": "low"}, cfg={"default": "max"}) == (None, None)  # client's own value wins over the default
    assert resolve({**j, "reasoning_effort": "low"}, cfg={"default": "max", "force": True}) == ("max", "config")
    assert resolve(dict(j), cfg={"default": "low", "clients": {"c": "high"}}) == ("high", "config")  # client beats global
    assert resolve(dict(j), cfg={"default": "low", "clients": {"c": "high"}}, prov={"effort": "medium"}) == ("medium", "config")  # provider beats client
    assert resolve(dict(j), cfg={"models": {"p/m": "xhigh"}}, prov={"effort": "medium"}) == ("xhigh", "config")  # model beats provider
    assert resolve(dict(j), cfg={"default": "low"}, st={"default": "high"}) == ("high", "config")  # runtime state beats the file


def test_suffix_style_keeps_a_level_the_client_put_in_the_id():
    j = {"model": "ag/gemini-x"}; e.apply(j, "chat", "medium", "suffix", "config"); assert j["model"] == "ag/gemini-x-medium"
    j = {"model": "ag/gemini-x-low"}; e.apply(j, "chat", "medium", "suffix", "config"); assert j["model"] == "ag/gemini-x-low"
    j = {"model": "ag/gemini-x-low"}; e.apply(j, "chat", "high", "suffix", "marker"); assert j["model"] == "ag/gemini-x-high"


def test_effort_endpoints_limit_the_configured_default():
    j = {"messages": [{"role": "user", "content": "hi"}]}
    assert resolve(dict(j), prov={"effort": "medium", "effort_endpoints": ["chat"]}) == ("medium", "config")
    assert resolve({"input": "x"}, endpoint="responses", prov={"effort": "medium", "effort_endpoints": ["chat"]}) == (None, None)
    assert resolve({"input": "x"}, endpoint="responses", prov={"effort": "medium"}) == ("medium", "config")
    j = {"messages": [{"role": "user", "content": "#high hi"}]}
    assert resolve(j, prov={"effort": "low", "effort_endpoints": ["responses"]}) == ("high", "marker")  # an explicit marker is never limited


def test_provider_without_effort_ignores_markers_but_strips_them():
    j = {"messages": [{"role": "user", "content": "#high hi"}]}
    assert resolve(j, prov={"efforts": []}) == (None, None) and j["messages"][0]["content"] == "hi"


def test_apply_shapes():
    j = {"model": "m"}; e.apply(j, "chat", "high"); assert j["reasoning_effort"] == "high"
    j = {"model": "m", "reasoning": {"summary": "auto"}}; e.apply(j, "responses", "low"); assert j["reasoning"] == {"summary": "auto", "effort": "low"}
    j = {"model": "gemini-neon-low"}; e.apply(j, "chat", "max", "suffix", "marker"); assert j["model"] == "gemini-neon-xhigh"


def test_fast_resolution_and_apply():
    prov = {"fast": True, "fast_models": ["gpt*"]}
    r = lambda **k: f.resolve(k.pop("headers", {}), k.pop("mf", None), provider="p", client="c", cfg_fast=k.pop("cfg", {}), st_fast=k.pop("st", {}), provider_cfg=prov)
    assert r() is None  # auto
    assert r(cfg={"default": True}) is True
    assert r(cfg={"default": True, "clients": {"c": False}}) is False
    assert r(cfg={"clients": {"c": False}}, st={"default": True}) is False  # client scope beats the runtime global switch
    assert r(st={"clients": {"c": True}}, cfg={"clients": {"c": False}}) is True  # same scope: runtime beats file
    assert r(cfg={"default": True}, headers={"x-mux-fast": "0"}) is False
    assert r(mf=True, cfg={"default": False}) is True
    j = {"service_tier": "priority"}
    assert f.apply(j, False, prov, "gpt-1") is False and "service_tier" not in j
    j = {}
    assert f.apply(j, True, prov, "gpt-1") is True and j["service_tier"] == "priority"
    j = {}
    assert f.apply(j, True, prov, "other") is None and not j  # model not covered by fast_models
    j = {"service_tier": "flex"}
    assert f.apply(j, True, prov, "gpt-1") is None and j["service_tier"] == "flex"  # the client chose flex on purpose
    j = {"service_tier": "fast"}
    assert f.apply(j, True, prov, "gpt-1") is True and j["service_tier"] == "priority"
