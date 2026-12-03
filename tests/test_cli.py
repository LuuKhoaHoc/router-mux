import json

from router_mux import cli


def run(capsys, *argv):
    rc = cli.main(list(argv))
    c = capsys.readouterr()
    return rc, c.out, c.err


def test_init_token_doctor_and_effort_fast_switches(capsys, tmp_path):
    rc, out, _ = run(capsys, "init")
    assert rc == 0 and "wrote" in out
    rc, tok, _ = run(capsys, "token")
    assert len(tok.strip()) >= 40
    rc, tok2, _ = run(capsys, "token", "--rotate")
    assert tok2.strip() != tok.strip()
    rc, out, _ = run(capsys, "doctor")
    assert rc == 0 and "mode 600" in out and "no providers yet" in out
    rc, out, _ = run(capsys, "effort", "set", "high", "--client", "codex_desktop")
    assert rc == 0 and "codex_desktop" in out
    rc, out, _ = run(capsys, "effort", "set", "ultra")
    assert rc == 2
    run(capsys, "effort", "clear", "--client", "codex_desktop")
    rc, out, _ = run(capsys, "fast", "off", "--client", "codex_desktop")
    assert '"codex_desktop": false' in out
    rc, out, _ = run(capsys, "fast", "auto", "--client", "codex_desktop")
    assert "codex_desktop" not in out.split("config")[0]
    rc, out, _ = run(capsys, "fast", "on")
    assert '"default": true' in out


def test_discover_write_then_doctor(capsys, tmp_path, monkeypatch):
    home = tmp_path / "fakehome"; home.mkdir()
    monkeypatch.setenv("HOME", str(home)); monkeypatch.setenv("USERPROFILE", str(home))
    monkeypatch.setenv("OPENAI_API_KEY", "sk-test-value-1234567890")
    run(capsys, "init")
    rc, out, _ = run(capsys, "discover", "--no-probe", "--source", "env", "--write")
    assert rc == 0 and "found  openai" in out and "appended 1" in out
    text = (tmp_path / "home" / "config.toml").read_text()
    assert 'api_key = "env:OPENAI_API_KEY"' in text and "sk-test-value" not in text
    rc, out, _ = run(capsys, "doctor")
    assert "provider openai (openai): key env:OPENAI_API_KEY resolves" in out
    rc, out, _ = run(capsys, "discover", "--no-probe", "--source", "env")
    assert "nothing new found" in out  # already configured
    rc, out, _ = run(capsys, "providers")
    assert out.startswith("openai") and "sk-test" not in out


def test_link_dry_run_by_default(capsys, tmp_path, monkeypatch):
    home = tmp_path / "fakehome"; (home / ".codex").mkdir(parents=True)
    monkeypatch.setenv("HOME", str(home)); monkeypatch.setenv("USERPROFILE", str(home))
    run(capsys, "init")
    rc, out, _ = run(capsys, "link", "codex")
    assert rc == 0 and "dry run" in out and not (home / ".codex" / "config.toml").exists()
    tok = (tmp_path / "home" / "token").read_text().strip()
    assert tok not in out  # diffs never print the token
    rc, out, _ = run(capsys, "link", "codex", "--apply")
    assert "linked" in out and tok in (home / ".codex" / "config.toml").read_text()
    rc, out, _ = run(capsys, "unlink", "codex", "--apply")
    assert "unlinked" in out and not (home / ".codex" / "config.toml").exists()
