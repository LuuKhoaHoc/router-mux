"""Configuration: ~/.config/router-mux/config.toml (see examples/config.toml). Validation never touches the network."""
import ipaddress
import re
import tomllib
from dataclasses import dataclass, field
from pathlib import Path
from urllib.parse import urlsplit

from . import paths

KINDS = ("openai", "anthropic", "claude-oauth", "codex-login", "zed")
EXPERIMENTAL = ("claude-oauth", "codex-login", "zed")  # use a personal login outside the vendor's official client
NAME = re.compile(r"^[a-z0-9][a-z0-9._-]{0,39}$")
LEVELS = ("none", "minimal", "low", "medium", "high", "xhigh", "max")

DEFAULTS = {
    "server": {"host": "127.0.0.1", "port": 18780, "allow_remote": False, "allowed_hosts": [], "allowed_origins": [],
               "max_body_mb": 64},
    "auth": {"token_file": "", "extra_tokens": [], "required": True, "accept_codex_login": False},
    "defaults": {"provider": "", "messages_provider": ""},
    "effort": {"default": "", "force": False, "clients": {}, "models": {}},
    "fast": {"clients": {}},
    "security": {"redact_outbound": False, "redact_patterns": True, "redact_env": []},
    "log": {"ledger": True, "ledger_max_mb": 20},
    "experimental": {"accept_risk": False},
    "aliases": {},
    "providers": {},
}


class ConfigError(ValueError):
    pass


def is_loopback(host: str) -> bool:
    h = host.strip("[]").lower()
    if h == "localhost" or h.endswith(".localhost"):
        return True
    try:
        return ipaddress.ip_address(h).is_loopback
    except ValueError:
        return False


def is_local_host(host: str) -> bool:
    """Loopback or a private/LAN address: plain http to it is acceptable for a provider."""
    h = host.strip("[]").lower()
    if is_loopback(h):
        return True
    try:
        ip = ipaddress.ip_address(h)
        return not ip.is_unspecified and (ip.is_private or ip.is_link_local)
    except ValueError:
        return False


@dataclass
class Config:
    raw: dict = field(default_factory=dict)
    path: Path | None = None
    errors: list = field(default_factory=list)
    warnings: list = field(default_factory=list)

    def section(self, name):
        merged = dict(DEFAULTS[name]) if isinstance(DEFAULTS[name], dict) else {}
        merged.update(self.raw.get(name) or {})
        return merged

    @property
    def server(self):
        return self.section("server")

    @property
    def providers(self):
        return self.raw.get("providers") or {}

    @property
    def aliases(self):
        return self.raw.get("aliases") or {}


def validate(raw: dict) -> tuple[list, list]:
    errors, warnings = [], []
    for k in raw:
        if k not in DEFAULTS:
            warnings.append(f"unknown section [{k}] ignored")
    server = {**DEFAULTS["server"], **(raw.get("server") or {})}
    if not isinstance(server["port"], int) or not 1 <= server["port"] <= 65535:
        errors.append("server.port must be 1..65535")
    if not is_loopback(str(server["host"])) and not server["allow_remote"]:
        errors.append(f"server.host {server['host']!r} is not a loopback address: set server.allow_remote = true to expose the mux (token required)")
    auth = {**DEFAULTS["auth"], **(raw.get("auth") or {})}
    if auth["required"] is False and (not is_loopback(str(server["host"])) or server["allow_remote"]):
        errors.append("auth.required = false is only allowed when server.host is loopback (127.0.0.1, ::1, localhost)")
    if auth["accept_codex_login"] and not (raw.get("experimental") or {}).get("accept_risk"):
        errors.append("auth.accept_codex_login reads the Codex ChatGPT login and needs [experimental] accept_risk = true")
    exp = {**DEFAULTS["experimental"], **(raw.get("experimental") or {})}
    for name, p in (raw.get("providers") or {}).items():
        where = f"providers.{name}"
        if not NAME.match(name):
            errors.append(f"{where}: name must match {NAME.pattern}")
            continue
        if not isinstance(p, dict):
            errors.append(f"{where}: must be a table")
            continue
        kind = p.get("kind")
        if kind not in KINDS:
            errors.append(f"{where}: kind must be one of {', '.join(KINDS)}")
            continue
        if p.get("enabled", True) is False:
            continue
        if kind in EXPERIMENTAL and not (exp["accept_risk"] or p.get("accept_risk")):
            errors.append(f"{where}: kind {kind!r} is experimental and may violate the provider's terms; set accept_risk = true on it (see SECURITY.md)")
        if kind in ("openai", "anthropic"):
            url = p.get("base_url") or ("https://api.anthropic.com" if kind == "anthropic" else "")
            u = urlsplit(url)
            if u.scheme not in ("http", "https") or not u.hostname:
                errors.append(f"{where}: base_url must be an http(s) URL")
            elif u.scheme == "http" and not is_local_host(u.hostname) and not p.get("allow_insecure"):
                errors.append(f"{where}: plain http to a remote host sends the key in clear text; use https or set allow_insecure = true")
            if not p.get("api_key"):
                warnings.append(f"{where}: no api_key (fine for local servers without auth)")
            elif not re.match(r"^(env|file|key|cmd):", str(p["api_key"])):
                warnings.append(f"{where}: api_key is a literal value in the config file; prefer env:NAME or file:PATH")
        for lvl in p.get("efforts") or []:
            if lvl not in LEVELS:
                errors.append(f"{where}: unknown effort level {lvl!r}")
        if p.get("effort") and p["effort"] not in LEVELS:
            errors.append(f"{where}: effort {p['effort']!r} is not one of {', '.join(LEVELS)}")
    d = (raw.get("defaults") or {}).get("provider")
    if d and d not in (raw.get("providers") or {}):
        errors.append(f"defaults.provider {d!r} is not a configured provider")
    mp = (raw.get("defaults") or {}).get("messages_provider")
    if mp and (raw.get("providers") or {}).get(mp, {}).get("kind") not in ("anthropic", "claude-oauth"):
        errors.append(f"defaults.messages_provider {mp!r} must be a configured anthropic or claude-oauth provider")
    for alias, target in (raw.get("aliases") or {}).items():
        if not isinstance(target, str) or "/" not in target:
            errors.append(f"aliases.{alias}: target must look like provider/model")
    return errors, warnings


def parse(text: str, path: Path | None = None) -> Config:
    try:
        raw = tomllib.loads(text)
    except tomllib.TOMLDecodeError as e:
        raise ConfigError(f"{path or 'config'}: {e}") from None
    errors, warnings = validate(raw)
    return Config(raw=raw, path=path, errors=errors, warnings=warnings)


def load(path=None) -> Config:
    p = Path(path).expanduser() if path else paths.config_file()
    if not p.exists():
        return Config(raw={}, path=p, errors=[f"no config at {p}: run `router-mux init`"])
    return parse(p.read_text(encoding="utf-8"), p)
