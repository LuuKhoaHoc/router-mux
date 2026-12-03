import json
import re

import pytest

from router_mux import discover, fileformats, jsonedit, link


OPENCODE = """{
  // my settings
  "$schema": "https://opencode.ai/config.json",
  "provider": {
    "other": { "options": { "baseURL": "https://o.test/v1", "apiKey": "{env:OTHER_KEY}" }, "models": { "m1": {} } },
  },
  "model": "x/y",
}
"""


def test_jsonc_insert_keeps_comments_and_is_reversible():
    new = jsonedit.insert_member(OPENCODE, ["provider"], "router-mux", json.dumps({"a": 1}))
    parsed = json.loads(fileformats.strip_jsonc(new))
    assert parsed["provider"]["router-mux"] == {"a": 1} and "other" in parsed["provider"] and "// my settings" in new
    again = jsonedit.insert_member(new, ["provider"], "router-mux", json.dumps({"a": 2}))  # idempotent: replaces the block
    assert again.count("router-mux (managed") == 1 and json.loads(fileformats.strip_jsonc(again))["provider"]["router-mux"] == {"a": 2}
    assert jsonedit.remove_block(new) == OPENCODE  # byte-identical after removal


def test_jsonc_insert_creates_missing_levels_and_handles_empty_objects():
    new = jsonedit.insert_member('{\n  "theme": "dark"\n}\n', ["language_models", "openai_compatible"], "router-mux", "{}")
    assert json.loads(fileformats.strip_jsonc(new)) == {"language_models": {"openai_compatible": {"router-mux": {}}}, "theme": "dark"}
    new = jsonedit.insert_member("{}", ["provider"], "x", "1")
    assert json.loads(fileformats.strip_jsonc(new)) == {"provider": {"x": 1}}
    with pytest.raises(jsonedit.JsoncError):
        jsonedit.insert_member('{"provider": 3}', ["provider"], "x", "1")


@pytest.fixture
def home(tmp_path, monkeypatch):
    monkeypatch.setenv("ROUTER_MUX_HOME", str(tmp_path / "rm"))
    h = tmp_path / "home"; h.mkdir()
    return h


def _link(tool, home, apply_=True, **kw):
    plan = link.plan_link(tool, home=home, base_url="http://127.0.0.1:18780/v1", token="TOKEN-123", models=kw.pop("models", ["p/m1", "p/m2"]), **kw)
    if apply_:
        link.apply(plan)
    return plan


def test_link_codex_roundtrip(home):
    cfg = home / ".codex" / "config.toml"; cfg.parent.mkdir()
    original = 'model = "x"\nmodel_provider = "openai"\n\n[model_providers.other]\nbase_url = "https://o.test/v1"\n'
    cfg.write_text(original)
    plan = _link("codex", home, apply_=False)
    assert cfg.read_text() == original  # dry run writes nothing
    assert "TOKEN-123" in plan.new and plan.changed
    _link("codex", home)
    import tomllib
    t = tomllib.loads(cfg.read_text())
    assert t["model_providers"]["router-mux"]["base_url"] == "http://127.0.0.1:18780/v1" and t["model_provider"] == "openai"  # default untouched
    assert (cfg.parent / "config.toml.router-mux.bak").read_text() == original
    _link("codex", home)  # idempotent
    assert cfg.read_text().count("router-mux (managed") == 1
    env = link.plan_link("codex", home=home, base_url="http://127.0.0.1:18780/v1", token="TOKEN-123", env=True, models=[])
    assert "TOKEN-123" not in env.new and 'env_key = "ROUTER_MUX_TOKEN"' in env.new
    link.apply(link.plan_unlink("codex", home=home), linking=False)
    assert cfg.read_text() == original


def test_link_refuses_to_overwrite_unmanaged_entry(home):
    cfg = home / ".codex" / "config.toml"; cfg.parent.mkdir()
    cfg.write_text('[model_providers.router-mux]\nbase_url = "x"\n')
    with pytest.raises(link.LinkError):
        _link("codex", home, apply_=False)


def test_link_omp_opencode_zed(home):
    omp = home / ".omp" / "agent" / "models.yml"; omp.parent.mkdir(parents=True)
    omp.write_text("providers:\n  aleam:\n    baseUrl: https://a.test/v1\n")
    _link("omp", home)
    yaml = pytest.importorskip("yaml")
    d = yaml.safe_load(omp.read_text())
    assert d["providers"]["router-mux"]["apiKey"] == "TOKEN-123" and "aleam" in d["providers"]
    link.apply(link.plan_unlink("omp", home=home), linking=False)
    assert omp.read_text() == "providers:\n  aleam:\n    baseUrl: https://a.test/v1\n"

    oc = home / ".config" / "opencode" / "opencode.jsonc"; oc.parent.mkdir(parents=True); oc.write_text(OPENCODE)
    _link("opencode", home)
    d = json.loads(fileformats.strip_jsonc(oc.read_text()))
    assert set(d["provider"]["router-mux"]["models"]) == {"p/m1", "p/m2"} and d["provider"]["router-mux"]["options"]["apiKey"] == "TOKEN-123"
    link.apply(link.plan_unlink("opencode", home=home), linking=False)
    assert oc.read_text() == OPENCODE

    zed = home / ".config" / "zed" / "settings.json"; zed.parent.mkdir(parents=True); zed.write_text('{\n  // zed\n  "theme": "x"\n}\n')
    plan = _link("zed", home)
    assert "TOKEN-123" not in zed.read_text()  # Zed settings never hold the token
    assert json.loads(fileformats.strip_jsonc(zed.read_text()))["language_models"]["openai_compatible"]["router-mux"]["api_url"].endswith("/v1")


