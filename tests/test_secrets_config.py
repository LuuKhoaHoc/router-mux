import json

import pytest

from router_mux import config, fileformats, paths, secrets


def test_env_file_cmd_and_key_refs(tmp_path, monkeypatch):
    monkeypatch.setenv("K1", "v-env")
    assert secrets.resolve("env:K1") == "v-env"
    f = tmp_path / "k.txt"; f.write_text("v-file\n")
    assert secrets.resolve(f"file:{f}") == "v-file"
    j = tmp_path / "o.jsonc"; j.write_text('{ // c\n "provider": {"a": {"options": {"apiKey": "v-key",}}}}')
    assert secrets.resolve(f"key:{j}#provider.a.options.apiKey") == "v-key"
    t = tmp_path / "c.toml"; t.write_text('[model_providers.x]\nexperimental_bearer_token = "v-toml"\n')
    assert secrets.resolve(f"key:{t}#model_providers.x.experimental_bearer_token") == "v-toml"
    assert secrets.resolve("cmd:printf v-cmd") == "v-cmd"
    assert secrets.resolve("literal-value") == "literal-value"


def test_unresolved_reference_errors_do_not_leak_values(monkeypatch, tmp_path):
    monkeypatch.delenv("NOPE", raising=False)
    with pytest.raises(secrets.SecretError) as e:
        secrets.resolve("env:NOPE")
    assert "NOPE" in str(e.value)
    assert secrets.resolve("env:NOPE", required=False) == ""
    with pytest.raises(secrets.SecretError):
        secrets.resolve("file:/nonexistent/zzz")
    assert secrets.describe("env:K") == "env:K" and secrets.describe("sk-secretvalue") == "<literal>"
    assert secrets.describe("key:/a/b.json#x.y") == "key:/a/b.json"


def test_redact_literals_and_shapes():
    gh = "ghp_" + "Ab1" * 12
    aws = "AKIA" + "ABCDEFGH" * 2  # built at runtime so secret scanners do not flag the fixture
    text, hits = secrets.redact(f"a {gh} b MYSECRETVALUE1 c {aws}", [("mykey", "MYSECRETVALUE1")])
    assert gh not in text and "MYSECRETVALUE1" not in text and aws not in text
    assert {"mykey", "github", "aws-access-key"} <= set(hits)
    assert secrets.redact("short sk-abc", [("k", "abc")])[0] == "short sk-abc"  # too short to be a safe literal
    assert secrets.scan("-----BEGIN RSA PRIVATE KEY-----") == ["private-key"]


def test_fileformats_jsonc():
    assert fileformats.loads_jsonc('{\n // c\n "a": "x // not a comment", /* b */ "b": [1,2,],\n}') == {"a": "x // not a comment", "b": [1, 2]}


def test_config_validation(tmp_path):
    ok = config.parse('[providers.a]\nkind = "openai"\nbase_url = "https://x.test/v1"\napi_key = "env:K"\n')
    assert not ok.errors and not ok.warnings
    bad = config.parse('[providers.a]\nkind = "openai"\nbase_url = "http://remote.test/v1"\n[providers.B]\nkind = "nope"\n[server]\nhost = "0.0.0.0"\n')
    msgs = " | ".join(bad.errors)
    assert "plain http to a remote host" in msgs and "name must match" in msgs and "allow_remote" in msgs
    assert not config.parse('[providers.c]\nkind = "anthropic"\napi_key = "env:K"\n').errors  # base_url defaults to api.anthropic.com
    assert config.parse('[providers.o]\nkind = "openai"\n').errors  # openai kind has no default url
    exp = config.parse('[providers.z]\nkind = "zed"\n')
    assert any("experimental" in e for e in exp.errors)
    assert not config.parse('[providers.z]\nkind = "zed"\naccept_risk = true\n').errors
    assert not config.parse('[providers.z]\nkind = "zed"\nenabled = false\n').errors  # disabled: not checked
    lit = config.parse('[providers.a]\nkind = "openai"\nbase_url = "http://127.0.0.1:1/v1"\napi_key = "sk-literal"\n')
    assert any("literal value" in w for w in lit.warnings)
    assert config.parse('[auth]\nrequired = false\n[server]\nhost = "192.168.1.5"\nallow_remote = true\n').errors  # no auth off loopback
    assert config.parse('[defaults]\nprovider = "ghost"\n').errors


def test_private_files_are_0600(tmp_path):
    p = tmp_path / "sub" / "token"
    paths.write_private(p, "x")
    assert (p.stat().st_mode & 0o777) == 0o600


def test_cmd_refs_find_tools_in_user_bin_dirs_even_with_a_short_path(tmp_path, monkeypatch):
    home = tmp_path / "h"; (home / ".local" / "bin").mkdir(parents=True)
    tool = home / ".local" / "bin" / "mytool"; tool.write_text("#!/bin/sh\necho v-from-tool\n"); tool.chmod(0o755)
    monkeypatch.setenv("HOME", str(home)); monkeypatch.setenv("PATH", "/usr/bin:/bin")  # what a systemd user service gets
    assert secrets.resolve("cmd:mytool") == "v-from-tool"
