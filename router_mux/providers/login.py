"""EXPERIMENTAL kinds that reuse a personal login: "codex-login" (ChatGPT plan) and "zed" (Zed hosted models)."""
from .. import chat_bridge
from ..experimental import codex_login, zed
from .base import Provider, ProviderError


class _ResponsesOnly(Provider):
    endpoints = ("chat", "responses")
    chat_default_effort = None

    def _upstream(self):
        raise NotImplementedError

    def serve(self, ctx, handler):
        up = self._upstream()
        if ctx.endpoint == "responses":
            return up(ctx.j, handler)
        if ctx.endpoint == "chat":
            return chat_bridge.serve(ctx.j, handler, up, self.chat_default_effort)
        raise ProviderError(400, f"{self.kind} provider {self.name!r} supports /v1/responses and /v1/chat/completions only")


class CodexLoginProvider(_ResponsesOnly):
    kind = "codex-login"

    def __init__(self, name, cfg):
        super().__init__(name, cfg)
        codex_login.configure(cfg.get("auth_file"))

    def _upstream(self):
        return lambda j, h: codex_login.stream({**j, "model": "openai-codex/" + j["model"]}, h)

    def fetch_models(self):
        return [m["slug"] for m in codex_login.models()]

    def raw_models(self):
        return {"object": "list", "data": [{"id": m["slug"], "object": "model"} for m in codex_login.models()]}


class ZedProvider(_ResponsesOnly):
    kind = "zed"
    chat_default_effort = "medium"  # zed rejects a reasoning object without effort

    def __init__(self, name, cfg):
        super().__init__(name, cfg)
        zed.configure(cfg.get("proxy"), cfg.get("mcp_allow"))

    def _upstream(self):
        return lambda j, h: zed.stream({**j, "model": "zed/" + j["model"]}, h)

    def fetch_models(self):
        return [m["id"] for m in zed.list_models()["data"]]

    def raw_models(self):
        return zed.list_models()
