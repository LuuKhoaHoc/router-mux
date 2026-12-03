"""Plug router-mux into other tools (`router-mux link <tool>`) and take it out again (`unlink`).

Rules: nothing is written without --apply (the default is a diff); the file is backed up once as <file>.router-mux.bak; the
change is a marked block that unlink removes, so the rest of the file is never rewritten. Tools whose settings hold no
comments-safe place for a block (Claude Code's plain JSON) get an exact key edit that remembers the previous values.
"""
import difflib
import json
import os
import re
import shutil
import urllib.request
from dataclasses import dataclass, field
from pathlib import Path

from . import jsonedit, paths

HARNESSES = ("codex", "omp", "opencode", "zed", "claude-code")
NAME = "router-mux"
HASH_BEGIN = "# >>> router-mux (managed by `router-mux link`; remove with `router-mux unlink`)"
HASH_END = "# <<< router-mux"
_HASH_BLOCK = re.compile(r"(?:(?<=\n)\n)?[ \t]*# >>> router-mux.*?\n.*?[ \t]*# <<< router-mux[ \t]*\n?", re.S)  # a blank line before the block goes with it


class LinkError(RuntimeError):
    pass


@dataclass
class Plan:
    harness: str
    path: Path
    old: str
    new: str
    notes: list = field(default_factory=list)
    created: bool = False
    registry: dict = field(default_factory=dict)

    @property
    def changed(self):
        return self.old != self.new

    def diff(self):
        return "".join(difflib.unified_diff(self.old.splitlines(True), self.new.splitlines(True), f"a/{self.path.name}", f"b/{self.path.name}"))


# -- registry ---------------------------------------------------------------------------------------------------------
def _reg_path():
    return paths.config_dir() / "links.json"


