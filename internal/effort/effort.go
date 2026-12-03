// Package effort decides the reasoning effort of one request, in one place.
//
// Where a level can come from, strongest first:
//  1. a #low|#medium|#high|#xhigh|#max marker at the start of a user message (the latest one in the conversation wins)
//  2. the x-mux-effort request header
//  3. a model suffix: provider/model@high
//  4. the client's own value (reasoning_effort, reasoning.effort, output_config.effort), left alone unless force is on
//  5. runtime state (router-mux effort set ...), then config.toml, by scope: model > provider > client > global
//
// The level is clamped to what the provider supports (efforts = [...]) and written in the shape the upstream expects.
package effort

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

var Order = []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}

// MARKER is Python's ^\s*#(none|...|max)\b[ \t]*, case-insensitive; \b is checked by hand because Go's is ASCII-only.
var markerRe = regexp.MustCompile(`(?i)^[\t\n\v\f\r \x{1c}-\x{1f}\x{85}\x{a0}\p{Z}]*#(none|minimal|low|medium|high|xhigh|max)`)
var suffixLevel = regexp.MustCompile(`-(low|medium|high|xhigh)$`)

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// matchMarker returns the lower-cased level and the byte length of the marker incl. trailing blanks.
func matchMarker(s string) (string, int, bool) {
	m := markerRe.FindStringSubmatchIndex(s)
	if m == nil {
		return "", 0, false
	}
	end := m[1]
	if end < len(s) {
		r := []rune(s[end:])[0]
		if isWordRune(r) {
			return "", 0, false
		}
	}
	for end < len(s) && (s[end] == ' ' || s[end] == '\t') {
		end++
	}
	return strings.ToLower(s[m[2]:m[3]]), end, true
}

func stripText(msg *jsonx.Object) string {
	switch c := msg.Val("content").(type) {
	case string:
		if lvl, n, ok := matchMarker(c); ok {
			msg.Set("content", c[n:])
			return lvl
		}
	case []any:
		for _, p := range c {
			part, ok := p.(*jsonx.Object)
			if !ok {
				continue
			}
			t := part.Str("type")
			txt, isStr := part.Val("text").(string)
			if (t == "text" || t == "input_text") && isStr {
				if lvl, n, ok := matchMarker(txt); ok {
					part.Set("text", txt[n:])
					return lvl
				}
				break // only the first text part counts as "start of message"
			}
		}
	}
	return ""
}

// StripMarkers removes every leading marker from user messages in j (mutating it) and returns the latest level found.
func StripMarkers(j *jsonx.Object) string {
	found := ""
	var items any
	if _, ok := j.Val("messages").([]any); ok {
		items = j.Val("messages")
	} else {
		items = j.Val("input")
	}
	switch it := items.(type) {
	case string:
		if lvl, n, ok := matchMarker(it); ok && j.Has("input") && !j.Has("messages") {
			j.Set("input", it[n:])
			return lvl
		}
		return ""
	case []any:
		for i := len(it) - 1; i >= 0; i-- { // latest marker wins, but every marker is stripped
			o, ok := it[i].(*jsonx.Object)
			if !ok || o.Str("role") != "user" {
				continue
			}
			if t, has := o.Get("type"); has {
				if s, _ := t.(string); s != "message" {
					continue
				}
			}
			if lvl := stripText(o); found == "" {
				found = lvl
			}
		}
	}
	return found
}

func indexOf(list []string, s string) int {
	for i, x := range list {
		if x == s {
			return i
		}
	}
	return -1
}

// ParseSuffix: "gpt-6@high@fast" -> ("gpt-6", "high", true). Unknown tokens stay in the name; fast is nil when unset.
func ParseSuffix(model string) (base, level string, fast *bool) {
	for strings.Contains(model, "@") {
		i := strings.LastIndex(model, "@")
		head, tok := model[:i], strings.ToLower(model[i+1:])
		switch {
		case indexOf(Order, tok) >= 0:
			if level == "" {
				level = tok
			}
		case tok == "fast" || tok == "slow":
			if fast == nil {
				b := tok == "fast"
				fast = &b
			}
		default:
			return model, level, fast
		}
		model = head
	}
	return model, level, fast
}

