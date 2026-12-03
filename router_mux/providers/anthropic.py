"""kind = "anthropic" (API key) and "claude-oauth" (EXPERIMENTAL: the Claude Code login, no API key).

Clients may speak Messages (/v1/messages, passed through), Responses or chat/completions (translated).
"""
import json
import os
import shlex
import shutil
import subprocess
import time
from pathlib import Path

from .. import chat_bridge, claude_messages as cm, effort as effort_mod, secrets
from .base import Provider, ProviderError

OAUTH_BETA = ("claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,"
              "fine-grained-tool-streaming-2025-05-14")
_version = {}


def claude_code_version():
    if "v" not in _version:
        v = "2.1.310"
        exe = shutil.which("claude", path=secrets.tool_env()["PATH"])
        if exe:
            try:
                v = subprocess.run([exe, "--version"], capture_output=True, text=True, timeout=5).stdout.split()[0]
            except (OSError, IndexError, subprocess.SubprocessError):
                pass
        _version["v"] = v
    return _version["v"]


class AnthropicProvider(Provider):
    kind = "anthropic"

    def __init__(self, name, cfg):
        super().__init__(name, cfg)
        self.up = cm.Upstream(cfg.get("base_url") or "https://api.anthropic.com", self.auth_headers, oauth=False)

    def auth_headers(self):
        h = {"x-api-key": secrets.resolve(self.cfg.get("api_key", "")), "anthropic-version": "2023-06-01",
             "content-type": "application/json", "user-agent": "router-mux"}
        h.update({str(k): str(v) for k, v in (self.cfg.get("headers") or {}).items()})
        return h

    def fetch_models(self):
        return [m["id"] for m in self.up.list_models()["data"]]

    def raw_models(self):
        return self.up.list_models()

    def normalize_model(self, model):
        """haiku-5.5 / claude/haiku-5-5 style ids -> claude-haiku-5-5."""
        if not model.startswith("claude-") and model.startswith(("haiku-", "sonnet-", "opus-", "fable-")):
            model = "claude-" + model
        return model.replace(".", "-")

    def apply_effort(self, ctx, level):
        if not self.effort_allowed(ctx.model):
            return
        if ctx.endpoint == "messages":
            fields = cm.effort_fields(level, ctx.model)
            if fields:
                ctx.j.pop("thinking", None)
                ctx.j.pop("output_config", None)
                ctx.j.update(fields)
        else:
            effort_mod.apply(ctx.j, ctx.endpoint, level)

    def serve(self, ctx, handler):
        if ctx.endpoint == "messages":
            return cm.relay(ctx.j, handler, self.up)
        if ctx.endpoint == "responses":
            return cm.stream(ctx.j, handler, self.up)
        if ctx.endpoint == "chat":
            return chat_bridge.serve(ctx.j, handler, lambda j, h: cm.stream(j, h, self.up))
        raise ProviderError(400, f"{self.kind} provider {self.name!r} supports /v1/messages, /v1/responses and /v1/chat/completions only")


class ClaudeOAuthProvider(AnthropicProvider):
    kind = "claude-oauth"

    def __init__(self, name, cfg):
        Provider.__init__(self, name, cfg)
        self.up = cm.Upstream(cfg.get("base_url") or "https://api.anthropic.com", self.auth_headers, oauth=True)

    def token(self):
        cmd = self.cfg.get("token_cmd")
        if cmd:
            try:
                t = subprocess.run(shlex.split(cmd), capture_output=True, text=True, timeout=60, env=secrets.tool_env()).stdout.strip()
            except (OSError, subprocess.SubprocessError) as e:
                raise ProviderError(502, f"token_cmd of provider {self.name!r} failed: {type(e).__name__}: {e}") from None
            if not t:
                raise ProviderError(401, f"token_cmd of provider {self.name!r} returned nothing")
            return t
        creds = Path(os.path.expanduser(self.cfg.get("credentials_file") or "~/.claude/.credentials.json"))
        try:
            o = json.loads(creds.read_text(encoding="utf-8"))["claudeAiOauth"]
        except (OSError, ValueError, KeyError):
            raise ProviderError(401, "no Claude Code login found: sign in with `claude` once, or set token_cmd") from None
        if o.get("expiresAt", 0) / 1000 < time.time() + 60:  # never refreshed here: that would rotate the refresh token and log Claude Code out
            raise ProviderError(401, "the Claude Code login has expired: run `claude` once to refresh it")
        return o["accessToken"]

    def auth_headers(self):
        h = {"Authorization": f"Bearer {self.token()}", "anthropic-version": "2023-06-01", "anthropic-beta": OAUTH_BETA,
             "user-agent": f"claude-code/{claude_code_version()} (external, cli)", "x-app": "cli", "content-type": "application/json"}
        h.update({str(k): str(v) for k, v in (self.cfg.get("headers") or {}).items()})
        return h
