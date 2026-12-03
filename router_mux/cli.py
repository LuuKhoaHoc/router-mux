"""router-mux command line."""
import argparse
import json
import os
import secrets as pysecrets
import shutil
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

from . import __version__, config as config_mod, discover as discover_mod, effort as effort_mod, ledger, link as link_mod, paths, secrets, state
from .template import TEMPLATE


def out(*a):
    print(*a)


def err(*a):
    print(*a, file=sys.stderr)


def _cfg(args):
    return config_mod.load(getattr(args, "config", None))


def _need_cfg(args):
    cfg = _cfg(args)
    if cfg.errors:
        for e in cfg.errors:
            err(f"error: {e}")
        raise SystemExit(2)
    return cfg


def _token(cfg=None):
    cfg = cfg or config_mod.load()
    tf = (cfg.section("auth").get("token_file") or str(paths.token_file()))
    try:
        return Path(os.path.expanduser(tf)).read_text(encoding="utf-8").strip()
    except OSError:
        return os.environ.get("ROUTER_MUX_TOKEN", "")


def _url(cfg):
    s = cfg.server
    host = "127.0.0.1" if s["host"] in ("0.0.0.0", "::") else s["host"]
    return f"http://{host}:{s['port']}/v1"


def _get(cfg, path, timeout=5):
    req = urllib.request.Request(_url(cfg).removesuffix("/v1") + path, headers={"Authorization": f"Bearer {_token(cfg)}", "User-Agent": "router-mux"})
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.load(r)


# -- commands ---------------------------------------------------------------------------------------------------------
def cmd_init(args):
    paths.config_dir().mkdir(parents=True, exist_ok=True)
    cf = paths.config_file()
    if cf.exists() and not args.force:
        out(f"config exists: {cf} (kept)")
    else:
        paths.write_private(cf, TEMPLATE)
        out(f"wrote {cf}")
    tf = paths.token_file()
    if tf.exists() and not args.force:
        out(f"token exists: {tf} (kept)")
    else:
        paths.write_private(tf, pysecrets.token_urlsafe(32) + "\n")
        out(f"wrote {tf} (mode 600). Clients send it as the API key: `router-mux token` prints it")
    out("\nnext:\n  router-mux discover --write     add the providers found on this machine\n"
        "  router-mux doctor               check the setup\n  router-mux serve                start the mux (or: router-mux service install)\n"
        "  router-mux link codex           plug it into a tool (diff first, then --apply)")


def cmd_token(args):
    tf = paths.token_file()
    if args.rotate:
        paths.write_private(tf, pysecrets.token_urlsafe(32) + "\n")
        err(f"rotated {tf}: update the tools that hold the old token (router-mux link <tool> --apply)")
    out(_token())


def cmd_serve(args):
    cfg = _cfg(args)
    overridden = bool(args.host or args.port)
    if args.host:
        cfg.raw.setdefault("server", {})["host"] = args.host
    if args.port:
        cfg.raw.setdefault("server", {})["port"] = args.port
    if overridden:
        cfg.errors, cfg.warnings = config_mod.validate(cfg.raw)
    if cfg.errors:
        for e in cfg.errors:
            err(f"error: {e}")
        return 2
    if cfg.section("auth").get("required", True) and not _token(cfg):
        err("error: no token: run `router-mux init` first")
        return 2
    for w in cfg.warnings:
        err(f"warn: {w}")
    from .server import App, make_server
    app = App(cfg=cfg if overridden else None, cfg_path=cfg.path)
    srv = make_server(app)
    host, port = srv.server_address[:2]
    err(f"router-mux {__version__} on http://{host}:{port}/v1  providers: {', '.join(app.providers) or '(none)'}")
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        srv.server_close()


