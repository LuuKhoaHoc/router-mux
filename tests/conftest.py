import os
import sys
from pathlib import Path

import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))


@pytest.fixture(autouse=True)
def _isolated_env(tmp_path, monkeypatch):
    """Every test gets its own router-mux home and no leaked provider keys."""
    monkeypatch.setenv("ROUTER_MUX_HOME", str(tmp_path / "home"))
    for k in list(os.environ):
        if k.endswith("_API_KEY") or k in ("ROUTER_MUX_TOKEN",):
            monkeypatch.delenv(k, raising=False)
    yield
