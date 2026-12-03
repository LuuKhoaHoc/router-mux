"""Provider interface and the per-request context the server hands to a provider."""
import fnmatch
import threading
import time
from dataclasses import dataclass, field

from .. import effort as effort_mod


@dataclass
class Ctx:
    """One request, after routing: `j` is the JSON body (model already rewritten to the upstream id), `body` the raw bytes."""
    method: str
    endpoint: str          # chat | responses | messages | other
    subpath: str           # path after /v1, with query: /chat/completions?x=1
    j: dict | None
    body: bytes | None
    headers: dict          # client headers, lower-cased keys
    client: str
    model: str
    provider: str
    effort: str | None = None
    effort_src: str | None = None
    fast: bool | None = None
    notes: dict = field(default_factory=dict)


class ProviderError(RuntimeError):
    def __init__(self, status, message):
        super().__init__(message)
        self.status, self.message = status, message


class Provider:
    kind = ""
    endpoints = ("chat", "responses", "messages", "other")

    def __init__(self, name, cfg):
        self.name, self.cfg = name, cfg
        self._models = {"ids": [], "at": 0.0, "error": None}
        self._lock = threading.Lock()

    # -- model catalogue -------------------------------------------------
    def hidden(self, model):
        return any(fnmatch.fnmatch(model, pat) for pat in self.cfg.get("hide_models") or [])

    def fetch_models(self):
        """Upstream model ids. Subclasses override; may raise."""
        return []

    def list_models(self, max_age=300):
        static = self.cfg.get("models")
        if static:
            return [m for m in static if not self.hidden(m)]
        with self._lock:
            if time.time() - self._models["at"] < max_age:
                return self._models["ids"]
        try:
            ids = [m for m in self.fetch_models() if not self.hidden(m)]
            err = None
        except Exception as e:  # network, auth, parse: keep the last list
            ids, err = self._models["ids"], f"{type(e).__name__}: {str(e)[:200]}"
        with self._lock:
            self._models.update(ids=ids, at=time.time(), error=err)
        return ids

    def raw_models(self):
        """Body for GET /v1/<provider>/models: the provider's list in the OpenAI shape (providers with richer metadata override)."""
        return {"object": "list", "data": [{"id": m, "object": "model"} for m in self.list_models()]}

    def normalize_model(self, model):
        """Last-chance rewrite of the upstream model id (identity by default)."""
        return model

    @property
    def models_error(self):
        return self._models["error"]

    # -- request handling ------------------------------------------------
    def supports(self, endpoint):
        return endpoint in self.endpoints

    def effort_allowed(self, model):
        pats = self.cfg.get("effort_models")
        return not pats or any(fnmatch.fnmatch(model, p) for p in pats)

    def apply_effort(self, ctx, level):
        if self.effort_allowed(ctx.model):
            style = self.cfg.get("effort_style", "param")
            pats = self.cfg.get("effort_style_models")  # e.g. ["ag/gemini*"]: only those ids carry the level in their name
            if style == "suffix" and pats and not any(fnmatch.fnmatch(ctx.model, p) for p in pats):
                style = "param"
            effort_mod.apply(ctx.j, ctx.endpoint, level, style, ctx.effort_src)

    def serve(self, ctx, handler):
        raise NotImplementedError
