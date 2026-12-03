"""Provider registry: config table -> Provider instance, by `kind`."""
from .anthropic import AnthropicProvider, ClaudeOAuthProvider
from .base import Ctx, Provider, ProviderError
from .login import CodexLoginProvider, ZedProvider
from .openai import OpenAIProvider

KINDS = {"openai": OpenAIProvider, "anthropic": AnthropicProvider, "claude-oauth": ClaudeOAuthProvider,
         "codex-login": CodexLoginProvider, "zed": ZedProvider}


def build(provider_tables: dict) -> dict:
    """name -> Provider for every enabled, known provider table (the config is validated before this)."""
    out = {}
    for name, cfg in provider_tables.items():
        if cfg.get("enabled", True) is False or cfg.get("kind") not in KINDS:
            continue
        out[name] = KINDS[cfg["kind"]](name, cfg)
    return out
