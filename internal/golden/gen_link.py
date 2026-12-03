"""Golden vectors for jsonedit / difflib / link / discover / fileformats, produced by the Python reference."""
import json, os, random, shutil, sys, tempfile
from pathlib import Path
sys.path.insert(0, os.environ["ROUTER_MUX_PY"])  # checkout of tag python-v0.1.1
from router_mux import discover, fileformats, jsonedit, link  # noqa: E402
import difflib  # noqa: E402

out = {}

# ---- difflib
rnd = random.Random(7)
def lines(n, vocab):
    return [f"{rnd.choice(vocab)}\n" for _ in range(n)]
cases = []
for n, vocab in [(0, 3), (1, 3), (5, 4), (12, 6), (30, 8), (60, 5), (120, 40), (250, 6), (260, 200), (400, 12)]:
    for _ in range(4):
        a = lines(n, [f"line{i}" for i in range(vocab)])
        b = list(a)
        for _ in range(rnd.randint(0, max(1, n // 5))):
            op = rnd.choice("idr")
            if op == "i": b.insert(rnd.randint(0, len(b)), f"new{rnd.randint(0,9)}\n")
            elif op == "d" and b: b.pop(rnd.randrange(len(b)))
            elif b: b[rnd.randrange(len(b))] = f"chg{rnd.randint(0,9)}\n"
        if rnd.random() < .3 and b: b[-1] = b[-1].rstrip("\n")
        cases.append({"a": "".join(a), "b": "".join(b), "name": "f.txt", "out": "".join(difflib.unified_diff(a, b, "a/f.txt", "b/f.txt"))})
cases += [{"a": "x", "b": "x", "name": "same", "out": ""}, {"a": "", "b": "a\nb\n", "name": "n", "out": "".join(difflib.unified_diff([], ["a\n", "b\n"], "a/n", "b/n"))},
          {"a": "a\r\nb\r\n", "b": "a\r\nc\r\n", "name": "crlf", "out": "".join(difflib.unified_diff("a\r\nb\r\n".splitlines(True), "a\r\nc\r\n".splitlines(True), "a/crlf", "b/crlf"))}]
out["difflib"] = cases

# ---- strip_jsonc / jsonedit
SJ = ['{"a": 1, // c\n "b": [1,2,],}', '/* x */ {"u": "// not a comment", "v": "a\\"b" /* y */}', '{"a": "x,}"}', "{\"a\": [1, 2 , \n ]\n}", "// only\n", '{"k": "\\\\" , }', "{ /* open", "{\"é\": \"ü\", }"]
out["strip_jsonc"] = [{"in": s, "out": fileformats.strip_jsonc(s)} for s in SJ]

IM = [
    ("{}", ["provider"], "router-mux", '{\n  "a": 1\n}'), ("", ["provider"], "router-mux", "1"), ("  \n// c\n", ["a", "b"], "k", '"v"'),
    ('{"provider": {}}', ["provider"], "k", "{}"), ('{\n  "provider": {\n    "x": {}\n  }\n}\n', ["provider"], "k", '{\n  "n": 1\n}'),
    ('{\r\n  "a": 1\r\n}\r\n', ["a"], "k", "1"), ('{"provider": 1}', ["provider"], "k", "1"), ("[1]", ["a"], "k", "1"), ('{"a": [1, {"b": 2}], "provider": {"z": "}"}}', ["provider"], "k", "2"),
    ('{ // c\n "a": 1 }', ["a2"], "k", "1"), ('{"language_models": {"openai_compatible": {"q": {}}}}', ["language_models", "openai_compatible"], "router-mux", '{\n  "api_url": "u"\n}'),
    ('{"language_models": {}}', ["language_models", "openai_compatible"], "router-mux", "{}"), ('\t{\n\t"a": {\n\t\t"b": 1\n\t}\n}', ["a"], "k", "1"),
    ('{"a": "é", "b": /* c */ {}}', ["b"], "k", '"é"'), ('{"a": 1,}', ["a", "b"], "k", "1"), ('{"a": {"b": {"c": {}}}}', ["a", "b", "c"], "k", "[]"),
    ('{"a": 1', ["a"], "k", "1"), ('{"a" 1}', ["a"], "k", "1"), ('{1: 2}', ["a"], "k", "1"), ('{"a": {"x": 1\n', ["a"], "k", "1"),
    ('{"provider": {\n  // >>> router-mux (managed by `router-mux link`; remove with `router-mux unlink`)\n  "router-mux": {},\n  // <<< router-mux\n  "a": 1\n}}', ["provider"], "router-mux", "{}"),
]
res = []
for text, path, key, val in IM:
    try: r = {"text": jsonedit.insert_member(text, path, key, val)}
    except jsonedit.JsoncError as e: r = {"error": str(e)}
    res.append({"in": text, "path": path, "key": key, "val": val, **r, "removed": jsonedit.remove_block(text), "has": jsonedit.has_block(text)})
out["insert_member"] = res

# ---- link
TOKEN, BASE = "tok-é-123", "http://127.0.0.1:18780/v1"
def scen(harness, files, env=False, models=("m-1", "m-2"), base=BASE, relink=True):
    return {"harness": harness, "files": files, "env": env, "models": list(models), "base": base, "relink": relink}
L = []
F = {"codex": ".codex/config.toml", "omp": ".omp/agent/models.yml", "opencode": ".config/opencode/opencode.jsonc", "opencode-json": ".config/opencode/opencode.json", "zed": ".config/zed/settings.json", "claude-code": ".claude/settings.json"}
def add(h, content, key=None, **kw):
    L.append(scen(h, {F[key or h]: content}, **kw))
for c in (None, "", 'model = "x"\n', 'model = "x"', 'model = "x"\n\n', '[a]\nk = 1\n\n[b]\nk = 2\n', '[model_providers.router-mux]\nname = "x"\n', '[model_providers."router-mux"]\nname = "x"\n', "# é\r\nx = 1\r\n"):
    for env in (False, True): add("codex", c, env=env)
add("codex", 'a = 1\n\n' + link.HASH_BEGIN + '\n[model_providers.router-mux]\nname = "old"\n' + link.HASH_END + '\n\nb = 2\n')
add("codex", None, base="http://h:1/v1/")
for c in (None, "providers:\n  a:\n    baseUrl: x\n", "foo: 1\n", "foo: 1", "providers: {}\n", "providers:\n", "  router-mux:\n    x: 1\n", "providers:   \n  b: 1\nz: 2\n"):
    add("omp", c)
for c in (None, "{}", "{\n}\n", '// c\n{\n  // x\n  "provider": {\n    "a": {}\n  }\n}\n', '{"theme": "x"}', '{"provider": {}}', '{"provider": {"router-mux": {}}}', '{"provider": 1}', "[1]", '{"a": 1', '{\r\n  "a": 1\r\n}\r\n', "   "):
    add("opencode", c)
    add("opencode", c, env=True, models=())
add("opencode", '{"a": 1}', key="opencode-json")
L.append(scen("opencode", {F["opencode"]: '{"a": 2}', F["opencode-json"]: '{"a": 1}'}))
for c in (None, '{\n  "theme": "x"\n}\n', '{"language_models": {}}', '{"language_models": {"openai_compatible": {"o": {"api_url": "u"}}}}', '{"language_models": {"openai_compatible": {"router-mux": {}}}}', '{"language_models": 5}'):
    add("zed", c)
add("zed", None, models=("mô-hình", "m\u2603", "😀"))
add("zed", None, models=())
for c in (None, "{}", "", '{"env": {"FOO": "1"}}', '{"env": {"ANTHROPIC_BASE_URL": "https://old", "ANTHROPIC_AUTH_TOKEN": "t", "K": 1}, "model": "x"}', '{"env": {"ANTHROPIC_BASE_URL": "https://old"}}', '{"a": "é\\n", "list": [], "o": {}, "n": 1.5, "t": true, "z": null}', "// c\n{}", '{"env": {}}'):
    add("claude-code", c)
L.append({"harness": "unknown", "files": {}, "env": False, "models": [], "base": BASE, "relink": False})

def home_dump(home):
    d = {}
    for p in sorted(Path(home).rglob("*")):
        if p.is_file():
            with open(p, encoding="utf-8", newline="") as f: d[str(p.relative_to(home))] = f.read()
    return d

res = []
for s in L:
    tmp = Path(tempfile.mkdtemp()); home = tmp / "home"; home.mkdir(); xdg = tmp / "xdg"
    os.environ["XDG_CONFIG_HOME"] = str(xdg)
    for rel, content in s["files"].items():
        if content is not None:
            p = home / rel; p.parent.mkdir(parents=True, exist_ok=True); p.write_text(content, encoding="utf-8", newline="")
    steps = []
    def run(kind):
        try:
            plan = link.plan_link(s["harness"], home=home, base_url=s["base"], token=TOKEN, env=s["env"], models=s["models"]) if kind != "unlink" else link.plan_unlink(s["harness"], home=home)
        except link.LinkError as e:
            steps.append({"kind": kind, "error": str(e).replace(str(home), "<HOME>")}); return None
        bak = link.apply(plan, linking=(kind != "unlink"))
        files = {k: v for k, v in home_dump(home).items()}
        reg = (xdg / "router-mux" / "links.json")
        steps.append({"kind": kind, "path": str(plan.path.relative_to(home)), "old": plan.old, "new": plan.new, "notes": plan.notes, "created": plan.created, "changed": plan.changed,
                      "diff": plan.diff(), "registry": plan.registry, "backup": bool(bak), "files": files, "links": reg.read_text() if reg.exists() else None})
        return plan
    p = run("link")
    if p and s["relink"]:
        run("relink")
    if p: run("unlink")
    for st in steps:
        for k in ("old", "new", "diff", "links", "error"):
            if isinstance(st.get(k), str): st[k] = st[k].replace(str(home), "<HOME>")
        if st.get("files"): st["files"] = {k: v.replace(str(home), "<HOME>") for k, v in st["files"].items()}
    res.append({"scenario": s, "steps": steps}); shutil.rmtree(tmp, ignore_errors=True)
out["link"] = res

# ---- discover
def D(files, env=None, existing=(), sources=None, port=18780):
    return {"files": files, "env": env or {}, "existing": list(existing), "sources": sources, "port": port}
DS = [
    D({".codex/config.toml": 'model = "x"\n[model_providers.zeta]\nbase_url = "https://z.example/v1"\nenv_key = "ZETA_KEY"\nwire_api = "responses"\n[model_providers.alpha]\nbase_url = "https://a.example/v1/"\nexperimental_bearer_token = "sekrit"\n[model_providers.nourl]\nname = "x"\n[model_providers.Mid]\nbase_url = "https://m.example"\n', ".codex/auth.json": "{}"}),
    D({".config/opencode/opencode.jsonc": '// c\n{"provider": {"an": {"npm": "@ai-sdk/anthropic", "options": {"baseURL": "https://an.example", "apiKey": "{env:AN_KEY}"}, "models": {"b": {}, "a": {}}},\n "file": {"options": {"baseUrl": "https://f.example/v1", "apiKey": "{file:~/k.txt}"}}, "lit": {"options": {"baseURL": "https://l.example/v1", "apiKey": "abc"}}, "dollar": {"options": {"baseURL": "https://d.example/v1", "apiKey": "${D_KEY}"}}, "bang": {"options": {"baseURL": "https://b.example/v1", "apiKey": "!pass show x"}}, "none": {}}}', ".config/opencode/opencode.json": '{"provider": {"dup": {"options": {"baseURL": "https://f.example/v1/"}, "models": {"m": {}}}}}'}),
    D({".omp/agent/models.yml": "providers:\n  one:\n    baseUrl: https://o.example/v1\n    api: anthropic-messages\n    apiKey: OMP_KEY\n    models:\n      - id: m1\n      - {id: m2}\n  two:\n    baseUrl: https://t.example/v1\n    apiKey: lit-key\n  three:\n    x: 1\n"}),
    D({".config/zed/settings.json": '{"language_models": {"openai_compatible": {"My Prov": {"api_url": "https://zed.example/v1", "available_models": [{"name": "zm"}, {"name": "zn"}]}}, "openai": {"api_url": "https://zo.example/v1"}, "anthropic": {"api_url": "https://za.example"}}}'}),
    D({".hermes/config.yaml": "providers:\n  aleam:\n    base_url: https://aleam.example/v1\n    key_env: ALEAM_KEY\n    models:\n      x: {}\n      y: {}\n  other:\n    api: https://other.example/v1\n    api_key: ${OTHER}\n  bad: 5\ncustom_providers:\n  - name: Cust One\n    base_url: https://c.example/v1\n    api_key: literal\n  - base_url: https://nameless.example/v1\n"}),
    D({".claude/settings.json": '{"env": {"ANTHROPIC_BASE_URL": "https://c.example", "ANTHROPIC_AUTH_TOKEN": "t"}}', ".claude/.credentials.json": "{}"}),
    D({".claude/settings.json": '{"env": {"ANTHROPIC_BASE_URL": "https://c.example", "ANTHROPIC_API_KEY": "k"}}'}),
    D({}, env={"OPENAI_API_KEY": "x", "ANTHROPIC_API_KEY": "y", "GEMINI_API_KEY": "g", "GOOGLE_API_KEY": "g2", "GROQ_API_KEY": "q", "OPENAI_BASE_URL": "https://proxy.example/v1", "ANTHROPIC_BASE_URL": "https://aproxy.example"}),
    D({".codex/config.toml": '[model_providers.me]\nbase_url = "http://127.0.0.1:18780/v1"\n[model_providers.me2]\nbase_url = "http://localhost:18780"\n[model_providers.other]\nbase_url = "http://localhost:9999/v1"\n'}),
    D({".codex/config.toml": '[model_providers.openai]\nbase_url = "https://x.example/v1"\n'}, env={"OPENAI_API_KEY": "k"}, existing=["openai", "openai-codex", "openai-env"]),
    D({".codex/config.toml": '[model_providers.a]\nbase_url = "https://x.example/v1"\n', ".config/opencode/opencode.json": '{"provider": {"a": {"options": {"baseURL": "https://y.example/v1"}}, "b": {"options": {"baseURL": "https://z.example"}}}}', ".config/zed/settings.json": '{"language_models": {"openai_compatible": {"a": {"api_url": "https://w.example"}}}}'}, existing=["a"]),
    D({".codex/config.toml": '[model_providers.a]\nbase_url = "https://x.example/v1"\n', ".config/zed/settings.json": '{"language_models": {"openai_compatible": {"a": {"api_url": "https://x.example/v1/"}}}}'}, env={"OPENAI_API_KEY": "k"}),
    D({".codex/config.toml": '[model_providers.a]\nbase_url = "https://x.example/v1"\n'}, env={"OPENAI_API_KEY": "k"}, sources=["env"]),
    D({".codex/config.toml": "not [valid toml", ".config/zed/settings.json": "{bad"}),
]
res = []
for s in DS:
    tmp = Path(tempfile.mkdtemp()); home = tmp / "home"; home.mkdir()
    for rel, content in s["files"].items():
        p = home / rel; p.parent.mkdir(parents=True, exist_ok=True); p.write_text(content, encoding="utf-8")
    cands, skipped, warn = discover.discover(home=home, env=s["env"], mux_port=s["port"], probe=False, sources=s["sources"], existing=s["existing"])
    fix = lambda x: x.replace(str(home), "<HOME>") if isinstance(x, str) else x
    cd = lambda c: {"name": c.name, "kind": c.kind, "base_url": c.base_url or "", "api_key": fix(c.api_key), "source": c.source, "models": [m or "" for m in c.models], "notes": c.notes, "experimental": c.experimental}
    res.append({"scenario": s, "candidates": [cd(c) for c in cands], "skipped": [{"c": cd(c), "why": r} for c, r in skipped], "warnings": [fix(w) for w in warn], "render": [fix(discover.render(c)) for c in cands]})
    shutil.rmtree(tmp, ignore_errors=True)
out["discover"] = res
out["slug"] = [{"in": s, "out": discover.slug(s)} for s in ["Hello World", "  --x--  ", "", "A" * 60, "é-ü", "a.b_c-d", "..x.."]]
out["is_mux"] = [{"url": u, "port": p, "out": discover.is_mux(u, p)} for u, p in [("http://127.0.0.1:18780/v1", 18780), ("http://localhost/v1", 80), ("https://localhost:443", 443), ("http://[::1]:18780", 18780), ("http://0.0.0.0:18780", 18780), ("http://x.example:18780", 18780), ("", 18780), ("junk", 18780)]]
out["norm_url"] = [{"in": u, "out": discover.norm_url(u)} for u in ["HTTPS://X.com/V1/", " http://a/v1 ", "", "http://a/v1/v1"]]
json.dump(out, sys.stdout, ensure_ascii=False)
