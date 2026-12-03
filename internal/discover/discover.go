// Package discover finds AI providers already configured on this machine and describes them as router-mux providers.
//
// Read-only. API keys are never copied: a candidate carries a reference (env:NAME, or key:<file>#<path>).
package discover

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/fileformats"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

type Candidate struct {
	Name         string
	Kind         string
	BaseURL      string
	APIKey       string
	Source       string
	Models       []string
	Notes        []string
	Experimental bool
}

type Skip struct {
	C      Candidate
	Reason string
}

type localServer struct {
	Name string
	Port int
	Hint string
}

var localServers = []localServer{{"ollama", 11434, "Ollama"}, {"lmstudio", 1234, "LM Studio"}, {"llamacpp", 8080, "llama.cpp server"}, {"vllm", 8000, "vLLM"}, {"litellm", 4000, "LiteLLM"}, {"9router", 20128, "9Router"}, {"jan", 1337, "Jan"}}
var envProviders = []struct{ Env, Name, Kind, URL string }{{"OPENAI_API_KEY", "openai", "openai", "https://api.openai.com/v1"}, {"ANTHROPIC_API_KEY", "anthropic", "anthropic", "https://api.anthropic.com"}, {"OPENROUTER_API_KEY", "openrouter", "openai", "https://openrouter.ai/api/v1"}, {"GEMINI_API_KEY", "gemini", "openai", "https://generativelanguage.googleapis.com/v1beta/openai"}, {"GOOGLE_API_KEY", "gemini", "openai", "https://generativelanguage.googleapis.com/v1beta/openai"}, {"GROQ_API_KEY", "groq", "openai", "https://api.groq.com/openai/v1"}, {"DEEPSEEK_API_KEY", "deepseek", "openai", "https://api.deepseek.com"}, {"MISTRAL_API_KEY", "mistral", "openai", "https://api.mistral.ai/v1"}, {"TOGETHER_API_KEY", "together", "openai", "https://api.together.xyz/v1"}, {"FIREWORKS_API_KEY", "fireworks", "openai", "https://api.fireworks.ai/inference/v1"}, {"XAI_API_KEY", "xai", "openai", "https://api.x.ai/v1"}, {"CEREBRAS_API_KEY", "cerebras", "openai", "https://api.cerebras.ai/v1"}, {"MOONSHOT_API_KEY", "moonshot", "openai", "https://api.moonshot.ai/v1"}, {"NVIDIA_API_KEY", "nvidia", "openai", "https://integrate.api.nvidia.com/v1"}}

var (
	slugRE   = regexp.MustCompile(`[^a-z0-9._-]+`)
	keyEnvRE = regexp.MustCompile(`^(?:\{env:([A-Za-z_][A-Za-z0-9_]*)\}|\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?)$`)
	fileRE   = regexp.MustCompile(`^\{file:(.+)\}$`)
	upperRE  = regexp.MustCompile(`^[A-Z][A-Z0-9_]{3,}$`)
	nonAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)
)

// Slug lowercases and restricts s to a provider-name charset (Python: re.sub + strip("-.") + [:39]).
func Slug(s string) string {
	s = strings.Trim(slugRE.ReplaceAllString(strings.ToLower(s), "-"), "-.")
	if r := []rune(s); len(r) > 39 {
		s = string(r[:39])
	}
	if s == "" {
		return "provider"
	}
	return s
}

func NormURL(u string) string {
	u = strings.TrimRight(strings.TrimSpace(u), "/")
	return strings.ToLower(strings.TrimSuffix(u, "/v1"))
}

// IsMux reports whether url points at the mux's own loopback port.
func IsMux(raw string, muxPort int) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "127.0.0.1", "localhost", "::1", "0.0.0.0":
	default:
		return false
	}
	port := 80
	if ps := u.Port(); ps != "" {
		port, _ = strconv.Atoi(ps)
	}
	return port == muxPort
}

func keyRef(v, path, dotted string) string {
	if v == "" {
		return ""
	}
	if m := keyEnvRE.FindStringSubmatch(v); m != nil {
		if m[1] != "" {
			return "env:" + m[1]
		}
		return "env:" + m[2]
	}
	if m := fileRE.FindStringSubmatch(v); m != nil {
		return "file:" + m[1]
	}
	if strings.HasPrefix(v, "!") {
		return "cmd:" + strings.TrimSpace(v[1:])
	}
	return "key:" + path + "#" + dotted
}

// ---- value helpers (Python truthiness on loaded config) ----------------------------------------------------------------
func load(path string) any {
	v, err := fileformats.LoadOrdered(path)
	if err != nil {
		return nil
	}
	return v
}

