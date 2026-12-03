#!/usr/bin/env python3
"""Black-box A/B of the command line: run the same command sequence with the Python reference and the Go binary in isolated
HOME / ROUTER_MUX_HOME directories, and compare exit code, stdout, stderr and the files left behind (tokens masked)."""
import argparse, os, re, shutil, subprocess, sys, tempfile
from pathlib import Path

CONFIG = """[server]
port = 18799

[providers.al]
kind = "openai"
base_url = "https://aleam.example/v1"
api_key = "env:AL_KEY"
fast = true

[providers.cl]
kind = "anthropic"
api_key = "file:~/keys/anthropic.txt"

[providers.zz]
kind = "zed"
enabled = false

[providers.loc]
kind = "openai"
base_url = "http://127.0.0.1:11434/v1"

[effort]
default = "medium"

[effort.clients]
codex = "high"
"""
SEQ = [
    ["--version"], [], ["nope"], ["init"], ["init"], ["token"], ["token", "--rotate"], ["providers"], ["doctor"], ["doctor", "--online"],
    ["discover", "--no-probe", "--source", "env"], ["discover", "--no-probe", "--source", "env", "--write"], ["discover", "--no-probe", "--source", "env"], ["providers"],
    ["link", "codex"], ["link", "codex", "--apply"], ["link", "codex", "--apply"], ["link", "codex", "--env"], ["unlink", "codex", "--apply"], ["unlink", "claude-code"],
    ["link", "claude-code", "--apply"], ["link", "claude-code"], ["unlink", "claude-code", "--apply"], ["link", "all"], ["link", "nope"], ["link"],
    ["effort"], ["effort", "set", "high"], ["effort", "set", "bogus"], ["effort", "set", "low", "--client", "codex"], ["effort", "set", "max", "--provider", "al"], ["effort", "force", "on"], ["effort", "clear"],
    ["effort", "clear", "--client", "codex"], ["effort", "--client", "codex"], ["fast"], ["fast", "on"], ["fast", "off", "--provider", "al"], ["fast", "auto"], ["fast", "bogus"],
    ["stats"], ["stats", "--since", "7d", "--by", "model"], ["stats", "--by", "bogus"], ["models"], ["service", "bogus"], ["init", "--force"], ["--config", "/nonexistent.toml", "providers"],
]


def mask(s, env):
    s = s.replace(env["HOME"], "<HOME>").replace(env["ROUTER_MUX_HOME"], "<RM>")
    return re.sub(r"[A-Za-z0-9_-]{43}", "<TOK>", s)


def tree(root):
    d = {}
    for p in sorted(Path(root).rglob("*")):
        if p.is_file() and p.name not in ("token", "token.bak"):
            d[str(p.relative_to(root))] = (mask(p.read_text(errors="replace"), ENV), oct(p.stat().st_mode & 0o777))
    return d


def run_all(cmd, cwd):
    global ENV
    tmp = Path(tempfile.mkdtemp(prefix="rm-cli-"))
    home, rm = tmp / "home", tmp / "rm"
    (home / "keys").mkdir(parents=True); rm.mkdir()
    (home / "keys" / "anthropic.txt").write_text("sk-ant-test\n")
    (home / ".codex").mkdir()
    ENV = {"HOME": str(home), "ROUTER_MUX_HOME": str(rm), "PATH": os.environ["PATH"], "OPENAI_API_KEY": "sk-x", "OPENAI_BASE_URL": "https://proxy.example/v1", "AL_KEY": "k", "LANG": "C.UTF-8"}
    out = []
    for i, a in enumerate(SEQ):
        if i == 4:  # config written after the first init, like a user editing it
            pass
        r = subprocess.run(cmd + a, cwd=cwd, env=ENV, capture_output=True, text=True, timeout=60)
        so, se = mask(r.stdout, ENV).replace("0.1.0", "<VER>").replace("0.2.0", "<VER>"), mask(r.stderr, ENV)
        if r.returncode == 2 and "error:" in se:  # argparse prints a usage banner first; compare the error line only
            se = se.strip().splitlines()[-1]
        if a == ["models"]:  # the Python CLI dies with a traceback when the mux is down; the Go one reports an error
            se = "<error>" if r.returncode else se
        out.append((a, r.returncode, so, se))
        if a == ["init"] and i == 3:
            (rm / "config.toml").write_text(CONFIG)
    res = {"steps": out, "tree": tree(tmp), "env": dict(ENV)}
    shutil.rmtree(tmp, ignore_errors=True)
    return res


def main():
    ap = argparse.ArgumentParser(); ap.add_argument("--py", required=True); ap.add_argument("--py-cwd", required=True); ap.add_argument("--go", required=True)
    a = ap.parse_args()
    x, y = run_all(a.py.split(), a.py_cwd), run_all([os.path.abspath(a.go)], ".")
    bad = 0
    for sx, sy in zip(x["steps"], y["steps"]):
        if sx != sy:
            bad += 1
            print("DIFF", sx[0])
            for n, ix, iy in (("rc", sx[1], sy[1]), ("stdout", sx[2], sy[2]), ("stderr", sx[3], sy[3])):
                if ix != iy: print(f"  {n}:\n    py={ix!r}\n    go={iy!r}")
    for k in sorted(set(x["tree"]) | set(y["tree"])):
        if x["tree"].get(k) != y["tree"].get(k):
            bad += 1
            print("DIFF file", k, "\n    py=", repr(x["tree"].get(k))[:600], "\n    go=", repr(y["tree"].get(k))[:600])
    print(f"\n{len(SEQ) - sum(1 for s, t in zip(x['steps'], y['steps']) if s != t)}/{len(SEQ)} commands identical, files {'identical' if not any(x['tree'].get(k) != y['tree'].get(k) for k in set(x['tree']) | set(y['tree'])) else 'DIFFER'}")
    sys.exit(1 if bad else 0)


main()