def cmd_doctor(args):
    cfg = _cfg(args)
    bad = 0

    def line(ok, msg):
        nonlocal bad
        bad += 0 if ok in (True, None) else 1
        out(f"{'ok  ' if ok is True else 'warn' if ok is None else 'FAIL'}  {msg}")
    line(cfg.path.exists(), f"config {cfg.path}")
    for e in cfg.errors:
        line(False, e)
    for w in cfg.warnings:
        line(None, w)
    tf = paths.token_file()
    if tf.exists():
        mode = tf.stat().st_mode & 0o777 if os.name != "nt" else 0o600
        line(mode & 0o077 == 0, f"token file {tf} mode {oct(mode)[2:]}" + ("" if mode & 0o077 == 0 else " (should be 600)"))
    else:
        line(False if cfg.section("auth").get("required", True) else None, f"no token file {tf}: run `router-mux init`")
    for name, p in cfg.providers.items():
        if p.get("enabled", True) is False:
            line(None, f"provider {name}: disabled")
            continue
        ref = p.get("api_key", "")
        if p.get("kind") in ("openai", "anthropic") and ref:
            try:
                secrets.resolve(ref)
                line(True, f"provider {name} ({p['kind']}): key {secrets.describe(ref)} resolves")
            except secrets.SecretError as e:
                line(False, f"provider {name}: {e}")
        else:
            line(True if p.get("kind") not in ("openai", "anthropic") else None, f"provider {name} ({p.get('kind')})" + (" EXPERIMENTAL, personal login" if p.get("kind") in config_mod.EXPERIMENTAL else ""))
    if not cfg.providers:
        line(None, "no providers yet: router-mux discover --write")
    try:
        _get(cfg, "/healthz")
        line(True, f"mux is running at {_url(cfg)}")
        if args.online:
            for n, k in _get(cfg, "/v1/mux/status")["providers"].items():
                line(True, f"mux knows provider {n} ({k})")
            data = _get(cfg, "/v1/models", 20)["data"]
            line(bool(data) or None, f"/v1/models lists {len(data)} models")
    except Exception as e:
        line(None, f"mux is not running at {_url(cfg)} ({type(e).__name__})")
    return 1 if bad else 0


def cmd_providers(args):
    cfg = _need_cfg(args)
    for name, p in cfg.providers.items():
        flags = [f"kind={p.get('kind')}"] + ([f"url={p['base_url']}"] if p.get("base_url") else []) + (["disabled"] if p.get("enabled", True) is False else [])
        flags += ["fast"] if p.get("fast") else []
        out(f"{name:16} " + " ".join(flags) + (f"  key={secrets.describe(p['api_key'])}" if p.get("api_key") else ""))


def cmd_models(args):
    cfg = _need_cfg(args)
    for m in _get(cfg, "/v1/models", 30)["data"]:
        if not args.provider or m["id"].startswith(args.provider + "/"):
            out(m["id"])


def cmd_discover(args):
    cfg = _cfg(args)
    existing = set(cfg.providers)
    cands, skipped, warns = discover_mod.discover(mux_port=cfg.server["port"], probe=not args.no_probe, sources=args.source or None, existing=existing)
    new = [c for c in cands if not any(discover_mod.norm_url(c.base_url) == discover_mod.norm_url(p.get("base_url")) and c.kind == p.get("kind") and c.base_url for p in cfg.providers.values())]
    for w in warns:
        err(f"warn: {w}")
    for c, why in skipped:
        out(f"skip   {c.name:14} {c.source:11} {why}")
    if not new:
        out("nothing new found")
        return 0
    for c in new:
        keyinfo = f"key={c.api_key}" if c.api_key else "no key"
        extra = f"  [{'; '.join(c.notes)}]" if c.notes else ""
        out(f"found  {c.name:14} {c.source:11} {c.kind:12} {c.base_url or '-':44} {keyinfo}{' EXPERIMENTAL' if c.experimental else ''}{extra}")
    if not args.write:
        out("\nnothing written: add --write to append these to the config (keys stay references, never copied)")
        return 0
    cf = cfg.path or paths.config_file()
    text = cf.read_text(encoding="utf-8") if cf.exists() else TEMPLATE
    add = "\n# ---- added by `router-mux discover` ----\n" + "\n".join(discover_mod.render(c) for c in new)
    paths.write_private(cf, text.rstrip("\n") + "\n" + add)
    out(f"\nappended {len(new)} providers to {cf}")
    later = config_mod.load(cf)
    for e in later.errors:
        err(f"error: {e}")
    return 1 if later.errors else 0


def cmd_link(args):
    cfg = _cfg(args)
    token = _token(cfg)
    if not token:
        err("error: no token: run `router-mux init` first")
        return 2
    tools = list(link_mod.HARNESSES) if args.tool == "all" else [args.tool]
    rc = 0
    for t in tools:
        try:
            if args.undo:
                plan = link_mod.plan_unlink(t)
            else:
                plan = link_mod.plan_link(t, base_url=_url(cfg), token=token, env=args.env)
        except link_mod.LinkError as e:
            err(f"{t}: {e}")
            rc = 1
            continue
        if args.tool == "all" and not plan.path.parent.exists() and not args.undo:
            out(f"{t}: not installed ({plan.path.parent} missing), skipped")
            continue
        out(f"== {t}: {plan.path}")
        if not plan.changed:
            out("   nothing to change")
            continue
        out(plan.diff().replace(token, "<token>") if token else plan.diff())
        if args.apply:
            bak = link_mod.apply(plan, linking=not args.undo)
            out(f"   {'unlinked' if args.undo else 'linked'}" + (f" (backup: {bak})" if bak else ""))
        for n in plan.notes if not args.undo else []:
            out(f"   note: {n}")
    if not args.apply:
        out("\nthis was a dry run: add --apply to write the change")
    return rc