func obj(v any) *jsonx.Object { o, _ := v.(*jsonx.Object); return o }

// str is str(v) for a scalar and "" for null/containers (callers only test truthiness or use text values).
func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		if x {
			return "True"
		}
		return "False"
	}
	return fmt.Sprint(v)
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, _ := x.Float64()
		return f != 0
	case []any:
		return len(x) > 0
	case *jsonx.Object:
		return x.Len() > 0
	}
	return true
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// ---- adapters ----------------------------------------------------------------------------------------------------------
func fromCodex(home string) []Candidate {
	p := filepath.Join(home, ".codex", "config.toml")
	d := obj(load(p))
	var out []Candidate
	mp := obj(d.Val("model_providers"))
	for _, pid := range mp.Keys() {
		v := obj(mp.Val(pid))
		if v == nil || !truthy(v.Val("base_url")) {
			continue
		}
		key := ""
		if truthy(v.Val("env_key")) {
			key = "env:" + str(v.Val("env_key"))
		} else if truthy(v.Val("experimental_bearer_token")) {
			key = "key:" + p + "#model_providers." + pid + ".experimental_bearer_token"
		}
		wire := "chat"
		if v.Has("wire_api") {
			wire = str(v.Val("wire_api"))
		}
		out = append(out, Candidate{Name: Slug(pid), Kind: "openai", BaseURL: str(v.Val("base_url")), APIKey: key, Source: "codex", Notes: []string{"wire_api=" + wire}})
	}
	if exists(filepath.Join(home, ".codex", "auth.json")) {
		out = append(out, Candidate{Name: "codex", Kind: "codex-login", Source: "codex", Notes: []string{"ChatGPT login (no API key); may violate the provider's terms"}, Experimental: true})
	}
	return out
}

func fromOpencode(home string) []Candidate {
	var out []Candidate
	for _, name := range []string{"opencode.jsonc", "opencode.json"} {
		p := filepath.Join(home, ".config", "opencode", name)
		d := obj(load(p))
		prov := obj(d.Val("provider"))
		for _, pid := range prov.Keys() {
			v := obj(prov.Val(pid))
			opts := obj(v.Val("options"))
			u := opts.Val("baseURL")
			if !truthy(u) {
				u = opts.Val("baseUrl")
			}
			if !truthy(u) {
				continue
			}
			kind := "openai"
			if strings.Contains(str(v.Val("npm")), "anthropic") {
				kind = "anthropic"
			}
			out = append(out, Candidate{Name: Slug(pid), Kind: kind, BaseURL: str(u), APIKey: keyRef(str(opts.Val("apiKey")), p, "provider."+pid+".options.apiKey"),
				Source: "opencode", Models: obj(v.Val("models")).Keys()})
		}
	}
	return out
}

func yamlWarn(path string) string { return "" } // YAML is built in: there is no optional PyYAML dependency

func fromOmp(home string) []Candidate {
	p := filepath.Join(home, ".omp", "agent", "models.yml")
	if !exists(p) {
		return nil
	}
	d := obj(load(p))
	prov := obj(d.Val("providers"))
	var out []Candidate
	for _, pid := range prov.Keys() {
		v := obj(prov.Val(pid))
		if v == nil || !truthy(v.Val("baseUrl")) {
			continue
		}
		kind := "openai"
		if strings.Contains(str(v.Val("api")), "anthropic") {
			kind = "anthropic"
		}
		raw := str(v.Val("apiKey"))
		ref := keyRef(raw, p, "providers."+pid+".apiKey")
		if upperRE.MatchString(raw) {
			ref = "env:" + raw
		}
		var models []string
		for _, m := range v.Arr("models") {
			if mo := obj(m); mo != nil && truthy(mo.Val("id")) {
				models = append(models, str(mo.Val("id")))
			}
		}
		out = append(out, Candidate{Name: Slug(pid), Kind: kind, BaseURL: str(v.Val("baseUrl")), APIKey: ref, Source: "omp", Models: models})
	}
	return out
}

