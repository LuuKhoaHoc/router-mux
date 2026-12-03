# router-mux

One local endpoint, OpenAI- **and** Anthropic-compatible, in front of all your AI providers. Your tools (Codex, opencode, omp, Zed, Claude Code, anything that takes a base URL) talk to `http://127.0.0.1:18780/v1`; the mux picks the provider from the model id, injects the right key, and adds the controls those tools lack: reasoning effort and fast mode you can switch live, secret redaction, a request ledger.

- **Finds providers for you.** `router-mux discover` reads what other tools already have (Codex, opencode, omp, Zed, Hermes, Claude Code configs, well-known `*_API_KEY` variables, local servers such as Ollama / LM Studio / 9Router) and writes provider entries that *point at* those keys, never copying them.
- **Plugs itself into your tools.** `router-mux link opencode --apply` adds a marked block to their config; `unlink` removes exactly that block.
- **Effort per request.** `#high` at the start of a message, `x-mux-effort` header, `model@high` suffix, or a live `router-mux effort set`.
- **Fast mode on/off.** `service_tier: priority` where the provider supports it, switchable globally, per provider or per client, no restart.
- **Secure by default.** Loopback bind, mandatory token, Host/Origin gates, key references instead of key values, optional outbound secret redaction. See [SECURITY.md](SECURITY.md).
- **Small.** One static Go binary, no runtime to install. Two dependencies: `BurntSushi/toml` and `yaml.v3`.

> **Status: 0.2, experimental.** Built for one person's setup first, now being opened up. 0.2 is a Go port of the 0.1 Python version (tag `python-v0.1.1`) and was checked against it: golden vectors, 221 HTTP cases and 47 CLI commands give identical results ([conformance/](conformance/)). Expect rough edges and breaking changes. The `claude-oauth`, `codex-login` and `zed` providers reuse personal subscription logins and may violate vendor terms; they are off by default. Read the [warning](#experimental-providers-use-at-your-own-risk) before enabling them.

## Install

```bash
go install github.com/LuuKhoaHoc/router-mux/cmd/router-mux@latest   # needs Go 1.26+
```

Or download a binary for Linux, macOS or Windows from the [releases](https://github.com/LuuKhoaHoc/router-mux/releases) page (check it against `checksums.txt`), put it on your `PATH`, and run `router-mux --version`.

## Quick start

```bash
router-mux init                   # config + token (mode 600) in ~/.config/router-mux
router-mux discover               # show what was found; nothing is written
router-mux discover --write       # add it to config.toml (keys stay references)
router-mux doctor                 # check keys, token permissions, running mux
router-mux service install        # systemd user unit / launchd agent (or: router-mux serve)

router-mux link all               # dry-run diffs for every installed tool
router-mux link opencode --apply  # write one
```

Clients use the mux token as their API key (`router-mux token` prints it) and `provider/model` as the model id, for example `openai/gpt-5-mini`, `claude/claude-sonnet-5-5`, `ollama/qwen3:8b`. `router-mux models` lists everything.

## Providers

```toml
[providers.openai]
kind = "openai"                         # any OpenAI-compatible server
base_url = "https://api.openai.com/v1"
api_key = "env:OPENAI_API_KEY"

[providers.claude]
kind = "anthropic"                      # Anthropic API key; /v1/messages passes straight through
api_key = "env:ANTHROPIC_API_KEY"
```

| Kind | What | Notes |
|---|---|---|
| `openai` | OpenAI, OpenRouter, Groq, Gemini (OpenAI endpoint), Ollama, LM Studio, vLLM, LiteLLM, 9Router, ... | chat, responses, embeddings pass through; options `fix_empty_stream`, `hide_models`, `discover_models`, `headers`, `timeout` |
| `anthropic` | api.anthropic.com with an API key | Messages API native; chat/completions and Responses are translated |
| `claude-oauth` | Claude Code login | **experimental** |
| `codex-login` | ChatGPT login from `~/.codex/auth.json` | **experimental** |
| `zed` | Zed hosted models via the keyring | **experimental** |

**Key references** (`api_key = ...`): `env:NAME`, `file:/path`, `key:/path/to/other-tool.json#provider.x.apiKey` (reads the value from another tool's own file, so rotation there keeps working), `cmd:some command`. A bare literal is accepted but flagged by `doctor`.

Full example: [examples/config.toml](examples/config.toml).

## Reasoning effort

Levels: `none minimal low medium high xhigh max`. Highest priority wins:

1. `#high` at the start of the user message (stripped before sending; the latest marker in the conversation sticks until changed)
2. `x-mux-effort: high` header
3. `model@high` suffix on the model id
4. the client's own `reasoning_effort` / `reasoning.effort`
5. live state (`router-mux effort set high [--client X | --provider P | --model P/M]`)
6. `config.toml`: model, provider, client, then global `[effort] default` (`force = true` overrides the client's own value)

The level is clamped to what the provider declares in `efforts = [...]` and sent in the provider's shape (`reasoning_effort`, `reasoning.effort`, Anthropic `output_config.effort`). A provider with `efforts = []` never receives one.

## Fast mode

```bash
router-mux fast on                       # everywhere a provider has fast = true
router-mux fast off --client codex_desktop
router-mux fast auto --provider openai   # back to "the client decides"
```

The Codex Fast plugin's per-client file (`~/.local/state/router-mux/fast.json`, `{"codex_desktop": false}`) is read as client switches too; `state.json` (the CLI) wins per key.

Per request: `x-mux-fast: 1|0` header or `model@fast`. Scope order: client, provider, global; inside one scope a live switch beats the config file. Only providers with `fast = true` (optionally `fast_models = ["gpt-5*"]`) honour it, so a tier is never sent to a provider that would reject it.

## Commands

`init` · `token [--rotate]` · `serve` · `doctor [--online]` · `providers` · `models` · `discover [--write]` · `link|unlink <tool|all> [--apply]` · `effort` · `fast` · `stats [--since 24h] [--by provider|client|model|endpoint|status]` · `service install|uninstall`

The config is hot-reloaded (checked every 2 s); a broken edit keeps the running config. The ledger (`~/.local/state/router-mux/ledger.jsonl`) records provider, client, timings, status and effort source; never prompts or keys.

`GET /v1/<provider>/models` returns one provider's own model list (with whatever metadata it has). `service install [--env-file FILE]` writes a systemd user unit (or launchd agent) that loads `KEY=value` files, because a service does not see your shell profile.

`link` supports Codex, omp, opencode, Zed and Claude Code. Tools with a custom base URL field in their UI (Antigravity, Cursor, ...) just take `http://127.0.0.1:18780/v1` and the token.

## Experimental providers: use at your own risk

`claude-oauth`, `codex-login` and `zed` use a login that belongs to a personal subscription, from outside the vendor's official client. That may violate the vendor's terms of service, may get the account limited or suspended, and relies on undocumented endpoints that can change without notice. They are **disabled unless** you set:

```toml
[experimental]
accept_risk = true
```

and add the provider yourself. The mux never refreshes these logins; when one expires, run the official client once. This project is not affiliated with Anthropic, OpenAI or Zed.

## Development

```bash
go vet ./... && go test -race ./...    # offline
```

Tests run against golden vectors recorded from the Python version and against fake upstreams; nothing touches the network or your real config (`ROUTER_MUX_HOME` is redirected). Behaviour checks against the Python reference: [conformance/](conformance/).

## Roadmap

Under consideration: cross-provider failover before the first byte, a per-provider spend ledger, a Windows service helper.

## License

MIT, see [LICENSE](LICENSE).
