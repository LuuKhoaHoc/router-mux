"""Runtime switches (fast, effort) that the CLI flips and the server reads on every request, so no restart is needed.

state.json: {"fast": {"default": bool|null, "clients": {}, "providers": {}}, "effort": {"default": str|null, "clients": {}, ...}}
A missing key means "auto": follow the client. Only an explicit true/false (or level) overrides.
"""
import json
import os
import threading
import time
from pathlib import Path

from . import paths

_lock = threading.Lock()
_cache = {"path": None, "mtime": None, "data": {}, "checked": 0.0}
LEGACY_FAST = "fast.json"  # {"codex_desktop": false}: the per-client switch written by the Codex Fast plugin


def _empty():
    return {"fast": {"default": None, "clients": {}, "providers": {}}, "effort": {"default": None, "clients": {}, "providers": {}, "models": {}}}


def _mtime(f):
    try:
        return f.stat().st_mtime_ns
    except OSError:
        return None


def load(path=None, max_age=0.5) -> dict:
    """Current state; re-read when the file changed (checked at most every max_age seconds)."""
    p = Path(path) if path else paths.state_file()
    with _lock:
        now = time.monotonic()
        if _cache["path"] == p and now - _cache["checked"] < max_age:
            return _cache["data"]
        _cache["checked"] = now
        legacy = p.with_name(LEGACY_FAST)
        mtime = tuple(_mtime(f) for f in (p, legacy))
        if _cache["path"] != p or _cache["mtime"] != mtime:
            data = _empty()
            if mtime[1] is not None:  # plugin switches first; state.json (the CLI) wins per key
                try:
                    flat = json.loads(legacy.read_text(encoding="utf-8"))
                    data["fast"]["clients"].update({str(k): v for k, v in flat.items() if isinstance(v, bool)})
                except (OSError, ValueError, AttributeError):
                    pass
            if mtime[0] is not None:
                try:
                    disk = json.loads(p.read_text(encoding="utf-8"))
                    for k in data:
                        if isinstance(disk.get(k), dict):
                            data[k].update({a: b for a, b in disk[k].items() if a != "clients"})
                            data[k].setdefault("clients", {}).update(disk[k].get("clients") or {})
                except (OSError, ValueError):
                    pass
            _cache.update(path=p, mtime=mtime, data=data)
        return _cache["data"]


def save(data: dict, path=None) -> None:
    p = Path(path) if path else paths.state_file()
    p.parent.mkdir(parents=True, exist_ok=True)
    tmp = p.with_suffix(".tmp")
    tmp.write_text(json.dumps(data, indent=2, sort_keys=True), encoding="utf-8")
    os.replace(tmp, p)
    with _lock:
        _cache["path"] = None  # force a re-read


def update(section: str, scope: str, key, value, path=None) -> dict:
    """Set (value not None) or clear (None) one entry. scopes 'default' and 'force' ignore key."""
    data = load(path, max_age=0)
    data = json.loads(json.dumps(data))
    if scope in ("default", "force"):
        data[section][scope] = value
    else:
        table = data[section].setdefault(scope, {})
        if value is None:
            table.pop(key, None)
        else:
            table[key] = value
    save(data, path)
    return data
