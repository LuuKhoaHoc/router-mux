"""Edit JSONC text in place (comments and formatting kept) by inserting one member into a nested object.

Only what `router-mux link` needs: find or create the object at a key path and insert a member right after its `{`.
Managed blocks are wrapped in marker comment lines so they can be replaced or removed later.
"""
import re

BEGIN = "// >>> router-mux (managed by `router-mux link`; remove with `router-mux unlink`)"
END = "// <<< router-mux"
_BLOCK = re.compile(r"[ \t]*" + re.escape("// >>> router-mux") + r".*?\n.*?[ \t]*" + re.escape(END) + r"[ \t]*\n?", re.S)


class JsoncError(ValueError):
    pass


def _skip(text, i):
    """Index of the next significant char at or after i (skips whitespace and comments)."""
    n = len(text)
    while i < n:
        if text[i] in " \t\r\n":
            i += 1
        elif text.startswith("//", i):
            while i < n and text[i] != "\n":
                i += 1
        elif text.startswith("/*", i):
            end = text.find("*/", i + 2)
            i = n if end < 0 else end + 2
        else:
            break
    return i


def _string_end(text, i):
    j = i + 1
    while j < len(text) and text[j] != '"':
        j += 2 if text[j] == "\\" else 1
    return j


def _value_end(text, i):
    """Index just past the JSON value that starts at i."""
    c = text[i]
    if c == '"':
        return _string_end(text, i) + 1
    if c in "{[":
        depth, j = 0, i
        while j < len(text):
            if text[j] == '"':
                j = _string_end(text, j)
            elif text.startswith("//", j) or text.startswith("/*", j):
                j = _skip(text, j) - 1
            elif text[j] in "{[":
                depth += 1
            elif text[j] in "}]":
                depth -= 1
                if depth == 0:
                    return j + 1
            j += 1
        raise JsoncError("unbalanced brackets")
    j = i
    while j < len(text) and text[j] not in ",}] \t\r\n/":
        j += 1
    return j


def _members(text, o):
    """Yield (key, value_start) for the members of the object whose `{` is at o."""
    i = _skip(text, o + 1)
    while i < len(text) and text[i] != "}":
        if text[i] != '"':
            raise JsoncError("expected a key")
        ke = _string_end(text, i)
        key = text[i + 1:ke]
        i = _skip(text, ke + 1)
        if text[i] != ":":
            raise JsoncError("expected ':'")
        vs = _skip(text, i + 1)
        yield key, vs
        i = _skip(text, _value_end(text, vs))
        if i < len(text) and text[i] == ",":
            i = _skip(text, i + 1)


def _indent_of(text, pos):
    line_start = text.rfind("\n", 0, pos) + 1
    return re.match(r"[ \t]*", text[line_start:])[0]  # type: ignore[index]  (always matches)


def remove_block(text):
    return _BLOCK.sub("", text)


def has_block(text):
    return "// >>> router-mux" in text


def insert_member(text, path, key, value_json):
    """Insert `"key": value_json` as the first member of the object at `path` (created when missing). Returns the new text."""
    text = remove_block(text)
    root = _skip(text, 0)
    if root >= len(text):
        text, root = "{\n}\n", 0
    if text[root] != "{":
        raise JsoncError("the file does not contain a JSON object")
    o, missing = root, list(path)
    while missing:
        found = None
        for k, vs in _members(text, o):
            if k == missing[0]:
                found = vs
                break
        if found is None:
            break
        if text[found] != "{":
            raise JsoncError(f"`{missing[0]}` exists but is not an object")
        o, missing = found, missing[1:]
    member = f'"{key}": {value_json}'
    for k in reversed(missing):
        member = f'"{k}": {{\n{member}\n}}'
    base = _indent_of(text, o) + "  "
    body = "\n".join(base + ln if ln else ln for ln in member.split("\n"))
    nonempty = text[_skip(text, o + 1)] != "}"
    tail = "" if text[o + 1:o + 2] in ("\n", "\r") else "\n"  # the closing comment must not swallow a `}` on the same line
    block = f"\n{base}{BEGIN}\n{body}{',' if nonempty else ''}\n{base}{END}{tail}"
    return text[:o + 1] + block + text[o + 1:]
