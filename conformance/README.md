# Conformance against the Python reference

router-mux 0.1 was written in Python; 0.2 is a Go port. The Python version (tag `python-v0.1.1`) is the oracle the port was checked against.
Nothing here runs in CI; run it when you change translation, routing, config, link or CLI behaviour.

```bash
git worktree add ../router-mux-py python-v0.1.1        # the oracle (Python 3.11+, optional PyYAML)
go build -o router-mux ./cmd/router-mux

python3 conformance/ab.py     --py "python3 -m router_mux" --py-cwd ../router-mux-py --go ./router-mux   # HTTP: 221 cases, fake upstream
python3 conformance/cli_ab.py --py "python3 -m router_mux" --py-cwd ../router-mux-py --go ./router-mux   # CLI: 47 commands + files left behind
```

- `ab.py` starts both servers against one recording fake upstream and compares status, headers that matter, the body (JSON key order included, SSE frame by frame) and what the upstream received. Stream scenarios (thinking, tool use, errors, truncation, CRLF, split frames) are selected by the model id, see `messages_scenarios`.
- `internal/golden/gen_*.py` produce the golden vectors (`core.json`, `claude.json`, `link.json`) that `go test ./internal/golden` replays offline:
  `ROUTER_MUX_PY=../router-mux-py python3 internal/golden/gen_core.py > internal/golden/core.json` (same for `gen_claude.py`; `gen_link.py` needs PyYAML).
- Ids and timestamps (`chatcmpl-…`, `resp_…`, `created`) are normalised on both sides; nothing else is.
