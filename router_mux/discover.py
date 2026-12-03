"""Find AI providers already configured on this machine and describe them as router-mux providers.

Read-only. Sources: other tools' config files (Codex, opencode, omp, Zed, Hermes, Claude Code), well-known API-key environment
variables, and local servers on their usual ports. API keys are never copied: a candidate carries a *reference*
(`env:NAME`, or `key:<file>#<path>` pointing at the value inside the other tool's own file), so a rotated key keeps working.
Providers that already point at this mux are skipped (no loops).
"""
import json
import os
import re
import urllib.request
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import urlsplit

from . import fileformats

ENV_PROVIDERS = [  # (env var, provider name, kind, base_url)
    ("OPENAI_API_KEY", "openai", "openai", "https://api.openai.com/v1"),
    ("ANTHROPIC_API_KEY", "anthropic", "anthropic", "https://api.anthropic.com"),
    ("OPENROUTER_API_KEY", "openrouter", "openai", "https://openrouter.ai/api/v1"),
    ("GEMINI_API_KEY", "gemini", "openai", "https://generativelanguage.googleapis.com/v1beta/openai"),
    ("GOOGLE_API_KEY", "gemini", "openai", "https://generativelanguage.googleapis.com/v1beta/openai"),
    ("GROQ_API_KEY", "groq", "openai", "https://api.groq.com/openai/v1"),
    ("DEEPSEEK_API_KEY", "deepseek", "openai", "https://api.deepseek.com"),
    ("MISTRAL_API_KEY", "mistral", "openai", "https://api.mistral.ai/v1"),
    ("TOGETHER_API_KEY", "together", "openai", "https://api.together.xyz/v1"),
    ("FIREWORKS_API_KEY", "fireworks", "openai", "https://api.fireworks.ai/inference/v1"),
    ("XAI_API_KEY", "xai", "openai", "https://api.x.ai/v1"),
    ("CEREBRAS_API_KEY", "cerebras", "openai", "https://api.cerebras.ai/v1"),
    ("MOONSHOT_API_KEY", "moonshot", "openai", "https://api.moonshot.ai/v1"),
    ("NVIDIA_API_KEY", "nvidia", "openai", "https://integrate.api.nvidia.com/v1"),
]
LOCAL_SERVERS = [  # (name, port, hint)
    ("ollama", 11434, "Ollama"), ("lmstudio", 1234, "LM Studio"), ("llamacpp", 8080, "llama.cpp server"), ("vllm", 8000, "vLLM"),
    ("litellm", 4000, "LiteLLM"), ("9router", 20128, "9Router"), ("jan", 1337, "Jan"),
]


@dataclass
class Candidate:
    name: str
    kind: str
    base_url: str | None
    api_key: str = ""
    source: str = ""
    models: list = field(default_factory=list)
    notes: list = field(default_factory=list)
    experimental: bool = False


def slug(s):
    return re.sub(r"[^a-z0-9._-]+", "-", str(s).lower()).strip("-.")[:39] or "provider"


def norm_url(u):
    return (u or "").strip().rstrip("/").removesuffix("/v1").lower()


def _key_ref(value, path, dotted):
    """Reference to a key found in another tool's file; env-style values map to env:, literals to a key: pointer."""
    if not value:
        return ""
    m = re.fullmatch(r"\{env:([A-Za-z_][A-Za-z0-9_]*)\}|\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?", value)
    if m:
        return f"env:{m.group(1) or m.group(2)}"
    m = re.fullmatch(r"\{file:(.+)\}", value)
    if m:
        return f"file:{m.group(1)}"
    if value.startswith("!"):
        return f"cmd:{value[1:].strip()}"
    return f"key:{path}#{dotted}"


def is_mux(url, mux_port):
    u = urlsplit(url or "")
    return (u.hostname or "") in ("127.0.0.1", "localhost", "::1", "0.0.0.0") and (u.port or 80) == mux_port


def _load(path):
    try:
        return fileformats.load_any(path)
    except (OSError, ValueError, RuntimeError):
        return None


def _yaml_missing(path, warn):
    try:
        import yaml  # noqa: F401
        return False
    except ImportError:
        warn.append(f"{path}: install PyYAML to read it (pip install 'router-mux[yaml]')")
        return True


