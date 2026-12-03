// Package config loads and validates ~/.config/router-mux/config.toml. Validation never touches the network.
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/LuuKhoaHoc/router-mux/internal/paths"
)

var (
	Kinds        = []string{"openai", "anthropic", "claude-oauth", "codex-login", "zed"}
	Experimental = []string{"claude-oauth", "codex-login", "zed"} // use a personal login outside the vendor's official client
	Levels       = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	nameRe       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
)

const namePattern = `^[a-z0-9][a-z0-9._-]{0,39}$`

// sectionOrder is the order of DEFAULTS in the Python code (used for unknown-section warnings only through file order).
var defaults = map[string]Table{
	"server":       {"host": "127.0.0.1", "port": int64(18780), "allow_remote": false, "allowed_hosts": []any{}, "allowed_origins": []any{}, "max_body_mb": int64(64)},
	"auth":         {"token_file": "", "extra_tokens": []any{}, "required": true, "accept_codex_login": false},
	"defaults":     {"provider": "", "messages_provider": ""},
	"effort":       {"default": "", "force": false, "clients": map[string]any{}, "models": map[string]any{}},
	"fast":         {"clients": map[string]any{}},
	"security":     {"redact_outbound": false, "redact_patterns": true, "redact_env": []any{}},
	"log":          {"ledger": true, "ledger_max_mb": int64(20)},
	"experimental": {"accept_risk": false},
	"aliases":      {},
	"providers":    {},
}

// Table is a TOML table with typed accessors that never panic.
type Table map[string]any

func (t Table) Has(k string) bool { _, ok := t[k]; return ok }

func (t Table) Get(k string) (any, bool) { v, ok := t[k]; return v, ok }

// Str is the string at k ("" when absent or not a string).
func (t Table) Str(k string) string { s, _ := t[k].(string); return s }

// Bool is the truthiness of the value at k, def when absent.
func (t Table) Bool(k string, def bool) bool {
	v, ok := t[k]
	if !ok {
		return def
	}
	return Truthy(v)
}

// Int is the integer at k, def when absent or not a number.
func (t Table) Int(k string, def int) int {
	switch x := t[k].(type) {
	case int64:
		return int(x)
	case int:
		return x
	case float64:
		return int(x)
	}
	return def
}

// Float is the number at k, def when absent.
func (t Table) Float(k string, def float64) float64 {
	switch x := t[k].(type) {
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case float64:
		return x
	}
	return def
}

// List is the string elements of the array at k.
func (t Table) List(k string) []string {
	a, _ := t[k].([]any)
	out := make([]string, 0, len(a))
	for _, e := range a {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// Table is the sub-table at k (nil when absent).
func (t Table) Table(k string) Table {
	switch x := t[k].(type) {
	case map[string]any:
		return Table(x)
	case Table:
		return x
	}
	return nil
}

// Truthy is Python's bool() for the values TOML can hold.
func Truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	case Table:
		return len(x) > 0
	}
	return true
}

// Config is a parsed config.toml.
type Config struct {
	Raw           Table
	Path          string
	Errors        []string
	Warnings      []string
	ProviderNames []string // declaration order
	AliasNames    []string // declaration order
	topKeys       []string
}

// Section is DEFAULTS[name] overlaid with what the file sets.
func (c *Config) Section(name string) Table {
	merged := Table{}
	for k, v := range defaults[name] {
		merged[k] = v
	}
	for k, v := range c.Raw.Table(name) {
		merged[k] = v
	}
	return merged
}

func (c *Config) Server() Table { return c.Section("server") }

// Providers is the providers table (nil-safe).
func (c *Config) Providers() map[string]Table {
	out := map[string]Table{}
	for k, v := range c.Raw.Table("providers") {
		if t, ok := v.(map[string]any); ok {
			out[k] = Table(t)
		}
	}
	return out
}

