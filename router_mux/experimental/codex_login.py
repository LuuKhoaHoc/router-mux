#!/usr/bin/env python3
"""EXPERIMENTAL. ChatGPT-plan Codex backend as a Responses-API upstream (provider kind "codex-login").

Uses the login that the Codex CLI keeps in ~/.codex/auth.json (re-read on every request).
The access token is NEVER refreshed here: a refresh rotates the refresh token and would log the
Codex CLI out. When the token has expired, run `codex` once (it refreshes the file) and retry.
Only the Responses API is supported natively; chat/completions goes through chat_bridge.
Not an official API: OpenAI may change or block it, and using a ChatGPT login this way may violate its terms.
"""
import base64, json, os, sys, time, urllib.error

from .. import upstream as pool

URL = "https://chatgpt.com/backend-api/codex/responses"
# The plan's model list, as the Codex CLI fetches it. client_version gates which models appear: keep it near the installed CLI.
MODELS_URL = "https://chatgpt.com/backend-api/codex/models?client_version=0.173.0"
AUTH = os.path.expanduser(os.environ.get("CODEX_AUTH_FILE", "~/.codex/auth.json"))  # a provider's auth_file overrides it (configure())


def configure(auth_file=None):
    global AUTH
    if auth_file:
        AUTH = os.path.expanduser(auth_file)
_DROP = ("max_output_tokens", "max_tokens", "temperature", "top_p", "user", "metadata")


def _exp(tok):
    try:
        seg = tok.split(".")[1]
        return json.loads(base64.urlsafe_b64decode(seg + "=" * (-len(seg) % 4))).get("exp", 0)
    except (IndexError, ValueError):
        return 0


def _creds():
    with open(AUTH) as f:
        t = json.load(f)["tokens"]
    if _exp(t["access_token"]) < time.time() + 60:
        raise RuntimeError("openai-codex token expired: run `codex` once to refresh ~/.codex/auth.json")
    return t["access_token"], t["account_id"]


def is_login_token(tok):
    """True when tok is the current ChatGPT access token of the Codex login.

    Codex sends it instead of the provider key once the provider has requires_openai_auth = true (needed for
    the desktop app to see the ChatGPT account). Compared in constant time; never logged."""
    import hmac
    if not tok:
        return False
    try:
        with open(AUTH) as f:
            cur = json.load(f)["tokens"]["access_token"]
    except (OSError, KeyError, ValueError, TypeError):
        return False
    return hmac.compare_digest(tok.encode(), cur.encode())


def models():
    """Visible models of the signed-in ChatGPT plan (full catalog entries, same schema as Codex's model catalog)."""
    import urllib.request
    token, account = _creds()
    req = urllib.request.Request(MODELS_URL, headers={
        "Authorization": f"Bearer {token}", "chatgpt-account-id": account, "originator": "codex_cli_rs",
        "User-Agent": "codex_cli_rs/0.173.0"})
    with urllib.request.urlopen(req, timeout=30) as r:
        data = json.load(r)
    return [m for m in data.get("models", []) if isinstance(m, dict) and m.get("visibility") == "list"]


def _err(handler, code, msg):
    print(f"[mux] openai-codex error {code}: {msg[:400]}", file=sys.stderr, flush=True)
    body = json.dumps({"error": {"message": msg, "type": "upstream_error"}}).encode()
    handler.send_response(code); handler.send_header("Content-Type", "application/json"); handler.end_headers()
    handler.wfile.write(body)


def stream(j, handler):
    j = dict(j)
    j["model"] = j["model"].removeprefix("openai-codex/")
    want_stream = j.get("stream", False)
    for k in _DROP:
        j.pop(k, None)
    j.update(stream=True, store=False)
    j.setdefault("instructions", "You are a helpful assistant.")
    try:
        token, account = _creds()
    except (OSError, KeyError, ValueError, RuntimeError) as e:
        return _err(handler, 401, f"[route_openai] {e}")
    headers = {
        "Authorization": f"Bearer {token}", "chatgpt-account-id": account, "originator": "codex_cli_rs",
        "OpenAI-Beta": "responses=experimental", "Content-Type": "application/json",
        "Accept": "text/event-stream", "User-Agent": "codex_cli_rs/0.1",
    }
    try:
        r = pool.open(URL, json.dumps(j).encode(), headers)
    except urllib.error.HTTPError as e:
        return _err(handler, e.code, f"[route_openai] upstream {e.code}: {e.read()[:500].decode('utf-8', 'replace')}")
    except OSError as e:
        return _err(handler, 502, f"[route_openai] {type(e).__name__}: {e}")
    if want_stream:
        handler.send_response(200); handler.send_header("Content-Type", "text/event-stream"); handler.end_headers()
        while chunk := r.read1(65536):
            handler.wfile.write(chunk); handler.wfile.flush()
        return
    final = None
    for line in r:
        line = line.decode("utf-8", "replace").strip()
        if line.startswith("data:") and '"response.completed"' in line:
            final = json.loads(line[5:]).get("response")
    if final is None:
        return _err(handler, 502, "[route_openai] stream ended without response.completed")
    body = json.dumps(final).encode()
    handler.send_response(200); handler.send_header("Content-Type", "application/json"); handler.end_headers()
    handler.wfile.write(body)