def _reg_load():
    try:
        return json.loads(_reg_path().read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return {}


def _reg_save(d):
    p = _reg_path()
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(json.dumps(d, indent=2, sort_keys=True), encoding="utf-8")


# -- helpers ----------------------------------------------------------------------------------------------------------
def fetch_models(base_url, token, timeout=5):
    """Model ids from a running mux; [] when it is not reachable."""
    try:
        req = urllib.request.Request(base_url.rstrip("/") + "/models", headers={"Authorization": f"Bearer {token}", "User-Agent": "router-mux"})
        with urllib.request.urlopen(req, timeout=timeout) as r:
            return [m["id"] for m in json.load(r).get("data", []) if isinstance(m, dict) and m.get("id")]
    except Exception:
        return []


def _toml_str(s):
    return json.dumps(s, ensure_ascii=False)


def _strip_hash(text):
    return _HASH_BLOCK.sub("", text)


def _read(p):
    try:
        with open(p, encoding="utf-8", newline="") as f:  # newline="": keep CRLF files byte-exact
            return f.read(), False
    except FileNotFoundError:
        return "", True


# -- per tool ---------------------------------------------------------------------------------------------------------
def _plan_codex(home, ctx):
    p = home / ".codex" / "config.toml"
    old, created = _read(p)
    base = _strip_hash(old)
    if re.search(r"^\[model_providers\.(\"?)router-mux\1\]", base, re.M):
        raise LinkError(f"{p} already has an unmanaged [model_providers.router-mux]; remove it or edit it by hand")
    auth = 'env_key = "ROUTER_MUX_TOKEN"' if ctx["env"] else f"experimental_bearer_token = {_toml_str(ctx['token'])}"
    block = (f"{HASH_BEGIN}\n[model_providers.router-mux]\nname = \"router-mux\"\nbase_url = {_toml_str(ctx['base_url'])}\n"
             f"wire_api = \"responses\"\n{auth}\n{HASH_END}\n")
    new = base + ("" if not base or base.endswith("\n\n") else ("\n" if base.endswith("\n") else "\n\n")) + block
    notes = ["use it: codex -c 'model_provider=\"router-mux\"' -m <provider>/<model>   (the default model_provider is not changed)"]
    if ctx["env"]:
        notes.append("export ROUTER_MUX_TOKEN=$(router-mux token) where Codex starts (GUI launchers do not read your shell profile)")
    return Plan("codex", p, old, new, notes, created)


def _plan_omp(home, ctx):
    p = home / ".omp" / "agent" / "models.yml"
    old, created = _read(p)
    base = _strip_hash(old)
    if re.search(r"^\s+router-mux:\s*$", base, re.M):
        raise LinkError(f"{p} already has an unmanaged `router-mux:` provider; remove it or edit it by hand")
    block = (f"  {HASH_BEGIN}\n  router-mux:\n    baseUrl: {ctx['base_url']}\n    auth: apiKey\n    apiKey: {ctx['token']}\n"
             f"    api: openai-completions\n    discovery:\n      type: openai-models-list\n  {HASH_END}\n")
    m = re.search(r"^providers:[ \t]*\n", base, re.M)
    if m:
        new = base[:m.end()] + block + base[m.end():]
    elif re.search(r"^providers:", base, re.M):
        raise LinkError(f"{p}: `providers:` is written inline; add the provider by hand")
    else:
        new = base + ("" if not base or base.endswith("\n") else "\n") + "providers:\n" + block
    return Plan("omp", p, old, new, ["omp has no env-reference for apiKey that router-mux relies on, so the token is written literally"], created)


def _jsonc_target(home, names):
    for n in names:
        if (home / n).exists():
            return home / n
    return home / names[0]


def _plan_opencode(home, ctx):
    p = _jsonc_target(home, [".config/opencode/opencode.jsonc", ".config/opencode/opencode.json"])
    old, created = _read(p)
    key = "{env:ROUTER_MUX_TOKEN}" if ctx["env"] else ctx["token"]
    models = {m: {"name": m} for m in ctx["models"]}
    value = json.dumps({"npm": "@ai-sdk/openai-compatible", "name": "router-mux", "options": {"baseURL": ctx["base_url"], "apiKey": key},
                        "models": models}, indent=2)
    try:
        if re.search(r'^\s*"router-mux"\s*:', jsonedit.remove_block(old), re.M):
            raise LinkError(f"{p} already has an unmanaged \"router-mux\" provider; remove it or edit it by hand")
        new = jsonedit.insert_member(old, ["provider"], NAME, value)
    except jsonedit.JsoncError as e:
        raise LinkError(f"{p}: {e}") from None
    notes = [] if models else ["the mux was not reachable, so no models were listed: start it and run link again to refresh"]
    notes.append("opencode lists models explicitly: run `router-mux link opencode --apply` again after adding providers")
    return Plan("opencode", p, old, new, notes, created)


def _plan_zed(home, ctx):
    p = home / ".config" / "zed" / "settings.json"
    old, created = _read(p)
    models = [{"name": m, "display_name": m, "max_tokens": 128000} for m in ctx["models"]]
    value = json.dumps({"api_url": ctx["base_url"], "available_models": models}, indent=2)
    try:
        if re.search(r'^\s*"router-mux"\s*:', jsonedit.remove_block(old), re.M):
            raise LinkError(f"{p} already has an unmanaged \"router-mux\" entry; remove it or edit it by hand")
        new = jsonedit.insert_member(old, ["language_models", "openai_compatible"], NAME, value)
    except jsonedit.JsoncError as e:
        raise LinkError(f"{p}: {e}") from None
    notes = ["Zed keeps API keys out of settings.json: paste the token (router-mux token) in Zed's provider settings, "
             "or export it as ROUTER_MUX_API_KEY before starting Zed",
             "max_tokens is set to 128000 for every model: adjust per model if you know the real context size"]
    return Plan("zed", p, old, new, notes, created)


CLAUDE_KEYS = ("ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN")


def _plan_claude(home, ctx, unlink=False):
    p = home / ".claude" / "settings.json"
    old, created = _read(p)
    try:
        d = json.loads(old) if old.strip() else {}
    except ValueError:
        raise LinkError(f"{p} is not plain JSON (comments?): set ANTHROPIC_BASE_URL and ANTHROPIC_AUTH_TOKEN by hand") from None
    env = d.setdefault("env", {})
    reg = _reg_load().get("claude-code", {})
    prev = reg.get("prev", {k: env.get(k) for k in CLAUDE_KEYS})
    if unlink:
        for k in CLAUDE_KEYS:
            if prev.get(k) is None:
                env.pop(k, None)
            else:
                env[k] = prev[k]
        if not env:
            d.pop("env")
    else:
        env["ANTHROPIC_BASE_URL"] = ctx["base_url"].removesuffix("/v1")
        env["ANTHROPIC_AUTH_TOKEN"] = ctx["token"]
    new = json.dumps(d, indent=2, ensure_ascii=False) + "\n"
    notes = ["this redirects Claude Code to the mux for every session: models must be written provider/model (for example anthropic/claude-sonnet-5-5)"]
    return Plan("claude-code", p, old, new, notes, created, {"prev": prev})


_PLANNERS = {"codex": _plan_codex, "omp": _plan_omp, "opencode": _plan_opencode, "zed": _plan_zed, "claude-code": _plan_claude}


def plan_link(harness, *, home=None, base_url, token, env=False, models=None) -> Plan:
    if harness not in HARNESSES:
        raise LinkError(f"unknown tool {harness!r}; choose from {', '.join(HARNESSES)}")
    ctx = {"base_url": base_url.rstrip("/"), "token": token, "env": env, "models": models if models is not None else fetch_models(base_url, token)}
    return _PLANNERS[harness](Path(home or Path.home()), ctx)


def plan_unlink(harness, *, home=None) -> Plan:
    home = Path(home or Path.home())
    if harness == "claude-code":
        if "claude-code" not in _reg_load():
            raise LinkError("claude-code was not linked by router-mux")
        return _plan_claude(home, {}, unlink=True)
    paths_ = {"codex": home / ".codex/config.toml", "omp": home / ".omp/agent/models.yml"}
    if harness in paths_:
        p = paths_[harness]
        old, _ = _read(p)
        new = _strip_hash(old)
    elif harness in ("opencode", "zed"):
        p = (_jsonc_target(home, [".config/opencode/opencode.jsonc", ".config/opencode/opencode.json"]) if harness == "opencode"
             else home / ".config/zed/settings.json")
        old, _ = _read(p)
        new = jsonedit.remove_block(old)
    else:
        raise LinkError(f"unknown tool {harness!r}; choose from {', '.join(HARNESSES)}")
    return Plan(harness, p, old, new)


def apply(plan: Plan, linking=True):
    """Write the plan (backup once, keep file mode). Returns the backup path or None."""
    reg = _reg_load()
    backup = None
    if plan.path.exists():
        mode = plan.path.stat().st_mode & 0o777
        bak = plan.path.with_name(plan.path.name + ".router-mux.bak")
        if linking and not bak.exists():
            shutil.copy2(plan.path, bak)
            backup = bak
    else:
        mode = 0o600
        plan.path.parent.mkdir(parents=True, exist_ok=True)
    tmp = plan.path.with_name(plan.path.name + ".router-mux.tmp")
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, mode)
    with os.fdopen(fd, "w", encoding="utf-8", newline="") as f:
        f.write(plan.new)
    os.replace(tmp, plan.path)
    if linking:
        reg[plan.harness] = {"file": str(plan.path), "created": plan.created or reg.get(plan.harness, {}).get("created", False), **plan.registry}
    else:
        entry = reg.pop(plan.harness, None)
        if entry and entry.get("created") and re.fullmatch(r"\s*(\{\s*\}|providers:)?\s*", plan.new):  # we created the file and nothing else is in it
            plan.path.unlink(missing_ok=True)
    _reg_save(reg)
    return backup
