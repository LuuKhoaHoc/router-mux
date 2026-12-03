"""Where router-mux keeps its files (XDG on Linux/macOS, APPDATA on Windows). ROUTER_MUX_HOME overrides both."""
import os
from pathlib import Path


def _base(env_xdg, fallback):
    if os.environ.get("ROUTER_MUX_HOME"):
        return Path(os.environ["ROUTER_MUX_HOME"]).expanduser()
    if os.name == "nt":
        return Path(os.environ.get("APPDATA", Path.home() / "AppData" / "Roaming")) / "router-mux"
    return Path(os.environ.get(env_xdg) or Path.home() / fallback) / "router-mux"


def config_dir() -> Path:
    return _base("XDG_CONFIG_HOME", ".config")


def state_dir() -> Path:
    d = _base("XDG_STATE_HOME", ".local/state")
    return d / "state" if os.environ.get("ROUTER_MUX_HOME") else d


def config_file() -> Path:
    return config_dir() / "config.toml"


def token_file() -> Path:
    return config_dir() / "token"


def state_file() -> Path:
    return state_dir() / "state.json"


def ledger_file() -> Path:
    return state_dir() / "ledger.jsonl"


def write_private(path: Path, text: str) -> None:
    """Write a file readable by the owner only (config, token). The mode is set at creation, never widened after."""
    path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write(text)
    if os.name != "nt":
        os.chmod(path, 0o600)