def test_link_claude_code_restores_previous_values(home):
    s = home / ".claude" / "settings.json"; s.parent.mkdir()
    s.write_text(json.dumps({"env": {"ANTHROPIC_BASE_URL": "https://old.test", "KEEP": "1"}, "theme": "dark"}))
    _link("claude-code", home)
    d = json.loads(s.read_text())
    assert d["env"]["ANTHROPIC_BASE_URL"] == "http://127.0.0.1:18780" and d["env"]["ANTHROPIC_AUTH_TOKEN"] == "TOKEN-123" and d["env"]["KEEP"] == "1"
    link.apply(link.plan_unlink("claude-code", home=home), linking=False)
    assert json.loads(s.read_text()) == {"env": {"ANTHROPIC_BASE_URL": "https://old.test", "KEEP": "1"}, "theme": "dark"}


def test_unlink_removes_a_file_the_link_created(home):
    _link("zed", home)
    zed = home / ".config" / "zed" / "settings.json"
    assert zed.exists()
    link.apply(link.plan_unlink("zed", home=home), linking=False)
    assert not zed.exists()


def test_discover_reads_tools_without_copying_keys(home, monkeypatch):
    (home / ".codex").mkdir()
    (home / ".codex" / "config.toml").write_text('[model_providers.local]\nbase_url = "http://127.0.0.1:9000/v1"\nenv_key = "LOCAL_KEY"\n[model_providers.mux]\nbase_url = "http://127.0.0.1:18780/v1"\n[model_providers.lit]\nbase_url = "https://lit.test/v1"\nexperimental_bearer_token = "sk-LITERAL-SECRET-VALUE"\n')
    (home / ".config" / "opencode").mkdir(parents=True)
    (home / ".config" / "opencode" / "opencode.jsonc").write_text(OPENCODE.replace("https://o.test/v1", "https://lit.test/v1"))
    (home / ".config" / "zed").mkdir(parents=True)
    (home / ".config" / "zed" / "settings.json").write_text('{"language_models": {"openai_compatible": {"My Gate": {"api_url": "https://gate.test/v1", "available_models": [{"name": "g1"}]}}}}')
    cands, skipped, _ = discover.discover(home=home, env={"OPENAI_API_KEY": "x", "GROQ_API_KEY": "y"}, mux_port=18780, probe=False)
    by = {c.name: c for c in cands}
    assert any("points at this router-mux" in why for _, why in skipped)  # no loop through ourselves
    assert by["local"].api_key == "env:LOCAL_KEY"
    assert by["lit"].api_key.startswith("key:") and "LITERAL-SECRET" not in by["lit"].api_key  # a pointer, not the value
    assert len([c for c in cands if discover.norm_url(c.base_url) == "https://lit.test"]) == 1  # same endpoint found by two tools: one candidate
    assert by["my-gate"].api_key == "env:MY_GATE_API_KEY" and by["my-gate"].models == ["g1"]
    assert by["openai"].api_key == "env:OPENAI_API_KEY" and by["groq"].base_url.startswith("https://api.groq.com")
    assert by["codex"].experimental and discover.render(by["codex"]).count("enabled = false") == 1 if "codex" in by else True
    rendered = "\n".join(discover.render(c) for c in cands)
    assert "LITERAL-SECRET" not in rendered
    from router_mux import config
    assert not config.parse(rendered).errors, config.parse(rendered).errors  # what discover writes is valid config


def test_link_keeps_crlf_files_byte_exact(home, tmp_path):
    p = tmp_path / ".codex" / "config.toml"
    p.parent.mkdir(parents=True)
    p.write_bytes(b'model = "x"\r\n')
    plan = link.plan_link("codex", home=tmp_path, base_url="http://127.0.0.1:18780/v1", token="t", models=[])
    assert plan.old == 'model = "x"\r\n'
    link.apply(plan)
    assert p.read_bytes().startswith(b'model = "x"\r\n\n# >>> router-mux')
    link.apply(link.plan_unlink("codex", home=tmp_path), linking=False)
    assert p.read_bytes() == b'model = "x"\r\n'