def _scope(args):
    if args.client:
        return "clients", args.client
    if args.provider:
        return "providers", args.provider
    if getattr(args, "model", None):
        return "models", args.model
    return "default", None


def cmd_effort(args):
    if args.action == "set":
        if args.level not in effort_mod.ORDER:
            err(f"error: level must be one of {', '.join(effort_mod.ORDER)}")
            return 2
        scope, key = _scope(args)
        state.update("effort", scope, key, args.level)
    elif args.action == "clear":
        scope, key = _scope(args)
        state.update("effort", scope, key, None)
    elif args.action == "force":
        state.update("effort", "force", None, args.level == "on")
    st = state.load(max_age=0)["effort"]
    cfg = _cfg(args)
    out(f"state   {json.dumps({k: v for k, v in st.items() if v})}")
    out(f"config  {json.dumps({k: v for k, v in cfg.section('effort').items() if v})}")
    out("precedence: #marker in the message > x-mux-effort header > model@suffix > the client's own value > model > provider > client > global default")


def cmd_fast(args):
    if args.action in ("on", "off", "auto"):
        scope, key = _scope(args)
        state.update("fast", scope, key, {"on": True, "off": False, "auto": None}[args.action])
    st = state.load(max_age=0)["fast"]
    cfg = _cfg(args)
    out(f"state   {json.dumps({k: v for k, v in st.items() if v not in (None, {})})}")
    out(f"config  {json.dumps({k: v for k, v in cfg.section('fast').items() if v not in (None, {})})}")
    out("states: on / off / auto (auto = the client decides). Only providers with `fast = true` honour it. Header x-mux-fast: 1|0 and model@fast override per request.")


def _since(s):
    n, unit = int(s[:-1]), s[-1]
    return time.time() - n * {"m": 60, "h": 3600, "d": 86400}[unit]


def cmd_stats(args):
    rows = ledger.summarize(ledger.read(_since(args.since)), args.by)
    if not rows:
        out("no requests in that window")
        return
    out(f"{args.by:24} {'reqs':>6} {'err':>4} {'ttfb ms':>8} {'total ms':>9} {'bytes':>10}")
    for k, v in rows.items():
        out(f"{k:24} {v['requests']:>6} {v['errors']:>4} {v['avg_ttfb_ms']:>8} {v['avg_total_ms']:>9} {v['bytes']:>10}")


SYSTEMD = """[Unit]
Description=router-mux: one local endpoint for many AI providers

[Service]
{env}ExecStart={exe} serve
Restart=always
RestartSec=2
TimeoutStopSec=3
KillMode=mixed

[Install]
WantedBy=default.target
"""
LAUNCHD = """<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>io.github.router-mux</string>
<key>ProgramArguments</key><array><string>{exe}</string><string>serve</string></array>
<key>RunAtLoad</key><true/><key>KeepAlive</key><true/>
</dict></plist>
"""


def cmd_service(args):
    exe = shutil.which("router-mux") or f"{sys.executable} -m router_mux"
    if sys.platform.startswith("linux"):
        unit = Path.home() / ".config" / "systemd" / "user" / "router-mux.service"
        if args.action == "install":
            unit.parent.mkdir(parents=True, exist_ok=True)
            # A service does not see your shell profile: provider keys referenced as env:NAME must come from a KEY=value file.
            files = [os.path.expanduser(f) for f in (args.env_file or [])] + [str(paths.config_dir() / "env")]
            env = "".join(f"EnvironmentFile=-{f}\n" for f in files)  # "-": a missing file is fine
            if os.environ.get("ROUTER_MUX_HOME"):  # a relocated config dir must reach the service too
                env += f"Environment=ROUTER_MUX_HOME={os.environ['ROUTER_MUX_HOME']}\n"
            unit.write_text(SYSTEMD.format(exe=exe, env=env), encoding="utf-8")
            subprocess.run(["systemctl", "--user", "daemon-reload"], check=False)
            subprocess.run(["systemctl", "--user", "enable", "--now", "router-mux"], check=False)
            out(f"installed {unit} and started it. logs: journalctl --user -u router-mux")
        else:
            subprocess.run(["systemctl", "--user", "disable", "--now", "router-mux"], check=False)
            unit.unlink(missing_ok=True)
            out("removed the user service")
    elif sys.platform == "darwin":
        plist = Path.home() / "Library" / "LaunchAgents" / "io.github.router-mux.plist"
        if args.action == "install":
            plist.write_text(LAUNCHD.format(exe=exe.split()[0]), encoding="utf-8")
            subprocess.run(["launchctl", "load", "-w", str(plist)], check=False)
            out(f"installed {plist}")
        else:
            subprocess.run(["launchctl", "unload", "-w", str(plist)], check=False)
            plist.unlink(missing_ok=True)
            out("removed the launch agent")
    else:
        out("no service helper for this OS: run `router-mux serve` from Task Scheduler / your own supervisor")


