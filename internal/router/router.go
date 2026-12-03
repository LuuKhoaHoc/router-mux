// Package router maps a model id to (provider, upstream model). The client never picks a host: only providers from
// the config are reachable.
package router

import (
	"strings"

	"github.com/LuuKhoaHoc/router-mux/internal/effort"
)

// Route is where one request goes.
type Route struct {
	Provider string
	Model    string // id sent upstream
	Effort   string // from an @high suffix, "" when none
	Fast     *bool  // from @fast / @slow
	Public   string // provider/model as listed by /v1/models
}

// Providers is what Resolve needs to know about the configured providers.
type Providers interface {
	Has(name string) bool
	FastSuffix(name string) bool
}

// Resolve resolves what a client typed:
//  1. aliases (exact, then without suffixes)  2. provider/model[@effort][@fast]  3. the default provider, whole id as model.
//
// A provider with fast_suffix = true also reads a trailing -fast as @fast. It returns nil when nothing matches.
func Resolve(model string, aliases map[string]string, p Providers, def string) *Route {
	if model == "" {
		return nil
	}
	if a, ok := aliases[model]; ok {
		model = a
	}
	base, eff, fast := effort.ParseSuffix(model)
	if a, ok := aliases[base]; ok {
		var eff2 string
		var fast2 *bool
		base, eff2, fast2 = effort.ParseSuffix(a)
		if eff == "" {
			eff = eff2
		}
		if fast == nil {
			fast = fast2
		}
	}
	var name, upstream string
	head, rest, sep := strings.Cut(base, "/")
	switch {
	case sep && p.Has(head) && rest != "":
		name, upstream = head, rest
	case def != "" && p.Has(def):
		name, upstream = def, base
	default:
		return nil
	}
	public := name + "/" + upstream
	if fast == nil && strings.HasSuffix(upstream, "-fast") && p.FastSuffix(name) {
		upstream = strings.TrimSuffix(upstream, "-fast") // luna-fast == luna@fast on providers that opt in
		t := true
		fast = &t
	}
	return &Route{Provider: name, Model: upstream, Effort: eff, Fast: fast, Public: public}
}
