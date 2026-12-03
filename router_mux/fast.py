"""Fast mode: ask the provider for its priority tier (`service_tier: priority`) per request.

Three states everywhere: on, off, auto (unset = follow the client; a client that sends `service_tier` itself keeps it).
Sources, strongest first: `x-mux-fast: 1|0` header, model suffix `@fast|@slow`, then by scope client > provider > global
(inside a scope the runtime switch `router-mux fast ...` beats config.toml: `[fast.clients]`, provider `fast_default`, `[fast] default`).
A provider supports fast mode when its config has `fast = true` (and optional `fast_models = ["glob", ...]`).
Explicit off removes a `service_tier` of priority/fast the client sent; auto never touches the body;
on keeps a different tier the client chose (flex) and spells priority/fast as "priority".
"""
import fnmatch

PRIORITY = ("priority", "fast")
_WORDS = {"1": True, "true": True, "on": True, "yes": True, "0": False, "false": False, "off": False, "no": False}


def _tri(v):
    if isinstance(v, str):
        return _WORDS.get(v.strip().lower())
    return None if v is None else bool(v)


def supported(provider_cfg, model):
    if not provider_cfg.get("fast"):
        return False
    pats = provider_cfg.get("fast_models") or []
    return not pats or any(fnmatch.fnmatch(model, p) for p in pats)


def resolve(headers, model_fast, *, provider, client, cfg_fast, st_fast, provider_cfg):
    """True, False or None (auto) for this request."""
    for v in (_tri(headers.get("x-mux-fast")), model_fast):
        if v is not None:
            return v
    st_fast, cfg_fast = st_fast or {}, cfg_fast or {}
    # the more specific scope wins (client > provider > global); inside a scope the runtime switch beats config.toml
    for v in ((st_fast.get("clients") or {}).get(client), (cfg_fast.get("clients") or {}).get(client),
              (st_fast.get("providers") or {}).get(provider), provider_cfg.get("fast_default"),
              st_fast.get("default"), cfg_fast.get("default")):
        if v is not None:
            return bool(v)
    return None


def apply(j, want, provider_cfg, model):
    """Mutate j. True: the request goes out in fast mode. False: forced off. None: untouched (auto or unsupported)."""
    if want is None or not supported(provider_cfg, model):
        return None
    if want:
        tier = j.get("service_tier")
        if tier is not None and tier not in PRIORITY:
            return None  # the client asked for another tier (flex, ...) on purpose
        j["service_tier"] = "priority"  # also turns the "fast" spelling into the one upstreams accept
        return True
    if j.get("service_tier") in PRIORITY:
        del j["service_tier"]
    return False