def build_parser():
    ap = argparse.ArgumentParser(prog="router-mux", description="One local endpoint (OpenAI + Anthropic compatible) in front of many AI providers.")
    ap.add_argument("--version", action="version", version=f"router-mux {__version__}")
    ap.add_argument("--config", help="path to config.toml (default: ~/.config/router-mux/config.toml)")
    sub = ap.add_subparsers(dest="cmd", required=True)

    s = sub.add_parser("init", help="create config and token")
    s.add_argument("--force", action="store_true", help="overwrite existing files")
    s.set_defaults(fn=cmd_init)
    s = sub.add_parser("token", help="print the token clients use as API key")
    s.add_argument("--rotate", action="store_true")
    s.set_defaults(fn=cmd_token)
    s = sub.add_parser("serve", help="run the server")
    s.add_argument("--host")
    s.add_argument("--port", type=int)
    s.set_defaults(fn=cmd_serve)
    s = sub.add_parser("doctor", help="check config, token, keys and the running mux")
    s.add_argument("--online", action="store_true", help="also ask the running mux for its providers and models")
    s.set_defaults(fn=cmd_doctor)
    sub.add_parser("providers", help="list configured providers").set_defaults(fn=cmd_providers)
    s = sub.add_parser("models", help="list models through the running mux")
    s.add_argument("provider", nargs="?")
    s.set_defaults(fn=cmd_models)
    s = sub.add_parser("discover", help="find providers configured in other tools, env vars and local servers")
    s.add_argument("--write", action="store_true", help="append them to the config")
    s.add_argument("--no-probe", action="store_true", help="do not probe local ports")
    s.add_argument("--source", action="append", choices=list(discover_mod.ADAPTERS) + ["local"])
    s.set_defaults(fn=cmd_discover)
    s = sub.add_parser("link", help="plug the mux into a tool (dry run unless --apply)")
    s.add_argument("tool", choices=list(link_mod.HARNESSES) + ["all"])
    s.add_argument("--apply", action="store_true")
    s.add_argument("--env", action="store_true", help="reference $ROUTER_MUX_TOKEN instead of writing the token (where the tool supports it)")
    s.set_defaults(fn=cmd_link, undo=False)
    s = sub.add_parser("unlink", help="remove what link added (dry run unless --apply)")
    s.add_argument("tool", choices=list(link_mod.HARNESSES) + ["all"])
    s.add_argument("--apply", action="store_true")
    s.set_defaults(fn=cmd_link, undo=True, env=False)

    s = sub.add_parser("effort", help="show or set the reasoning effort (live, no restart)")
    s.add_argument("action", nargs="?", default="show", choices=["show", "set", "clear", "force"])
    s.add_argument("level", nargs="?", help="a level for `set`, on|off for `force`")
    for flag in ("--client", "--provider", "--model"):
        s.add_argument(flag)
    s.set_defaults(fn=cmd_effort)
    s = sub.add_parser("fast", help="show or switch fast mode (live, no restart)")
    s.add_argument("action", nargs="?", default="show", choices=["show", "on", "off", "auto"])
    for flag in ("--client", "--provider"):
        s.add_argument(flag)
    s.set_defaults(fn=cmd_fast, model=None)
    s = sub.add_parser("stats", help="request statistics from the ledger")
    s.add_argument("--since", default="24h", help="30m, 2h, 7d")
    s.add_argument("--by", default="provider", choices=["provider", "client", "model", "endpoint", "status"])
    s.set_defaults(fn=cmd_stats)
    s = sub.add_parser("service", help="install/remove a background service (systemd user unit or launchd agent)")
    s.add_argument("action", choices=["install", "uninstall"])
    s.add_argument("--env-file", action="append", help="KEY=value file the service loads (repeatable); ~/.config/router-mux/env is always read when present")
    s.set_defaults(fn=cmd_service)
    return ap


def main(argv=None):
    args = build_parser().parse_args(argv)
    try:
        return args.fn(args) or 0
    except config_mod.ConfigError as e:
        err(f"error: {e}")
        return 2
    except link_mod.LinkError as e:
        err(f"error: {e}")
        return 1
    except BrokenPipeError:
        return 0
