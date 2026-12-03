# Security

router-mux sits between your tools and your AI accounts, so it holds the most sensitive thing on the machine: the right to spend your quota. These are the defaults and the limits.

## What it enforces

| Threat | Defence |
|---|---|
| Another machine reaches the mux | Binds `127.0.0.1`. Any other host needs `server.allow_remote = true`, and then a token is mandatory (`auth.required = false` is refused off loopback). |
| A web page you visit calls the mux (CSRF) | Requests carrying an `Origin` header are refused unless the origin is in `server.allowed_origins`. Browsers always send it; CLI tools do not. |
| DNS rebinding | The `Host` header must be loopback or listed in `server.allowed_hosts`. |
| A local process uses your accounts | Every request needs the mux token (`Authorization: Bearer` or `x-api-key`), compared in constant time. The token file is created with mode 600; `doctor` warns if that drifts. |
| Upstream key leaks to a client or a log | Clients only ever see the mux token. Provider keys are *references* (`env:`, `file:`, `key:`, `cmd:`) resolved per request, so rotation works and config files hold no secrets. Logs and the ledger never contain prompts, headers or keys. |
| SSRF through the proxy | The client chooses a model, never a URL. Only `base_url`s from your config are contacted; plain `http://` to a non-local host is rejected at config load. |
| Secrets pasted into a prompt reach a provider | Optional egress redaction (`[security] redact_outbound = true`): literal values of `redact_env` variables and known token shapes (GitHub, GitLab, AWS, OpenAI-style, JWT, private keys) are replaced with `[REDACTED:...]` before the request leaves. Best effort, not a DLP product. |
| `router-mux link` damages a tool's config | Dry run by default; a one-time backup `<file>.router-mux.bak`; only a marked block is added, and `unlink` removes exactly that block. |

## Experimental providers: read this first

`claude-oauth`, `codex-login` and `zed` reuse a **personal subscription login** (Claude Code OAuth, `~/.codex/auth.json`, the Zed keyring) from outside the vendor's official client. They are:

- **Off by default**: you must set `[experimental] accept_risk = true` and add the provider yourself. `discover` writes them as `enabled = false`.
- **Possibly against the vendor's terms of service.** The authors have not verified current terms for Anthropic, OpenAI or Zed. Accounts could be rate limited or suspended. You carry that risk.
- **Fragile**: they depend on undocumented endpoints and can break or be blocked at any time.
- Never token-refreshing: the mux does not refresh these logins (refreshing rotates the refresh token and would log the official client out). When a token expires, run the official client once.

Prefer API-key providers (`openai`, `anthropic` kinds) for anything shared or important.

## Known limits

- The mux token is a bearer secret in plain text on disk (mode 600) and in the config of every tool you `link`. Anyone who can read your home directory can use it. Rotate with `router-mux token --rotate`.
- `auth.accept_codex_login` (off) lets a Codex login token authenticate to the mux. Leave it off unless you know why you need it.
- Remote exposure is only as safe as your TLS termination; the mux speaks plain HTTP. Put it behind a reverse proxy or a tunnel if you enable `allow_remote`.
- Redaction cannot see secrets it has no pattern or literal for.

## Reporting a vulnerability

Open a private security advisory on the GitHub repository (Security tab, "Report a vulnerability"). Please do not file public issues for vulnerabilities. There is no bounty and no SLA; this is a small project.
