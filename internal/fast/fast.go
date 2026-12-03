// Package fast decides fast mode: ask the provider for its priority tier (service_tier: priority) per request.
//
// Three states everywhere: on, off, auto (unset = follow the client; a client that sends service_tier keeps it).
// Sources, strongest first: x-mux-fast: 1|0 header, model suffix @fast|@slow, then by scope client > provider > global
// (inside a scope the runtime switch beats config.toml). A provider supports fast mode when its config has fast = true
// (and optional fast_models = ["glob", ...]). Explicit off removes a priority/fast service_tier the client sent; auto
// never touches the body; on keeps a different tier the client chose (flex) and spells priority/fast as "priority".
package fast

import (
	"strings"

	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/glob"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

var words = map[string]bool{"1": true, "true": true, "on": true, "yes": true, "0": false, "false": false, "off": false, "no": false}

func tri(s string) *bool {
	if v, ok := words[strings.ToLower(strings.TrimSpace(s))]; ok {
		return &v
	}
	return nil
}

func isPriority(v any) bool { s, ok := v.(string); return ok && (s == "priority" || s == "fast") }

// Supported: the provider opted in (fast = true) and the model matches fast_models.
func Supported(providerCfg config.Table, model string) bool {
	if !config.Truthy(providerCfg["fast"]) {
		return false
	}
	pats := providerCfg.List("fast_models")
	if len(pats) == 0 {
		return true
	}
	for _, p := range pats {
		if glob.Match(model, p) {
			return true
		}
	}
	return false
}

// Inputs are the per-request facts Resolve needs.
type Inputs struct {
	Provider, Client string
	Cfg              config.Table   // [fast]
	State            map[string]any // state["fast"]
	ProviderCfg      config.Table
}

func get(m map[string]any, scope, key string) (any, bool) {
	s, _ := m[scope].(map[string]any)
	v, ok := s[key]
	return v, ok && v != nil
}

// Resolve is true, false or nil (auto) for this request.
func Resolve(headers map[string]string, modelFast *bool, in Inputs) *bool {
	if v := tri(headers["x-mux-fast"]); v != nil {
		return v
	}
	if modelFast != nil {
		return modelFast
	}
	for _, c := range []func() (any, bool){
		func() (any, bool) { return get(in.State, "clients", in.Client) },
		func() (any, bool) { return get(in.Cfg, "clients", in.Client) },
		func() (any, bool) { return get(in.State, "providers", in.Provider) },
		func() (any, bool) { v, ok := in.ProviderCfg["fast_default"]; return v, ok && v != nil },
		func() (any, bool) { v, ok := in.State["default"]; return v, ok && v != nil },
		func() (any, bool) { v, ok := in.Cfg["default"]; return v, ok && v != nil },
	} {
		if v, ok := c(); ok {
			b := config.Truthy(v)
			return &b
		}
	}
	return nil
}

// Apply mutates j. true: the request goes out in fast mode. false: forced off. nil: untouched (auto or unsupported).
func Apply(j *jsonx.Object, want *bool, providerCfg config.Table, model string) *bool {
	if want == nil || !Supported(providerCfg, model) {
		return nil
	}
	t := true
	f := false
	if *want {
		if tier, has := j.Get("service_tier"); has && tier != nil && !isPriority(tier) {
			return nil // the client asked for another tier (flex, ...) on purpose
		}
		j.Set("service_tier", "priority") // also turns the "fast" spelling into the one upstreams accept
		return &t
	}
	if isPriority(j.Val("service_tier")) {
		j.Delete("service_tier")
	}
	return &f
}