func fromZed(home string) []Candidate {
	p := filepath.Join(home, ".config", "zed", "settings.json")
	lm := obj(obj(load(p)).Val("language_models"))
	var out []Candidate
	oc := obj(lm.Val("openai_compatible"))
	for _, pid := range oc.Keys() {
		v := obj(oc.Val(pid))
		if v == nil || !truthy(v.Val("api_url")) {
			continue
		}
		var models []string
		for _, m := range v.Arr("available_models") {
			if mo := obj(m); mo != nil {
				models = append(models, str(mo.Val("name")))
			}
		}
		out = append(out, Candidate{Name: Slug(pid), Kind: "openai", BaseURL: str(v.Val("api_url")), APIKey: "env:" + strings.ToUpper(nonAlnum.ReplaceAllString(pid, "_")) + "_API_KEY",
			Source: "zed", Models: models, Notes: []string{"Zed keeps the key in its keychain: export it as the env var shown, or edit api_key"}})
	}
	for _, e := range [][2]string{{"openai", "openai"}, {"anthropic", "anthropic"}} {
		if v := obj(lm.Val(e[0])); v != nil && truthy(v.Val("api_url")) {
			out = append(out, Candidate{Name: "zed-" + e[0], Kind: e[1], BaseURL: str(v.Val("api_url")), Source: "zed"})
		}
	}
	return out
}

func fromHermes(home string) []Candidate {
	p := filepath.Join(home, ".hermes", "config.yaml")
	if !exists(p) {
		return nil
	}
	d := obj(load(p))
	type entry struct {
		id string
		v  *jsonx.Object
	}
	var entries []entry
	prov := obj(d.Val("providers"))
	for _, k := range prov.Keys() {
		if o, ok := prov.Val(k).(*jsonx.Object); ok {
			entries = append(entries, entry{k, o})
		} else {
			entries = append(entries, entry{k, nil})
		}
	}
	for _, it := range d.Arr("custom_providers") {
		if o := obj(it); o != nil {
			id := str(o.Val("name"))
			if id == "" {
				id = "custom"
			}
			entries = append(entries, entry{id, o})
		}
	}
	var out []Candidate
	for _, e := range entries {
		v := e.v
		if v == nil || !(truthy(v.Val("base_url")) || truthy(v.Val("api"))) {
			continue
		}
		var key string
		if truthy(v.Val("key_env")) {
			key = "env:" + str(v.Val("key_env"))
		} else {
			key = keyRef(str(v.Val("api_key")), p, "providers."+e.id+".api_key")
		}
		base := str(v.Val("base_url"))
		if base == "" {
			base = str(v.Val("api"))
		}
		var models []string
		if mo := obj(v.Val("models")); mo != nil {
			models = mo.Keys()
		}
		out = append(out, Candidate{Name: Slug(e.id), Kind: "openai", BaseURL: base, APIKey: key, Source: "hermes", Models: models})
	}
	return out
}

func fromClaudeCode(home string) []Candidate {
	p := filepath.Join(home, ".claude", "settings.json")
	e := obj(obj(load(p)).Val("env"))
	var out []Candidate
	if truthy(e.Val("ANTHROPIC_BASE_URL")) {
		key := ""
		if truthy(e.Val("ANTHROPIC_AUTH_TOKEN")) {
			key = "key:" + p + "#env.ANTHROPIC_AUTH_TOKEN"
		} else if truthy(e.Val("ANTHROPIC_API_KEY")) {
			key = "key:" + p + "#env.ANTHROPIC_API_KEY"
		}
		out = append(out, Candidate{Name: "claude-code", Kind: "anthropic", BaseURL: str(e.Val("ANTHROPIC_BASE_URL")), APIKey: key, Source: "claude-code"})
	}
	if exists(filepath.Join(home, ".claude", ".credentials.json")) {
		out = append(out, Candidate{Name: "claude-login", Kind: "claude-oauth", Source: "claude-code", Notes: []string{"Claude Code login (no API key); may violate the provider's terms"}, Experimental: true})
	}
	return out
}

func fromEnv(env func(string) string) []Candidate {
	override := map[string]string{"openai": env("OPENAI_BASE_URL"), "anthropic": env("ANTHROPIC_BASE_URL")}
	var out []Candidate
	for _, e := range envProviders {
		if env(e.Env) != "" {
			base := override[e.Name]
			if base == "" {
				base = e.URL
			}
			out = append(out, Candidate{Name: e.Name, Kind: e.Kind, BaseURL: base, APIKey: "env:" + e.Env, Source: "env"})
		}
	}
	return out
}