# ---- harness adapters: (home, env) -> list[Candidate] ---------------------------------------------------------------
def from_codex(home, env, warn):
    p = home / ".codex" / "config.toml"
    d = _load(p)
    out = []
    for pid, v in ((d or {}).get("model_providers") or {}).items():
        if not isinstance(v, dict) or not v.get("base_url"):
            continue
        key = ""
        if v.get("env_key"):
            key = f"env:{v['env_key']}"
        elif v.get("experimental_bearer_token"):
            key = f"key:{p}#model_providers.{pid}.experimental_bearer_token"
        out.append(Candidate(slug(pid), "openai", v["base_url"], key, "codex", notes=[f"wire_api={v.get('wire_api', 'chat')}"]))
    if (home / ".codex" / "auth.json").exists():
        out.append(Candidate("codex", "codex-login", "", "", "codex", notes=["ChatGPT login (no API key); may violate the provider's terms"], experimental=True))
    return out


def from_opencode(home, env, warn):
    out = []
    for name in ("opencode.jsonc", "opencode.json"):
        p = home / ".config" / "opencode" / name
        d = _load(p)
        for pid, v in ((d or {}).get("provider") or {}).items():
            opts = (v or {}).get("options") or {}
            url = opts.get("baseURL") or opts.get("baseUrl")
            if not url:
                continue
            kind = "anthropic" if "anthropic" in str(v.get("npm", "")) else "openai"
            out.append(Candidate(slug(pid), kind, url, _key_ref(opts.get("apiKey", ""), p, f"provider.{pid}.options.apiKey"), "opencode",
                                 models=list((v.get("models") or {}).keys())))
    return out


def from_omp(home, env, warn):
    p = home / ".omp" / "agent" / "models.yml"
    if not p.exists() or _yaml_missing(p, warn):
        return []
    d = _load(p)
    out = []
    for pid, v in ((d or {}).get("providers") or {}).items():
        if not isinstance(v, dict) or not v.get("baseUrl"):
            continue
        kind = "anthropic" if "anthropic" in str(v.get("api", "")) else "openai"
        raw = str(v.get("apiKey") or "")
        ref = f"env:{raw}" if re.fullmatch(r"[A-Z][A-Z0-9_]{3,}", raw) else _key_ref(raw, p, f"providers.{pid}.apiKey")
        out.append(Candidate(slug(pid), kind, v["baseUrl"], ref, "omp", models=[m.get("id") for m in v.get("models") or [] if isinstance(m, dict) and m.get("id")]))
    return out


def from_zed(home, env, warn):
    p = home / ".config" / "zed" / "settings.json"
    d = _load(p)
    lm = (d or {}).get("language_models") or {}
    out = []
    for pid, v in (lm.get("openai_compatible") or {}).items():
        if isinstance(v, dict) and v.get("api_url"):
            out.append(Candidate(slug(pid), "openai", v["api_url"], f"env:{re.sub(r'[^A-Za-z0-9]', '_', pid).upper()}_API_KEY", "zed",
                                 models=[m.get("name") for m in v.get("available_models") or [] if isinstance(m, dict)],
                                 notes=["Zed keeps the key in its keychain: export it as the env var shown, or edit api_key"]))
    for pid, kind in (("openai", "openai"), ("anthropic", "anthropic")):
        v = lm.get(pid)
        if isinstance(v, dict) and v.get("api_url"):
            out.append(Candidate(f"zed-{pid}", kind, v["api_url"], "", "zed"))
    return out


def from_hermes(home, env, warn):
    p = home / ".hermes" / "config.yaml"
    if not p.exists() or _yaml_missing(p, warn):
        return []
    d = _load(p) or {}
    out = []
    entries = list((d.get("providers") or {}).items())
    for item in d.get("custom_providers") or []:
        if isinstance(item, dict):
            entries.append((item.get("name") or "custom", item))
    for pid, v in entries:
        if not isinstance(v, dict) or not (v.get("base_url") or v.get("api")):
            continue
        key = f"env:{v['key_env']}" if v.get("key_env") else _key_ref(str(v.get("api_key") or ""), p, f"providers.{pid}.api_key")
        out.append(Candidate(slug(pid), "openai", v.get("base_url") or v.get("api"), key, "hermes", models=list((v.get("models") or {}).keys()) if isinstance(v.get("models"), dict) else []))
    return out


