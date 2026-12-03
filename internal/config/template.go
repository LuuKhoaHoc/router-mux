package config

// Template is the config written by `router-mux init` (identical to the Python reference).
const Template = `# router-mux configuration. Keys are never stored here: use env:NAME, file:/path, key:/file#path or cmd:command.
# Docs: https://github.com/LuuKhoaHoc/router-mux

[server]
host = "127.0.0.1"          # loopback only; anything else needs allow_remote = true and a token
port = 18780
# allow_remote = false
# allowed_hosts = []         # extra Host header values (reverse proxy, LAN name)
# allowed_origins = []       # browsers are refused unless their Origin is listed

[defaults]
# provider = "openai"        # used for model ids without a provider/ prefix

[effort]                      # reasoning effort: none, minimal, low, medium, high, xhigh, max
# default = "medium"
# force = false              # true: overwrite the client's own reasoning_effort too

[fast]                        # priority tier (service_tier = "priority") on providers that set fast = true
# default = true
# clients = { codex_desktop = false }

[security]
redact_outbound = false       # true: replace secrets found in prompts with [REDACTED:...] before they leave the machine
redact_patterns = true        # also known token shapes (ghp_, glpat-, sk-, AKIA, JWT, private keys)
# redact_env = ["GITLAB_TOKEN"]   # env vars whose values must never leave the machine

[log]
ledger = true                 # one JSON line per request in the state dir: timings, no prompts

# [aliases]
# fast-model = "openai/gpt-5-mini@low"

# Example providers (run ` + "`" + `router-mux discover --write` + "`" + ` to add the ones found on this machine):
#
# [providers.openai]
# kind = "openai"
# base_url = "https://api.openai.com/v1"
# api_key = "env:OPENAI_API_KEY"
# efforts = ["low", "medium", "high"]    # levels the provider accepts; [] = never send an effort
# effort_models = ["gpt-5*", "o*"]        # only inject an effort for these models
# fast = true
# fast_models = ["gpt-5*"]
#
# [providers.anthropic]
# kind = "anthropic"
# api_key = "env:ANTHROPIC_API_KEY"
#
# [providers.ollama]
# kind = "openai"
# base_url = "http://127.0.0.1:11434/v1"
`
