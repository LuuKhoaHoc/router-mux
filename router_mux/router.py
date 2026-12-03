"""Model id -> (provider, upstream model). The client never picks a host: only providers from the config are reachable."""
from dataclasses import dataclass

from . import effort


@dataclass
class Route:
    provider: str
    model: str            # id sent upstream
    effort: str | None    # from an `@high` suffix
    fast: bool | None     # from `@fast` / `@slow`
    public: str           # provider/model as listed by /v1/models


def resolve(model: str, aliases: dict, providers, default: str | None):
    """Resolve what a client typed.

    1. aliases (exact, then without suffixes)  2. `provider/model[@effort][@fast]`  3. the default provider, whole id as model.
    A provider with `fast_suffix = true` also reads a trailing `-fast` as @fast.
    Returns a Route or None when nothing matches.
    """
    if not model or not isinstance(model, str):
        return None
    original = model
    model = aliases.get(model, model)
    base, eff, fast = effort.parse_suffix(model)
    if base in aliases:
        base = aliases[base]
        base, eff2, fast2 = effort.parse_suffix(base)
        eff, fast = eff or eff2, fast if fast is not None else fast2
    head, sep, rest = base.partition("/")
    if sep and head in providers and rest:
        name, upstream = head, rest
    elif default and default in providers:
        name, upstream = default, base
    else:
        return None
    public = f"{name}/{upstream}"
    if fast is None and upstream.endswith("-fast") and getattr(providers[name], "cfg", {}).get("fast_suffix"):
        upstream, fast = upstream.removesuffix("-fast"), True  # `luna-fast` == `luna@fast` on providers that opt in
    return Route(name, upstream, eff, fast, public)
