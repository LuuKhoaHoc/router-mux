"""Append-only request ledger (JSONL): who called what, how fast. No prompts, no headers, no keys."""
import json
import os
import threading
import time
from collections import defaultdict
from pathlib import Path

from . import paths

_lock = threading.Lock()


def record(entry: dict, max_mb: float = 20, path=None) -> None:
    p = Path(path) if path else paths.ledger_file()
    line = json.dumps({"ts": round(time.time(), 3), **entry}, separators=(",", ":"))
    with _lock:
        try:
            p.parent.mkdir(parents=True, exist_ok=True)
            if p.exists() and p.stat().st_size > max_mb * 1_000_000:
                os.replace(p, p.with_suffix(".jsonl.1"))
            with open(p, "a", encoding="utf-8") as f:
                f.write(line + "\n")
        except OSError:
            pass  # logging must never break a request


def read(since: float = 0, path=None):
    p = Path(path) if path else paths.ledger_file()
    try:
        with open(p, encoding="utf-8") as f:
            for line in f:
                try:
                    e = json.loads(line)
                except ValueError:
                    continue
                if e.get("ts", 0) >= since:
                    yield e
    except OSError:
        return


def summarize(entries, by="provider"):
    rows = defaultdict(lambda: {"n": 0, "err": 0, "total_ms": 0, "ttfb_ms": 0, "bytes": 0})
    for e in entries:
        r = rows[str(e.get(by) or "-")]
        r["n"] += 1
        r["err"] += 1 if (e.get("status") or 0) >= 400 else 0
        r["total_ms"] += e.get("total_ms") or 0
        r["ttfb_ms"] += e.get("ttfb_ms") or 0
        r["bytes"] += e.get("bytes") or 0
    return {k: {"requests": v["n"], "errors": v["err"], "avg_ttfb_ms": round(v["ttfb_ms"] / v["n"]),
                "avg_total_ms": round(v["total_ms"] / v["n"]), "bytes": v["bytes"]} for k, v in sorted(rows.items())}
