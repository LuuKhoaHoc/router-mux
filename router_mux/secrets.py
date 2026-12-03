"""Secret references: config files hold pointers to a secret, never the value.

    env:NAME            environment variable
    file:/path          whole file, stripped
    key:/path#a.b.c     one value inside a JSON/JSONC/TOML/YAML file (how discovery points at another tool's key)
    cmd:program arg...  stdout of a command, run without a shell (password managers, secret-tool, pass)
    anything else       a literal value (works, but `router-mux doctor` warns about it)

Resolution happens per request, so a rotated key is picked up without a restart. Values are never logged.
"""
import os
import re
import shlex
import subprocess
from pathlib import Path

from . import fileformats

REF = re.compile(r"^(env|file|key|cmd):(.*)$", re.S)

# Token shapes that must never leave the machine inside a prompt. Used by redact() (outbound filter) and the secret scan.
PATTERNS = {
    "openai": r"sk-(?:proj-|svcacct-|ant-)?[A-Za-z0-9_\-]{20,}",
    "github": r"gh[pousr]_[A-Za-z0-9]{30,}",
    "gitlab": r"glpat-[A-Za-z0-9_\-]{15,}",
    "aws-access-key": r"\bAKIA[0-9A-Z]{16}\b",
    "slack": r"xox[abprs]-[A-Za-z0-9\-]{10,}",
    "google-api-key": r"\bAIza[0-9A-Za-z_\-]{35}\b",
    "private-key": r"-----BEGIN (?:[A-Z]+ )?PRIVATE KEY-----",
    "jwt": r"\beyJ[A-Za-z0-9_\-]{10,}\.eyJ[A-Za-z0-9_\-]{10,}\.[A-Za-z0-9_\-]{10,}",
}


class SecretError(RuntimeError):
    pass


def is_ref(value: str) -> bool:
    return bool(isinstance(value, str) and REF.match(value))


def tool_env():
    """Environment for helper commands: a systemd/launchd service has a short PATH, so add the usual per-user bin dirs."""
    home = os.path.expanduser("~")
    extra = [f"{home}/.local/bin", f"{home}/.cargo/bin", f"{home}/.bun/bin", f"{home}/go/bin", "/usr/local/bin", "/opt/homebrew/bin"]
    cur = os.environ.get("PATH", "").split(os.pathsep)
    return {**os.environ, "PATH": os.pathsep.join(cur + [d for d in extra if d not in cur])}


def resolve(ref: str, *, required: bool = True) -> str:
    """Return the secret a reference points to. Raises SecretError (never including the value) when it is unavailable."""
    if not isinstance(ref, str) or not ref:
        if required:
            raise SecretError("empty secret reference")
        return ""
    m = REF.match(ref)
    if not m:
        return ref
    kind, arg = m.groups()
    try:
        if kind == "env":
            val = os.environ.get(arg.strip(), "")
        elif kind == "file":
            val = Path(arg.strip()).expanduser().read_text(encoding="utf-8").strip()
        elif kind == "key":
            path, _, dotted = arg.partition("#")
            val = fileformats.dig(fileformats.load_any(path.strip()), dotted.strip())
            val = val if isinstance(val, str) else ""
        else:
            r = subprocess.run(shlex.split(arg), capture_output=True, text=True, timeout=10, env=tool_env())
            val = r.stdout.strip() if r.returncode == 0 else ""
    except (OSError, KeyError, IndexError, ValueError, RuntimeError, subprocess.SubprocessError) as e:
        raise SecretError(f"cannot resolve {kind}: reference ({type(e).__name__})") from None
    if not val and required:
        raise SecretError(f"{kind}: reference resolved to nothing ({arg.split('#')[0].strip()[:60]})")
    return val


def describe(ref: str) -> str:
    """A safe label for logs and `doctor`: the reference kind and target, or '<literal>'."""
    m = REF.match(ref or "")
    return f"{m.group(1)}:{m.group(2).split('#')[0].strip()[:60]}" if m else "<literal>"


_compiled = {k: re.compile(v) for k, v in PATTERNS.items()}


def scan(text: str):
    """Names of the secret shapes found in text (for audits); never returns the matches."""
    return sorted(k for k, rx in _compiled.items() if rx.search(text))


def redact(text: str, literals=(), patterns=True):
    """Replace known secret values (and token shapes) with [REDACTED:<label>]. Returns (text, labels_hit)."""
    hit = []
    for label, val in literals:
        if val and len(val) >= 8 and val in text:
            text = text.replace(val, f"[REDACTED:{label}]")
            hit.append(label)
    if patterns:
        for label, rx in _compiled.items():
            text, n = rx.subn(f"[REDACTED:{label}]", text)
            if n:
                hit.append(label)
    return text, hit
