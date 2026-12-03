#!/usr/bin/env python3
"""Golden vectors for the Go core packages (effort, fast, router, secrets, config), produced by the Python reference.
Run: python3 internal/golden/gen_core.py > internal/golden/core.json   (ROUTER_MUX_PY = checkout of tag python-v0.1.1)"""
import copy, itertools, json, os, random, sys
sys.path.insert(0, os.environ["ROUTER_MUX_PY"])  # checkout of tag python-v0.1.1
from router_mux import config, effort, fast, router, secrets  # noqa

rnd = random.Random(7)
D = lambda o: json.dumps(o, separators=(",", ":"), ensure_ascii=False)
out = {}

# ---- parse_suffix
models = ["gpt-6", "gpt-6@high", "gpt-6@HIGH@fast", "gpt-6@fast@low", "a@b@high", "x@slow", "x@slow@fast", "p/m@xhigh@max", "p/m@", "@fast", "p/m@medium@medium", "m@none", "m@unknown@high", "m@high@unknown", "é@low", "a@fast@fast", ""]
out["parse_suffix"] = [{"in": m, "out": list(effort.parse_suffix(m))} for m in models]

# ---- strip_markers
U = lambda c: {"role": "user", "content": c}
bodies = [
    {"messages": [U("#low hi")]}, {"messages": [U("#LOW hi")]}, {"messages": [U("  #high\tx")]}, {"messages": [U("#high")]}, {"messages": [U("#highest x")]},
    {"messages": [U("#low a"), {"role": "assistant", "content": "ok"}, U("#high b")]}, {"messages": [U("#high a"), U("#low b")]},
    {"messages": [U([{"type": "text", "text": "#xhigh hi"}, {"type": "text", "text": "#low x"}])]},
    {"messages": [U([{"type": "image_url", "image_url": {"url": "u"}}, {"type": "text", "text": "#low hi"}])]},
    {"messages": [U([{"type": "text", "text": "plain"}, {"type": "text", "text": "#low hi"}])]},
    {"input": "#max do it"}, {"input": "no marker"}, {"messages": [], "input": "#low x"}, {"messages": "x", "input": "#low x"},
    {"input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "#medium go"}]}]},
    {"input": [{"type": "function_call_output", "role": "user", "output": "#low"}]},
    {"input": [{"role": "user", "content": "#none x"}]}, {"messages": [{"role": "system", "content": "#low x"}]},
    {"messages": [U("#high é")]}, {"messages": [U("#high_x")]}, {"messages": [U("#low\nnext")]}, {}, {"model": "m"},
]
rows = []
for b in bodies:
    c = copy.deepcopy(b); lvl = effort.strip_markers(c)
    rows.append({"in": b, "level": lvl, "out": c})
out["strip_markers"] = rows

# ---- clamp
rows = []
sups = [[], ["low", "medium", "high"], ["medium"], ["high", "max"], ["none", "low"], ["low", "bogus"], ["bogus"], ["xhigh"]]
for lv in effort.ORDER:
    for s in sups:
        rows.append({"level": lv, "sup": s, "out": effort.clamp(lv, s)})
out["clamp"] = rows

# ---- effort.resolve / apply
def mk_body(ep, client_val):
    if ep == "chat":
        b = {"model": "m", "messages": [U("hi")]}
        if client_val: b["reasoning_effort"] = client_val
    elif ep == "responses":
        b = {"model": "m", "input": "hi"}
        if client_val: b["reasoning"] = {"effort": client_val, "summary": "auto"}
    else:
        b = {"model": "m", "max_tokens": 5, "messages": [U("hi")]}
        if client_val: b["output_config"] = {"effort": client_val}
    return b

rows = []
cfgs = [{}, {"default": "medium"}, {"default": "low", "force": True}, {"clients": {"c1": "high"}}, {"models": {"p/m": "xhigh"}, "default": "low"}, {"clients": {"c1": "low"}, "default": "medium"}]
sts = [{}, {"default": "high"}, {"force": True, "default": "low"}, {"providers": {"p": "low"}}, {"clients": {"c1": "xhigh"}, "models": {"p/m": "none"}}]
pcs = [{}, {"efforts": []}, {"efforts": ["low", "medium", "high"]}, {"effort": "high", "effort_endpoints": ["chat"]}, {"effort": "medium", "effort_endpoints": ["responses", "messages"], "efforts": ["medium"]}]
hdrs = [{}, {"x-mux-effort": "HIGH"}, {"x-mux-effort": "bogus"}]
for ep in ("chat", "responses", "messages"):
    for cv in (None, "low", "max"):
        for cfg, st, pc, h, me in itertools.product(cfgs, sts, pcs, hdrs, (None, "low")):
            if rnd.random() > 0.12: continue
            b = mk_body(ep, cv)
            if rnd.random() < 0.25: b["messages" if ep != "responses" else "input"] = [U("#high go")] if ep != "responses" else "#low go"
            body = copy.deepcopy(b)
            lvl, src = effort.resolve(body, ep, h, me, provider="p", model="m", client="c1", cfg_effort=cfg, st_effort=st, provider_cfg=pc)
            rows.append({"body": b, "ep": ep, "headers": h, "model_effort": me, "cfg": cfg, "st": st, "pc": pc, "level": lvl, "source": src, "out": body})
out["effort_resolve"] = rows
rows = []
for ep in ("chat", "responses", "messages"):
    for style in ("param", "suffix"):
        for lvl in ("low", "max", "xhigh"):
            for src in (None, "config", "marker", "header", "suffix"):
                for model in ("m", "gemini-x-low", "gemini-x", "a/b-high"):
                    for extra in ({}, {"reasoning": {"summary": "auto"}}, {"reasoning": "weird"}):
                        b = {"model": model, **extra}
                        c = copy.deepcopy(b); effort.apply(c, ep, lvl, style, src)
                        rows.append({"body": b, "ep": ep, "level": lvl, "style": style, "src": src, "out": c})
out["effort_apply"] = rows

# ---- fast
rows = []
FC = [{}, {"clients": {"cd": False}}, {"default": True}, {"clients": {"cd": True}, "default": False}]
FS = [{}, {"default": False}, {"clients": {"cd": False}}, {"providers": {"p": True}}, {"clients": {"cd": None}}]
FP = [{}, {"fast": True}, {"fast": True, "fast_models": ["gpt-*", "cx/*"]}, {"fast": True, "fast_default": False}, {"fast": False, "fast_default": True}]
FH = [{}, {"x-mux-fast": "1"}, {"x-mux-fast": "off"}, {"x-mux-fast": "maybe"}, {"x-mux-fast": " TRUE "}]
for cfg, st, pc, h, mf, client in itertools.product(FC, FS, FP, FH, (None, True, False), ("cd", "other")):
    if rnd.random() > 0.25: continue
    r = fast.resolve(h, mf, provider="p", client=client, cfg_fast=cfg, st_fast=st, provider_cfg=pc)
    rows.append({"headers": h, "mf": mf, "client": client, "cfg": cfg, "st": st, "pc": pc, "out": r})
out["fast_resolve"] = rows
rows = []
for want in (None, True, False):
    for pc in FP:
        for model in ("gpt-6", "cx/gpt-6", "gemini"):
            for body in ({}, {"service_tier": "priority"}, {"service_tier": "fast"}, {"service_tier": "flex"}, {"service_tier": None}, {"service_tier": "auto", "x": 1}):
                c = copy.deepcopy(body); r = fast.apply(c, want, pc, model)
                rows.append({"body": body, "want": want, "pc": pc, "model": model, "ret": r, "out": c})
out["fast_apply"] = rows

# ---- router
class P:
    def __init__(self, names, fs): self.n, self.fs = names, fs
    def __contains__(self, k): return k in self.n
    def __getitem__(self, k): return type("X", (), {"cfg": {"fast_suffix": k in self.fs}})()
provs = ["al", "nr", "cl"]
aliases = {"claude-luna": "al/cx/gpt-6-luna", "luna-fast": "al/cx/gpt-6-luna@fast", "haiku": "cl/claude-haiku-5-5", "hi": "al/m@high", "chain": "haiku", "bad": "nope"}
mods = ["gpt-6", "al/gpt-6", "al/cx/gpt-6-fast", "nr/x-fast", "al/m@low", "al/m@high@fast", "claude-luna", "claude-luna@low", "luna-fast", "luna-fast@slow", "haiku", "haiku@max", "hi", "hi@low", "chain", "bad", "zz/foo", "al/", "al", "", "cl/claude-sonnet-5-5@xhigh@slow", "al/m-fast@slow", "x@fast", "al/a/b/c@medium"]
rows = []
for m, dflt in itertools.product(mods, ("al", "", "zz")):
    pp = P(provs, {"al"})
    r = router.resolve(m, aliases, pp, dflt or None)
    rows.append({"model": m, "default": dflt, "out": None if r is None else [r.provider, r.model, r.effort, r.fast, r.public]})
out["router"] = {"providers": provs, "fast_suffix": ["al"], "aliases": aliases, "rows": rows}

# ---- secrets
os.environ["GOLD_ENV"] = "val-1234"
texts = ["nothing here", "sk-" + "a" * 24, "sk-proj-" + "B" * 30 + " tail", "ghp_" + "x" * 36, "glpat-" + "y" * 20, "AKIA" + "Z" * 16, "xAKIA" + "Z" * 16, "xoxb-" + "1" * 12, "AIza" + "q" * 35,
         "-----BEGIN RSA PRIVATE KEY-----", "-----BEGIN PRIVATE KEY-----", "eyJ" + "a" * 12 + ".eyJ" + "b" * 12 + "." + "c" * 12, "mix sk-" + "k" * 22 + " and ghp_" + "z" * 31 + " end",
         "short sk-abc", "LITERALSECRET99 and again LITERALSECRET99", "é sk-" + "é"[:0] + "d" * 21, "gho_" + "1" * 30, "sk-ant-" + "9" * 25]
lits = [[], [["mykey", "LITERALSECRET99"]], [["k", "short"]], [["a", "LITERALSECRET99"], ["b", "sk-" + "a" * 24]]]
rows = []
for t in texts:
    for l in lits:
        for pat in (True, False):
            r = secrets.redact(t, l, pat); rows.append({"text": t, "lits": l, "pat": pat, "out": r[0], "hit": r[1]})
out["redact"] = rows
out["scan"] = [{"text": t, "out": secrets.scan(t)} for t in texts]
refs = ["", "plain", "env:GOLD_ENV", "env: GOLD_ENV ", "env:GOLD_MISSING", "cmd:echo hi", "cmd:echo 'a b'", "cmd:false", "cmd:", "file:/nonexistent/zzz", "key:/nonexistent/k#a.b", "x:y", "env:" + "L" * 70]
rows = []
for r in refs:
    for req in (True, False):
        try: v = secrets.resolve(r, required=req); e = None
        except secrets.SecretError as ex: v, e = None, str(ex)
        rows.append({"ref": r, "required": req, "val": v, "err": e})
out["resolve"] = rows
out["describe"] = [{"ref": r, "out": secrets.describe(r)} for r in refs]
out["is_ref"] = [{"in": r, "out": secrets.is_ref(r)} for r in refs]

# ---- config
P_ = '[providers.{n}]\nkind = "openai"\nbase_url = "{u}"\napi_key = "env:K"\n'
snips = [
    "", "[server]\nport = 0\n", "[server]\nport = 70000\n", '[server]\nport = "x"\n', '[server]\nhost = "0.0.0.0"\n', '[server]\nhost = "0.0.0.0"\nallow_remote = true\n',
    '[server]\nhost = "localhost"\n[auth]\nrequired = false\n', '[server]\nhost = "0.0.0.0"\nallow_remote = true\n[auth]\nrequired = false\n', '[auth]\nrequired = false\n[server]\nallow_remote = true\n',
    "[auth]\naccept_codex_login = true\n", "[auth]\naccept_codex_login = true\n[experimental]\naccept_risk = true\n", "[nope]\nx = 1\n[also]\ny = 2\n",
    P_.format(n="a", u="https://x.test/v1"), P_.format(n="A", u="https://x.test/v1"), P_.format(n="a", u="http://x.test/v1"), P_.format(n="a", u="http://127.0.0.1:1/v1"),
    P_.format(n="a", u="http://192.168.1.5/v1"), P_.format(n="a", u="http://0.0.0.0/v1"), P_.format(n="a", u="ftp://x"), P_.format(n="a", u=""), P_.format(n="a", u="http://[::1]:9/v1"),
    P_.format(n="a", u="http://x.test/v1") + "allow_insecure = true\n", '[providers.a]\nkind = "bogus"\n', '[providers.a]\nkind = "claude-oauth"\n', '[providers.a]\nkind = "claude-oauth"\naccept_risk = true\n',
    '[experimental]\naccept_risk = true\n[providers.a]\nkind = "zed"\n[providers.b]\nkind = "codex-login"\n', '[providers.a]\nkind = "anthropic"\n', '[providers.a]\nkind = "anthropic"\napi_key = "sk-literal"\n',
    '[providers.a]\nkind = "openai"\nbase_url = "http://localhost:1/v1"\n', '[providers.a]\nkind = "openai"\nbase_url = "http://localhost:1/v1"\nenabled = false\n', '[providers.a]\nkind = "bogus"\nenabled = false\n',
    P_.format(n="a", u="https://x/v1") + 'efforts = ["low", "ultra"]\neffort = "wild"\n', P_.format(n="a", u="https://x/v1") + 'efforts = [3]\n',
    '[providers]\na = 1\n', '[defaults]\nprovider = "nope"\n', P_.format(n="a", u="https://x/v1") + '[defaults]\nprovider = "a"\nmessages_provider = "a"\n',
    '[providers.c]\nkind = "anthropic"\n[defaults]\nmessages_provider = "c"\n', '[aliases]\nx = "noslash"\ny = "p/m"\nz = 3\n', "[aliases]\nq = \"a/b\"\n[providers.b]\nkind = \"openai\"\nbase_url = \"https://x/v1\"\n",
    '[providers.UPPER]\nkind = "openai"\nbase_url = "https://x/v1"\n[providers.good]\nkind = "openai"\nbase_url = "https://x/v1"\n', "[providers.zz]\nkind = \"openai\"\nbase_url = \"https://x/v1\"\n[providers.aa]\nkind = \"openai\"\nbase_url = \"https://x/v1\"\n",
    "not = toml = at all\n",
]
rows = []
for t in snips:
    try:
        c = config.parse(t); rows.append({"toml": t, "errors": c.errors, "warnings": c.warnings, "providers": list(c.providers), "aliases": list(c.aliases), "server": c.server, "auth": c.section("auth")})
    except config.ConfigError as e:
        rows.append({"toml": t, "parse_error": True})
out["config"] = rows
out["loopback"] = [{"host": h, "loop": config.is_loopback(h), "local": config.is_local_host(h)} for h in ["127.0.0.1", "localhost", "a.localhost", "::1", "[::1]", "0.0.0.0", "::", "10.1.2.3", "192.168.0.9", "172.16.0.1", "172.32.0.1", "169.254.1.1", "8.8.8.8", "example.com", "", "LOCALHOST", "fe80::1", "fd00::1"]]
json.dump(out, sys.stdout, ensure_ascii=False)