def from_claude_code(home, env, warn):
    p = home / ".claude" / "settings.json"
    d = _load(p) or {}
    e = d.get("env") or {}
    out = []
    if e.get("ANTHROPIC_BASE_URL"):
        key = "key:%s#env.ANTHROPIC_AUTH_TOKEN" % p if e.get("ANTHROPIC_AUTH_TOKEN") else ("key:%s#env.ANTHROPIC_API_KEY" % p if e.get("ANTHROPIC_API_KEY") else "")
        out.append(Candidate("claude-code", "anthropic", e["ANTHROPIC_BASE_URL"], key, "claude-code"))
    if (home / ".claude" / ".credentials.json").exists():
        out.append(Candidate("claude-login", "claude-oauth", "", "", "claude-code", notes=["Claude Code login (no API key); may violate the provider's terms"], experimental=True))
    return out


def from_env(home, env, warn):
    out = []
    base_override = {"openai": env.get("OPENAI_BASE_URL"), "anthropic": env.get("ANTHROPIC_BASE_URL")}
    for var, name, kind, url in ENV_PROVIDERS:
        if env.get(var):
            out.append(Candidate(name, kind, base_override.get(name) or url, f"env:{var}", "env"))
    return out


ADAPTERS = {"codex": from_codex, "opencode": from_opencode, "omp": from_omp, "zed": from_zed, "hermes": from_hermes,
            "claude-code": from_claude_code, "env": from_env}


def probe_local(timeout=0.6):
    def one(item):
        name, port, hint = item
        url = f"http://127.0.0.1:{port}/v1/models"
        try:
            with urllib.request.urlopen(urllib.request.Request(url, headers={"User-Agent": "router-mux"}), timeout=timeout) as r:
                data = json.load(r)
            ids = [m.get("id") for m in data.get("data", []) if isinstance(m, dict)]
        except Exception:
            return None
        return Candidate(name, "openai", f"http://127.0.0.1:{port}/v1", "", "local", models=ids[:20], notes=[f"{hint} on :{port}"])
    with ThreadPoolExecutor(max_workers=len(LOCAL_SERVERS)) as ex:
        return [c for c in ex.map(one, LOCAL_SERVERS) if c]


def discover(home=None, env=None, mux_port=18780, probe=True, sources=None, existing=()):
    """-> (candidates, skipped, warnings). Dedupes by (kind, base url); names are made unique and never collide with `existing`."""
    home = Path(home or Path.home())
    env = os.environ if env is None else env
    found, skipped, warn = [], [], []
    for name, fn in ADAPTERS.items():
        if sources and name not in sources:
            continue
        found += fn(home, env, warn)
    if probe and (not sources or "local" in sources):
        found += probe_local()
    taken, seen, out = set(existing), {}, []
    for c in found:
        if c.base_url and is_mux(c.base_url, mux_port):
            skipped.append((c, "points at this router-mux"))
            continue
        k = (c.kind, norm_url(c.base_url)) if c.base_url else (c.kind, c.name)
        if k in seen:
            first = seen[k]
            if not first.api_key and c.api_key:  # keep the first source but borrow a key reference
                first.api_key = c.api_key
            first.notes.append(f"also in {c.source}")
            if not first.models and c.models:
                first.models = c.models
            continue
        name, i = c.name, 2
        while name in taken:
            name = f"{c.name}-{c.source}" if i == 2 else f"{c.name}-{c.source}{i}"
            i += 1
        c.name = name
        taken.add(name)
        seen[k] = c
        out.append(c)
    return out, skipped, warn


# ---- TOML rendering ---------------------------------------------------------------------------------------------------
def _q(s):
    return json.dumps(str(s), ensure_ascii=False)


def render(c: Candidate) -> str:
    lines = [f"# discovered from {c.source}" + (f" ({'; '.join(c.notes)})" if c.notes else ""), f"[providers.{c.name}]", f"kind = {_q(c.kind)}"]
    if c.base_url:
        lines.append(f"base_url = {_q(c.base_url)}")
    if c.api_key:
        lines.append(f"api_key = {_q(c.api_key)}")
    if c.experimental:
        lines.append("# accept_risk = true  # uncomment to opt in; see SECURITY.md")
        lines.append("enabled = false")
    return "\n".join(lines) + "\n"
