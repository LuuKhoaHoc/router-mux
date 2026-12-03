// Package providers builds the configured providers by kind.
package providers

import (
	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/provider"
)

// Registry is name -> Provider for every enabled, known provider table, in declaration order.
type Registry struct {
	names []string
	m     map[string]provider.Provider
	fs    map[string]bool
}

// Build creates the providers of a validated config.
func Build(cfg *config.Config) *Registry {
	r := &Registry{m: map[string]provider.Provider{}, fs: map[string]bool{}}
	tables := cfg.Providers()
	for _, name := range cfg.ProviderNames {
		t, ok := tables[name]
		if !ok {
			continue
		}
		if v, ok := t["enabled"].(bool); ok && !v {
			continue
		}
		var p provider.Provider
		switch t.Str("kind") {
		case "openai":
			p = NewOpenAI(name, t)
		case "anthropic":
			p = NewAnthropic(name, t, false)
		case "claude-oauth":
			p = NewAnthropic(name, t, true)
		case "codex-login":
			p = NewCodexLogin(name, t)
		case "zed":
			p = NewZed(name, t)
		default:
			continue
		}
		r.names = append(r.names, name)
		r.m[name] = p
		r.fs[name] = config.Truthy(t["fast_suffix"])
	}
	return r
}

func (r *Registry) Names() []string                { return r.names }
func (r *Registry) Len() int                       { return len(r.names) }
func (r *Registry) Has(n string) bool              { _, ok := r.m[n]; return ok }
func (r *Registry) Get(n string) provider.Provider { return r.m[n] }
func (r *Registry) FastSuffix(n string) bool       { return r.fs[n] }