// Aliases is the alias table (string targets only).
func (c *Config) Aliases() map[string]string {
	out := map[string]string{}
	for k, v := range c.Raw.Table("aliases") {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func IsLoopback(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsLocalHost is loopback or a private/LAN address: plain http to it is acceptable for a provider.
func IsLocalHost(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	if IsLoopback(h) {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && !ip.IsUnspecified() && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast())
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func merged(raw Table, section string) Table {
	m := Table{}
	for k, v := range defaults[section] {
		m[k] = v
	}
	for k, v := range raw.Table(section) {
		m[k] = v
	}
	return m
}

func isInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	}
	return 0, false
}

// Validate returns errors and warnings for a parsed table; providerNames/aliasNames/topKeys give declaration order.
func Validate(raw Table, topKeys, providerNames, aliasNames []string) (errs, warns []string) {
	errs, warns = []string{}, []string{}
	for _, k := range topKeys {
		if _, ok := defaults[k]; !ok {
			warns = append(warns, fmt.Sprintf("unknown section [%s] ignored", k))
		}
	}
	server := merged(raw, "server")
	if p, ok := isInt(server["port"]); !ok || p < 1 || p > 65535 {
		errs = append(errs, "server.port must be 1..65535")
	}
	host := fmt.Sprint(server["host"])
	remote := Truthy(server["allow_remote"])
	if !IsLoopback(host) && !remote {
		errs = append(errs, fmt.Sprintf("server.host '%s' is not a loopback address: set server.allow_remote = true to expose the mux (token required)", host))
	}
	auth := merged(raw, "auth")
	if r, ok := auth["required"].(bool); ok && !r && (!IsLoopback(host) || remote) {
		errs = append(errs, "auth.required = false is only allowed when server.host is loopback (127.0.0.1, ::1, localhost)")
	}
	expSec := raw.Table("experimental")
	if Truthy(auth["accept_codex_login"]) && !Truthy(expSec["accept_risk"]) {
		errs = append(errs, "auth.accept_codex_login reads the Codex ChatGPT login and needs [experimental] accept_risk = true")
	}
	acceptAll := Truthy(merged(raw, "experimental")["accept_risk"])
	provs := raw.Table("providers")
	for _, name := range providerNames {
		where := "providers." + name
		if !nameRe.MatchString(name) {
			errs = append(errs, fmt.Sprintf("%s: name must match %s", where, namePattern))
			continue
		}
		pm, ok := provs[name].(map[string]any)
		if !ok {
			errs = append(errs, where+": must be a table")
			continue
		}
		p := Table(pm)
		kind := p.Str("kind")
		if !contains(Kinds, kind) {
			errs = append(errs, fmt.Sprintf("%s: kind must be one of %s", where, strings.Join(Kinds, ", ")))
			continue
		}
		if v, ok := p["enabled"].(bool); ok && !v {
			continue
		}
		if contains(Experimental, kind) && !(acceptAll || Truthy(p["accept_risk"])) {
			errs = append(errs, fmt.Sprintf("%s: kind '%s' is experimental and may violate the provider's terms; set accept_risk = true on it (see SECURITY.md)", where, kind))
		}
		if kind == "openai" || kind == "anthropic" {
			u := p.Str("base_url")
			if u == "" && kind == "anthropic" {
				u = "https://api.anthropic.com"
			}
			pu, err := url.Parse(u)
			if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Hostname() == "" {
				errs = append(errs, where+": base_url must be an http(s) URL")
			} else if pu.Scheme == "http" && !IsLocalHost(pu.Hostname()) && !Truthy(p["allow_insecure"]) {
				errs = append(errs, where+": plain http to a remote host sends the key in clear text; use https or set allow_insecure = true")
			}
			key := p["api_key"]
			switch {
			case !Truthy(key):
				warns = append(warns, where+": no api_key (fine for local servers without auth)")
			case !regexp.MustCompile(`^(env|file|key|cmd):`).MatchString(fmt.Sprint(key)):
				warns = append(warns, where+": api_key is a literal value in the config file; prefer env:NAME or file:PATH")
			}
		}
		if ef, ok := p["efforts"].([]any); ok {
			for _, l := range ef {
				if s, ok := l.(string); !ok || !contains(Levels, s) {
					errs = append(errs, fmt.Sprintf("%s: unknown effort level %s", where, pyRepr(l)))
				}
			}
		}
		if Truthy(p["effort"]) && !contains(Levels, p.Str("effort")) {
			errs = append(errs, fmt.Sprintf("%s: effort %s is not one of %s", where, pyRepr(p["effort"]), strings.Join(Levels, ", ")))
		}
	}
	defs := raw.Table("defaults")
	if d := defs.Str("provider"); d != "" {
		if _, ok := provs[d]; !ok {
			errs = append(errs, fmt.Sprintf("defaults.provider '%s' is not a configured provider", d))
		}
	}
	if mp := defs.Str("messages_provider"); mp != "" {
		kind := ""
		if pm, ok := provs[mp].(map[string]any); ok {
			kind = Table(pm).Str("kind")
		}
		if kind != "anthropic" && kind != "claude-oauth" {
			errs = append(errs, fmt.Sprintf("defaults.messages_provider '%s' must be a configured anthropic or claude-oauth provider", mp))
		}
	}
	al := raw.Table("aliases")
	for _, a := range aliasNames {
		if t, ok := al[a].(string); !ok || !strings.Contains(t, "/") {
			errs = append(errs, fmt.Sprintf("aliases.%s: target must look like provider/model", a))
		}
	}
	return errs, warns
}

// pyRepr is Python's repr() for a string (single quotes) and the plain form for other values.
func pyRepr(v any) string {
	if s, ok := v.(string); ok {
		return "'" + s + "'"
	}
	return fmt.Sprint(v)
}

// Parse reads TOML text.
func Parse(text, path string) (*Config, error) {
	raw := map[string]any{}
	md, err := toml.Decode(text, &raw)
	if err != nil {
		p := path
		if p == "" {
			p = "config"
		}
		return nil, fmt.Errorf("%s: %v", p, err)
	}
	c := &Config{Raw: Table(raw), Path: path}
	seenTop := map[string]bool{}
	seenP, seenA := map[string]bool{}, map[string]bool{}
	for _, k := range md.Keys() {
		switch {
		case len(k) >= 1 && !seenTop[k[0]]:
			seenTop[k[0]] = true
			c.topKeys = append(c.topKeys, k[0])
			fallthrough
		default:
			if len(k) == 2 && k[0] == "providers" && !seenP[k[1]] {
				seenP[k[1]] = true
				c.ProviderNames = append(c.ProviderNames, k[1])
			}
			if len(k) == 2 && k[0] == "aliases" && !seenA[k[1]] {
				seenA[k[1]] = true
				c.AliasNames = append(c.AliasNames, k[1])
			}
		}
	}
	for name := range c.Raw.Table("providers") { // implicit tables not reported by the decoder
		if !seenP[name] {
			c.ProviderNames = append(c.ProviderNames, name)
		}
	}
	for name := range c.Raw.Table("aliases") {
		if !seenA[name] {
			c.AliasNames = append(c.AliasNames, name)
		}
	}
	for k := range c.Raw {
		if !seenTop[k] {
			c.topKeys = append(c.topKeys, k)
		}
	}
	sortTail(c.ProviderNames, seenP)
	sortTail(c.AliasNames, seenA)
	c.Errors, c.Warnings = Validate(c.Raw, c.topKeys, c.ProviderNames, c.AliasNames)
	return c, nil
}

// sortTail sorts the names that were not in the decoder's key list so output stays deterministic.
func sortTail(names []string, seen map[string]bool) {
	i := 0
	for i < len(names) && seen[names[i]] {
		i++
	}
	sort.Strings(names[i:])
}

// Revalidate re-runs Validate after the raw table was edited (CLI flag overrides).
func (c *Config) Revalidate() {
	c.Errors, c.Warnings = Validate(c.Raw, c.topKeys, c.ProviderNames, c.AliasNames)
}

// Load reads path ("" = the default config file); it never returns nil. A parse error is reported through Errors.
func Load(path string) *Config {
	p := paths.ConfigFile()
	if path != "" {
		p = paths.Expand(path)
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return &Config{Raw: Table{}, Path: p, Errors: []string{fmt.Sprintf("no config at %s: run `router-mux init`", p)}}
	}
	c, err := Parse(string(b), p)
	if err != nil {
		return &Config{Raw: Table{}, Path: p, Errors: []string{err.Error()}}
	}
	return c
}