// ProbeLocal asks the usual local server ports for their model lists (in parallel, results in port-table order).
func ProbeLocal(timeout time.Duration) []Candidate {
	res := make([]*Candidate, len(localServers))
	var wg sync.WaitGroup
	for i, s := range localServers {
		wg.Add(1)
		go func(i int, s localServer) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("http://127.0.0.1:%d/v1/models", s.Port), nil)
			req.Header.Set("User-Agent", "router-mux")
			r, err := (&http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: timeout}).DialContext}}).Do(req)
			if err != nil {
				return
			}
			defer r.Body.Close()
			if r.StatusCode >= 400 {
				return
			}
			var d struct {
				Data []struct {
					ID *string `json:"id"`
				} `json:"data"`
			}
			if json.NewDecoder(r.Body).Decode(&d) != nil {
				return
			}
			ids := []string{}
			for _, m := range d.Data {
				if m.ID != nil {
					ids = append(ids, *m.ID)
				}
			}
			if len(ids) > 20 {
				ids = ids[:20]
			}
			res[i] = &Candidate{Name: s.Name, Kind: "openai", BaseURL: fmt.Sprintf("http://127.0.0.1:%d/v1", s.Port), Source: "local", Models: ids, Notes: []string{fmt.Sprintf("%s on :%d", s.Hint, s.Port)}}
		}(i, s)
	}
	wg.Wait()
	var out []Candidate
	for _, c := range res {
		if c != nil {
			out = append(out, *c)
		}
	}
	return out
}

// Options for Discover. Home "" means the user's home; Env nil means the process environment; Probe uses ProbeLocal when nil.
type Options struct {
	Home     string
	Env      func(string) string
	MuxPort  int
	Probe    bool
	ProbeFn  func() []Candidate
	Sources  []string
	Existing []string
}

var adapterOrder = []string{"codex", "opencode", "omp", "zed", "hermes", "claude-code", "env"}

func has(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Discover returns (candidates, skipped, warnings). It dedupes by (kind, base url); names are made unique and never collide with Existing.
func Discover(o Options) ([]Candidate, []Skip, []string) {
	home := o.Home
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	env := o.Env
	if env == nil {
		env = os.Getenv
	}
	port := o.MuxPort
	if port == 0 {
		port = 18780
	}
	var found []Candidate
	for _, name := range adapterOrder {
		if len(o.Sources) > 0 && !has(o.Sources, name) {
			continue
		}
		switch name {
		case "codex":
			found = append(found, fromCodex(home)...)
		case "opencode":
			found = append(found, fromOpencode(home)...)
		case "omp":
			found = append(found, fromOmp(home)...)
		case "zed":
			found = append(found, fromZed(home)...)
		case "hermes":
			found = append(found, fromHermes(home)...)
		case "claude-code":
			found = append(found, fromClaudeCode(home)...)
		case "env":
			found = append(found, fromEnv(env)...)
		}
	}
	if o.Probe && (len(o.Sources) == 0 || has(o.Sources, "local")) {
		if o.ProbeFn != nil {
			found = append(found, o.ProbeFn()...)
		} else {
			found = append(found, ProbeLocal(600*time.Millisecond)...)
		}
	}
	taken := map[string]bool{}
	for _, n := range o.Existing {
		taken[n] = true
	}
	seen := map[[2]string]int{}
	var out []Candidate
	var skipped []Skip
	for _, c := range found {
		if c.BaseURL != "" && IsMux(c.BaseURL, port) {
			skipped = append(skipped, Skip{c, "points at this router-mux"})
			continue
		}
		k := [2]string{c.Kind, c.Name}
		if c.BaseURL != "" {
			k = [2]string{c.Kind, NormURL(c.BaseURL)}
		}
		if i, ok := seen[k]; ok {
			first := &out[i]
			if first.APIKey == "" && c.APIKey != "" {
				first.APIKey = c.APIKey
			}
			first.Notes = append(first.Notes, "also in "+c.Source)
			if len(first.Models) == 0 && len(c.Models) > 0 {
				first.Models = c.Models
			}
			continue
		}
		name, i := c.Name, 2
		for taken[name] {
			if i == 2 {
				name = c.Name + "-" + c.Source
			} else {
				name = c.Name + "-" + c.Source + strconv.Itoa(i)
			}
			i++
		}
		c.Name = name
		taken[name] = true
		seen[k] = len(out)
		out = append(out, c)
	}
	return out, skipped, nil
}

func q(s string) string { return string(jsonx.MustMarshalPy(s)) }

// Render creates the router-mux TOML provider block; it contains references only.
func Render(c Candidate) string {
	head := "# discovered from " + c.Source
	if len(c.Notes) > 0 {
		head += " (" + strings.Join(c.Notes, "; ") + ")"
	}
	lines := []string{head, "[providers." + c.Name + "]", "kind = " + q(c.Kind)}
	if c.BaseURL != "" {
		lines = append(lines, "base_url = "+q(c.BaseURL))
	}
	if c.APIKey != "" {
		lines = append(lines, "api_key = "+q(c.APIKey))
	}
	if c.Experimental {
		lines = append(lines, "# accept_risk = true  # uncomment to opt in; see SECURITY.md", "enabled = false")
	}
	return strings.Join(lines, "\n") + "\n"
}