func bodyValue(j *jsonx.Object, endpoint string) any {
	switch endpoint {
	case "chat":
		return j.Val("reasoning_effort")
	case "responses":
		if r := j.Obj("reasoning"); r != nil {
			return r.Val("effort")
		}
		return nil
	}
	if r := j.Obj("output_config"); r != nil {
		return r.Val("effort")
	}
	return nil
}

// Clamp: nearest supported level at or below level; the lowest supported one when none is below.
func Clamp(level string, supported []string) string {
	if len(supported) == 0 || indexOf(supported, level) >= 0 {
		return level
	}
	pos := indexOf(Order, level)
	best, bestI := "", -1
	lowest, lowI := "", len(Order)
	for _, s := range supported {
		i := indexOf(Order, s)
		if i < 0 {
			continue
		}
		if i <= pos && i > bestI {
			best, bestI = s, i
		}
		if i < lowI {
			lowest, lowI = s, i
		}
	}
	if bestI >= 0 {
		return best
	}
	if lowI < len(Order) {
		return lowest
	}
	return level
}

// Inputs are the per-request facts Resolve needs besides the body.
type Inputs struct {
	Provider, Model, Client string
	Cfg                     config.Table // [effort]
	State                   map[string]any
	ProviderCfg             config.Table
}

func sub(m map[string]any, k string) map[string]any { s, _ := m[k].(map[string]any); return s }

func str(v any) string { s, _ := v.(string); return s }

func lookup(m map[string]any, scope, key string) string {
	return str(sub(m, scope)[key])
}

func defaultFor(in Inputs) string {
	cfgLookup := func(scope, key string) string { return str(sub(in.Cfg, scope)[key]) }
	for _, s := range []struct{ scope, key, cfgVal string }{
		{"models", in.Provider + "/" + in.Model, cfgLookup("models", in.Provider+"/"+in.Model)},
		{"providers", in.Provider, str(in.ProviderCfg["effort"])},
		{"clients", in.Client, cfgLookup("clients", in.Client)},
	} {
		v := lookup(in.State, s.scope, s.key)
		if v == "" {
			v = s.cfgVal
		}
		if v != "" {
			return v
		}
	}
	if v := str(in.State["default"]); v != "" {
		return v
	}
	return str(in.Cfg["default"])
}

// Resolve picks the effort for one request. It mutates j only to strip markers. Returns ("", "") for none.
func Resolve(j *jsonx.Object, endpoint string, headers map[string]string, modelEffort string, in Inputs) (level, source string) {
	level, source = StripMarkers(j), "marker" // always stripped, even when the provider takes no effort
	if ef, ok := in.ProviderCfg["efforts"].([]any); ok && len(ef) == 0 {
		return "", "" // explicit empty list: this provider has no reasoning control
	}
	if level == "" {
		h := strings.ToLower(strings.TrimSpace(headers["x-mux-effort"]))
		if indexOf(Order, h) >= 0 {
			level = h
		}
		source = "header"
	}
	if level == "" && modelEffort != "" {
		level, source = modelEffort, "suffix"
	}
	if level == "" {
		configured := defaultFor(in)
		force := config.Truthy(in.State["force"]) || config.Truthy(in.Cfg["force"])
		eps := in.ProviderCfg.List("effort_endpoints")
		if configured != "" && (len(eps) == 0 || indexOf(eps, endpoint) >= 0) && (force || !config.Truthy(bodyValue(j, endpoint))) {
			level, source = configured, "config"
		}
	}
	if level == "" {
		return "", ""
	}
	return Clamp(level, in.ProviderCfg.List("efforts")), source
}

// Apply writes the level into j for the upstream. Anthropic Messages bodies are handled by the anthropic provider.
func Apply(j *jsonx.Object, endpoint, level, style, src string) {
	switch {
	case style == "suffix":
		model := j.Str("model")
		base := suffixLevel.ReplaceAllString(model, "")
		if base != model && src != "marker" && src != "header" && src != "suffix" {
			return // the client already picked a level in the id (gemini-x-low): a configured default does not override it
		}
		l := level
		if l == "max" {
			l = "xhigh"
		}
		j.Set("model", base+"-"+l)
	case endpoint == "chat":
		j.Set("reasoning_effort", level)
	case endpoint == "responses":
		o := jsonx.NewObject()
		if r := j.Obj("reasoning"); r != nil {
			o = r.Clone()
		}
		o.Set("effort", level)
		j.Set("reasoning", o)
	}
}
