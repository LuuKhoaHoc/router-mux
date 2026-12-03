"""Reasoning effort, decided in one place.

Where a level can come from, strongest first:
  1. a `#low|#medium|#high|#xhigh|#max` marker at the start of a user message (sticky: the latest one in the conversation wins)
  2. the `x-mux-effort` request header
  3. a model suffix: `provider/model@high`
  4. the client's own value (`reasoning_effort`, `reasoning.effort`, `output_config.effort`), left alone unless force is on
  5. runtime state (`router-mux effort set ...`), then config.toml, by scope: model > provider > client > global

The level is clamped to what the provider says it supports (`efforts = [...]`) and written in the shape the upstream
expects: `reasoning_effort` (chat), `reasoning.effort` (responses), thinking fields (Anthropic), or a model-id suffix.
"""
import re

ORDER = ("none", "minimal", "low", "medium", "high", "xhigh", "max")
MARKER = re.compile(r"^\s*#(none|minimal|low|medium|high|xhigh|max)\b[ \t]*", re.I)
SUFFIX_LEVEL = re.compile(r"-(low|medium|high|xhigh)$")
_TEXT_PARTS = ("text", "input_text")


def _strip_text(msg):
    """Remove a leading marker from one user message (chat, Responses or Messages shape); return the level or None."""
    c = msg.get("content")
    if isinstance(c, str):
        m = MARKER.match(c)
        if m:
            msg["content"] = c[m.end():]
            return m.group(1).lower()
    elif isinstance(c, list):
        for part in c:
            if isinstance(part, dict) and part.get("type") in _TEXT_PARTS and isinstance(part.get("text"), str):
                m = MARKER.match(part["text"])
                if m:
                    part["text"] = part["text"][m.end():]
                    return m.group(1).lower()
                break  # only the first text part counts as "start of message"
    return None


def strip_markers(j):
    """Strip every leading marker from user messages in j (mutates) and return the latest level found, or None."""
    found = None
    items = j.get("messages") if isinstance(j.get("messages"), list) else j.get("input")
    if isinstance(items, str):
        m = MARKER.match(items)
        if m:
            key = "input" if "input" in j and "messages" not in j else None
            if key:
                j["input"] = items[m.end():]
                return m.group(1).lower()
        return None
    if not isinstance(items, list):
        return None
    for it in reversed(items):  # latest marker wins, but every marker is stripped
        if isinstance(it, dict) and it.get("role") == "user" and it.get("type", "message") == "message":
            level = _strip_text(it)
            found = found or level
    return found


def parse_suffix(model):
    """'gpt-6@high@fast' -> ('gpt-6', 'high', True). Unknown tokens stay in the name; fast is True/False/None."""
    effort, fast = None, None
    while "@" in model:
        head, _, tok = model.rpartition("@")
        t = tok.lower()
        if t in ORDER or t == "xhigh":
            effort = effort or t
        elif t in ("fast", "slow"):
            fast = fast if fast is not None else (t == "fast")
        else:
            break
        model = head
    return model, effort, fast


def body_value(j, endpoint):
    if endpoint == "chat":
        return j.get("reasoning_effort")
    if endpoint == "responses":
        return (j.get("reasoning") or {}).get("effort") if isinstance(j.get("reasoning"), dict) else None
    return (j.get("output_config") or {}).get("effort") if isinstance(j.get("output_config"), dict) else None


def clamp(level, supported):
    """Nearest supported level at or below `level`; the lowest supported one when none is below."""
    if not supported or level in supported:
        return level
    pos = ORDER.index(level)
    below = [s for s in supported if s in ORDER and ORDER.index(s) <= pos]
    if below:
        return max(below, key=ORDER.index)
    return min((s for s in supported if s in ORDER), key=ORDER.index, default=level)


def _scoped(table, state_table, key):
    return (state_table or {}).get(key) or (table or {}).get(key) or None


def default_for(cfg_effort, st_effort, provider, model, client, provider_cfg=None):
    """The configured level for this request: model > provider > client > global; runtime state before config."""
    for scope, key, cfg_val in (("models", f"{provider}/{model}", (cfg_effort or {}).get("models", {}).get(f"{provider}/{model}")),
                                ("providers", provider, (provider_cfg or {}).get("effort")),
                                ("clients", client, (cfg_effort or {}).get("clients", {}).get(client))):
        v = (st_effort or {}).get(scope, {}).get(key) or cfg_val
        if v:
            return v
    return (st_effort or {}).get("default") or (cfg_effort or {}).get("default") or None


def resolve(j, endpoint, headers, model_effort, *, provider, model, client, cfg_effort, st_effort, provider_cfg):
    """Pick the effort for one request. Mutates j only to strip markers. Returns (level or None, source or None)."""
    level, source = strip_markers(j), "marker"  # always stripped, even when the provider takes no effort
    if provider_cfg.get("efforts") == []:  # explicit empty list: this provider has no reasoning control
        return None, None
    if not level:
        h = (headers.get("x-mux-effort") or "").strip().lower()
        level, source = (h if h in ORDER else None), "header"
    if not level and model_effort:
        level, source = model_effort, "suffix"
    if not level:
        configured = default_for(cfg_effort, st_effort, provider, model, client, provider_cfg)
        force = bool((st_effort or {}).get("force") or (cfg_effort or {}).get("force"))
        eps = provider_cfg.get("effort_endpoints")  # e.g. ["chat"]: apply the configured default only on those endpoints
        if configured and (not eps or endpoint in eps) and (force or not body_value(j, endpoint)):
            level, source = configured, "config"
    if not level:
        return None, None
    return clamp(level, provider_cfg.get("efforts")), source


def apply(j, endpoint, level, style="param", src=None):
    """Write the level into j for the upstream. Anthropic Messages bodies are handled by the anthropic provider."""
    if style == "suffix":
        model = str(j.get("model", ""))
        base = SUFFIX_LEVEL.sub("", model)
        if base != model and src not in ("marker", "header", "suffix"):
            return  # the client already picked a level in the id (gemini-x-low): a configured default does not override it
        j["model"] = f"{base}-{'xhigh' if level == 'max' else level}"
    elif endpoint == "chat":
        j["reasoning_effort"] = level
    elif endpoint == "responses":
        r = j.get("reasoning") if isinstance(j.get("reasoning"), dict) else {}
        j["reasoning"] = {**r, "effort": level}
