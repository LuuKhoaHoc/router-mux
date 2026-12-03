"""Read config files of the formats AI tools use (JSON, JSONC, TOML, YAML) with the standard library; YAML needs PyYAML."""
import json
import tomllib
from pathlib import Path
from typing import Any


def strip_jsonc(text: str) -> str:
    """Drop // and /* */ comments and trailing commas outside of strings."""
    out, i, n = [], 0, len(text)
    while i < n:
        c = text[i]
        if c == '"':
            j = i + 1
            while j < n and text[j] != '"':
                j += 2 if text[j] == "\\" else 1
            out.append(text[i:j + 1])
            i = j + 1
        elif text.startswith("//", i):
            while i < n and text[i] != "\n":
                i += 1
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            i = n if end < 0 else end + 2
        else:
            out.append(c)
            i += 1
    s = "".join(out)
    res, i, n = [], 0, len(s)  # trailing commas: a comma followed only by whitespace and a closer
    while i < n:
        c = s[i]
        if c == '"':
            j = i + 1
            while j < n and s[j] != '"':
                j += 2 if s[j] == "\\" else 1
            res.append(s[i:j + 1])
            i = j + 1
            continue
        if c == ",":
            k = i + 1
            while k < n and s[k] in " \t\r\n":
                k += 1
            if k < n and s[k] in "}]":
                i += 1
                continue
        res.append(c)
        i += 1
    return "".join(res)


def loads_jsonc(text: str):
    return json.loads(strip_jsonc(text))


def load_yaml(text: str):
    try:
        import yaml
    except ImportError as e:
        raise RuntimeError("PyYAML is needed to read YAML files: pip install 'router-mux[yaml]'") from e
    return yaml.safe_load(text)


def load_any(path) -> Any:
    """Parse a config file by extension. Raises OSError / ValueError / RuntimeError (missing PyYAML)."""
    p = Path(path).expanduser()
    text = p.read_text(encoding="utf-8")
    ext = p.suffix.lower()
    if ext in (".json", ".jsonc"):
        return loads_jsonc(text)
    if ext == ".toml":
        return tomllib.loads(text)
    if ext in (".yaml", ".yml"):
        return load_yaml(text)
    raise ValueError(f"unsupported config format: {p.name}")


def dig(obj, dotted: str):
    """obj['a']['b'] for 'a.b'; list indexes allowed ('a.0.b'). Missing -> KeyError."""
    for part in dotted.split("."):
        if isinstance(obj, list):
            obj = obj[int(part)]
        else:
            obj = obj[part]
    return obj
