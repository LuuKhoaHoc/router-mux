package cli

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/discover"
	"github.com/LuuKhoaHoc/router-mux/internal/effort"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/ledger"
	"github.com/LuuKhoaHoc/router-mux/internal/link"
	"github.com/LuuKhoaHoc/router-mux/internal/paths"
	"github.com/LuuKhoaHoc/router-mux/internal/secrets"
	"github.com/LuuKhoaHoc/router-mux/internal/state"
)

func (c *ctx) cfg() *config.Config { return config.Load(c.config) }

// needCfg is the config, or exit code 2 after printing its errors.
func (c *ctx) needCfg() (*config.Config, bool) {
	cfg := c.cfg()
	if len(cfg.Errors) > 0 {
		for _, e := range cfg.Errors {
			c.errf("error: %s", e)
		}
		return nil, false
	}
	return cfg, true
}

// token is the mux token: the token file, else ROUTER_MUX_TOKEN.
func token(cfg *config.Config) string {
	tf := cfg.Section("auth").Str("token_file")
	if tf == "" {
		tf = paths.TokenFile()
	}
	if b, err := os.ReadFile(paths.Expand(tf)); err == nil {
		return strings.TrimSpace(string(b))
	}
	return os.Getenv("ROUTER_MUX_TOKEN")
}

func muxURL(cfg *config.Config) string {
	s := cfg.Server()
	host := s.Str("host")
	if host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return fmt.Sprintf("http://%s:%d/v1", host, s.Int("port", 18780))
}

func muxGet(cfg *config.Config, path string, timeout time.Duration) (any, error) {
	req, err := http.NewRequest("GET", strings.TrimSuffix(muxURL(cfg), "/v1")+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token(cfg))
	req.Header.Set("User-Agent", "router-mux")
	r, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if r.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTPError")
	}
	return jsonx.Parse(b)
}

func newToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ---- commands ----------------------------------------------------------------------------------------------------------
func cmdInit(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "init", bools: []string{"force"}}, args)
	if done {
		return rc
	}
	force := p.bools["force"]
	if err := os.MkdirAll(paths.ConfigDir(), 0o755); err != nil {
		c.errf("error: %v", err)
		return 1
	}
	cf := paths.ConfigFile()
	if _, err := os.Stat(cf); err == nil && !force {
		c.outf("config exists: %s (kept)", cf)
	} else {
		if err := paths.WritePrivate(cf, config.Template); err != nil {
			c.errf("error: %v", err)
			return 1
		}
		c.outf("wrote %s", cf)
	}
	tf := paths.TokenFile()
	if _, err := os.Stat(tf); err == nil && !force {
		c.outf("token exists: %s (kept)", tf)
	} else {
		if err := paths.WritePrivate(tf, newToken()+"\n"); err != nil {
			c.errf("error: %v", err)
			return 1
		}
		c.outf("wrote %s (mode 600). Clients send it as the API key: `router-mux token` prints it", tf)
	}
	c.outf("\nnext:\n  router-mux discover --write     add the providers found on this machine\n" +
		"  router-mux doctor               check the setup\n  router-mux serve                start the mux (or: router-mux service install)\n" +
		"  router-mux link codex           plug it into a tool (diff first, then --apply)")
	return 0
}

func cmdToken(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "token", bools: []string{"rotate"}}, args)
	if done {
		return rc
	}
	if p.bools["rotate"] {
		tf := paths.TokenFile()
		if err := paths.WritePrivate(tf, newToken()+"\n"); err != nil {
			c.errf("error: %v", err)
			return 1
		}
		c.errf("rotated %s: update the tools that hold the old token (router-mux link <tool> --apply)", tf)
	}
	c.outf("%s", token(config.Load("")))
	return 0
}

func cmdDoctor(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "doctor", bools: []string{"online"}}, args)
	if done {
		return rc
	}
	cfg := c.cfg()
	bad := 0
	line := func(ok *bool, format string, a ...any) {
		tag := "warn"
		switch {
		case ok == nil:
		case *ok:
			tag = "ok  "
		default:
			tag, bad = "FAIL", bad+1
		}
		c.outf("%s  %s", tag, fmt.Sprintf(format, a...))
	}
	yes, no := true, false
	b := func(v bool) *bool { return &v }
	if _, err := os.Stat(cfg.Path); err == nil {
		line(&yes, "config %s", cfg.Path)
	} else {
		line(&no, "config %s", cfg.Path)
	}
	for _, e := range cfg.Errors {
		line(&no, "%s", e)
	}
	for _, w := range cfg.Warnings {
		line(nil, "%s", w)
	}
	required := config.Truthy(cfg.Section("auth")["required"])
	tf := paths.TokenFile()
	if st, err := os.Stat(tf); err == nil {
		mode := st.Mode().Perm()
		okMode := mode&0o077 == 0
		sfx := ""
		if !okMode {
			sfx = " (should be 600)"
		}
		line(b(okMode), "token file %s mode %o%s", tf, mode, sfx)
	} else if required {
		line(&no, "no token file %s: run `router-mux init`", tf)
	} else {
		line(nil, "no token file %s: run `router-mux init`", tf)
	}
	provs := cfg.Providers()
	for _, name := range cfg.ProviderNames {
		pt, ok := provs[name]
		if !ok {
			continue
		}
		kind := "None"
		if k, ok := pt["kind"].(string); ok {
			kind = k
		}
		if v, ok := pt["enabled"].(bool); ok && !v {
			line(nil, "provider %s: disabled", name)
			continue
		}
		ref := ""
		if s, ok := pt["api_key"].(string); ok {
			ref = s
		}
		if (kind == "openai" || kind == "anthropic") && ref != "" {
			if _, err := secrets.Resolve(ref, true); err != nil {
				line(&no, "provider %s: %v", name, err)
			} else {
				line(&yes, "provider %s (%s): key %s resolves", name, kind, secrets.Describe(ref))
			}
			continue
		}
		msg := fmt.Sprintf("provider %s (%s)", name, kind)
		if has(config.Experimental, kind) {
			msg += " EXPERIMENTAL, personal login"
		}
		if kind != "openai" && kind != "anthropic" {
			line(&yes, "%s", msg)
		} else {
			line(nil, "%s", msg)
		}
	}
	if len(provs) == 0 {
		line(nil, "no providers yet: router-mux discover --write")
	}
	runErr := func() error {
		if _, err := muxGet(cfg, "/healthz", 5*time.Second); err != nil {
			return err
		}
		line(&yes, "mux is running at %s", muxURL(cfg))
		if p.bools["online"] {
			st, err := muxGet(cfg, "/v1/mux/status", 5*time.Second)
			if err != nil {
				return err
			}
			if so, ok := st.(*jsonx.Object); ok {
				pr := so.Obj("providers")
				for _, n := range pr.Keys() {
					line(&yes, "mux knows provider %s (%s)", n, fmt.Sprint(pr.Val(n)))
				}
			}
			ms, err := muxGet(cfg, "/v1/models", 20*time.Second)
			if err != nil {
				return err
			}
			n := 0
			if mo, ok := ms.(*jsonx.Object); ok {
				n = len(mo.Arr("data"))
			}
			if n > 0 {
				line(&yes, "/v1/models lists %d models", n)
			} else {
				line(nil, "/v1/models lists %d models", n)
			}
		}
		return nil
	}()
	if runErr != nil {
		line(nil, "mux is not running at %s (%s)", muxURL(cfg), errName(runErr))
	}
	if bad > 0 {
		return 1
	}
	return 0
}

func errName(err error) string {
	if err.Error() == "HTTPError" {
		return "HTTPError"
	}
	return "URLError"
}

func cmdProviders(c *ctx, args []string) int {
	if _, rc, done := c.parse(spec{name: "providers"}, args); done {
		return rc
	}
	cfg, ok := c.needCfg()
	if !ok {
		return 2
	}
	provs := cfg.Providers()
	for _, name := range cfg.ProviderNames {
		p, ok := provs[name]
		if !ok {
			continue
		}
		kind := "None"
		if k, ok := p["kind"]; ok {
			kind = pyStr(k)
		}
		flags := []string{"kind=" + kind}
		if config.Truthy(p["base_url"]) {
			flags = append(flags, "url="+pyStr(p["base_url"]))
		}
		if v, ok := p["enabled"].(bool); ok && !v {
			flags = append(flags, "disabled")
		}
		if config.Truthy(p["fast"]) {
			flags = append(flags, "fast")
		}
		l := padR(name, 16) + " " + strings.Join(flags, " ")
		if config.Truthy(p["api_key"]) {
			l += "  key=" + secrets.Describe(pyStr(p["api_key"]))
		}
		c.outf("%s", l)
	}
	return 0
}

// pyStr is str(v) for the scalar values TOML holds.
func pyStr(v any) string {
	switch x := v.(type) {
	case bool:
		if x {
			return "True"
		}
		return "False"
	case string:
		return x
	}
	return fmt.Sprint(v)
}

func cmdModels(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "models", pos: []posArg{{name: "provider", optional: true}}}, args)
	if done {
		return rc
	}
	cfg, ok := c.needCfg()
	if !ok {
		return 2
	}
	res, err := muxGet(cfg, "/v1/models", 30*time.Second)
	if err != nil {
		c.errf("error: %v", err)
		return 1
	}
	o, _ := res.(*jsonx.Object)
	for _, m := range o.Arr("data") {
		mo, _ := m.(*jsonx.Object)
		id := mo.Str("id")
		if p.pos[0] == "" || strings.HasPrefix(id, p.pos[0]+"/") {
			c.outf("%s", id)
		}
	}
	return 0
}

func cmdDiscover(c *ctx, args []string) int {
	srcs := append(append([]string{}, "codex", "opencode", "omp", "zed", "hermes", "claude-code", "env"), "local")
	p, rc, done := c.parse(spec{name: "discover", bools: []string{"write", "no-probe"}, multi: []string{"source"}, choices: map[string][]string{"source": srcs}}, args)
	if done {
		return rc
	}
	cfg := c.cfg()
	provs := cfg.Providers()
	existing := append([]string{}, cfg.ProviderNames...)
	cands, skipped, warns := discover.Discover(discover.Options{MuxPort: cfg.Server().Int("port", 18780), Probe: !p.bools["no-probe"], Sources: p.multi["source"], Existing: existing})
	var fresh []discover.Candidate
	for _, cd := range cands {
		dup := false
		for _, pt := range provs {
			if cd.BaseURL != "" && discover.NormURL(cd.BaseURL) == discover.NormURL(pt.Str("base_url")) && cd.Kind == pt.Str("kind") {
				dup = true
			}
		}
		if !dup {
			fresh = append(fresh, cd)
		}
	}
	for _, w := range warns {
		c.errf("warn: %s", w)
	}
	for _, s := range skipped {
		c.outf("skip   %s %s %s", padR(s.C.Name, 14), padR(s.C.Source, 11), s.Reason)
	}
	if len(fresh) == 0 {
		c.outf("nothing new found")
		return 0
	}
	for _, cd := range fresh {
		keyinfo := "no key"
		if cd.APIKey != "" {
			keyinfo = "key=" + cd.APIKey
		}
		extra := ""
		if len(cd.Notes) > 0 {
			extra = "  [" + strings.Join(cd.Notes, "; ") + "]"
		}
		exp := ""
		if cd.Experimental {
			exp = " EXPERIMENTAL"
		}
		base := cd.BaseURL
		if base == "" {
			base = "-"
		}
		c.outf("found  %s %s %s %s %s%s%s", padR(cd.Name, 14), padR(cd.Source, 11), padR(cd.Kind, 12), padR(base, 44), keyinfo, exp, extra)
	}
	if !p.bools["write"] {
		c.outf("\nnothing written: add --write to append these to the config (keys stay references, never copied)")
		return 0
	}
	cf := cfg.Path
	if cf == "" {
		cf = paths.ConfigFile()
	}
	text := config.Template
	if b, err := os.ReadFile(cf); err == nil {
		text = string(b)
	}
	var rendered []string
	for _, cd := range fresh {
		rendered = append(rendered, discover.Render(cd))
	}
	add := "\n# ---- added by `router-mux discover` ----\n" + strings.Join(rendered, "\n")
	if err := paths.WritePrivate(cf, strings.TrimRight(text, "\n")+"\n"+add); err != nil {
		c.errf("error: %v", err)
		return 1
	}
	c.outf("\nappended %d providers to %s", len(fresh), cf)
	later := config.Load(cf)
	for _, e := range later.Errors {
		c.errf("error: %s", e)
	}
	if len(later.Errors) > 0 {
		return 1
	}
	return 0
}

func cmdLink(c *ctx, args []string, undo bool) int {
	name := "link"
	s := spec{name: "link", bools: []string{"apply", "env"}, pos: []posArg{{name: "tool", choices: append(append([]string{}, link.Harnesses...), "all")}}}
	if undo {
		name = "unlink"
		s = spec{name: "unlink", bools: []string{"apply"}, pos: s.pos}
	}
	_ = name
	p, rc, done := c.parse(s, args)
	if done {
		return rc
	}
	cfg := c.cfg()
	tok := token(cfg)
	if tok == "" {
		c.errf("error: no token: run `router-mux init` first")
		return 2
	}
	tool := p.pos[0]
	tools := []string{tool}
	if tool == "all" {
		tools = link.Harnesses
	}
	rc = 0
	for _, t := range tools {
		var plan link.Plan
		var err error
		if undo {
			plan, err = link.PlanUnlink(t, "")
		} else {
			plan, err = link.PlanLink(t, "", muxURL(cfg), tok, p.bools["env"], nil, false)
		}
		if err != nil {
			if _, ok := err.(link.LinkError); ok {
				c.errf("%s: %v", t, err)
				rc = 1
				continue
			}
			c.errf("error: %v", err)
			return 1
		}
		if tool == "all" && !undo {
			if _, err := os.Stat(filepath.Dir(plan.Path)); err != nil {
				c.outf("%s: not installed (%s missing), skipped", t, filepath.Dir(plan.Path))
				continue
			}
		}
		c.outf("== %s: %s", t, plan.Path)
		if !plan.Changed() {
			c.outf("   nothing to change")
			continue
		}
		c.outf("%s", strings.ReplaceAll(plan.Diff(), tok, "<token>"))
		if p.bools["apply"] {
			bak, err := link.Apply(plan, !undo)
			if err != nil {
				c.errf("error: %v", err)
				return 1
			}
			verb := "linked"
			if undo {
				verb = "unlinked"
			}
			msg := "   " + verb
			if bak != "" {
				msg += " (backup: " + bak + ")"
			}
			c.outf("%s", msg)
		}
		if !undo {
			for _, n := range plan.Notes {
				c.outf("   note: %s", n)
			}
		}
	}
	if !p.bools["apply"] {
		c.outf("\nthis was a dry run: add --apply to write the change")
	}
	return rc
}

// scope maps --client/--provider/--model to a state scope.
func scope(p *parsed) (string, string) {
	switch {
	case p.strs["client"] != "":
		return "clients", p.strs["client"]
	case p.strs["provider"] != "":
		return "providers", p.strs["provider"]
	case p.strs["model"] != "":
		return "models", p.strs["model"]
	}
	return "default", ""
}

// orderedJSON is json.dumps of a state/config section: the listed keys first, the rest sorted, entries dropped by keep.
func orderedJSON(m map[string]any, order []string, keep func(any) bool) string {
	o := jsonx.NewObject()
	seen := map[string]bool{}
	add := func(k string) {
		if v, ok := m[k]; ok && !seen[k] && keep(v) {
			o.Set(k, v)
		}
		seen[k] = true
	}
	for _, k := range order {
		add(k)
	}
	var rest []string
	for k := range m {
		if !seen[k] {
			rest = append(rest, k)
		}
	}
	sort.Strings(rest)
	for _, k := range rest {
		add(k)
	}
	return string(jsonx.MustMarshalPy(o))
}

func notNoneOrEmptyMap(v any) bool {
	if v == nil {
		return false
	}
	if m, ok := v.(map[string]any); ok && len(m) == 0 {
		return false
	}
	if m, ok := v.(config.Table); ok && len(m) == 0 {
		return false
	}
	return true
}

func cmdEffort(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "effort", strs: []string{"client", "provider", "model"},
		pos: []posArg{{name: "action", optional: true, def: "show", choices: []string{"show", "set", "clear", "force"}}, {name: "level", optional: true}}}, args)
	if done {
		return rc
	}
	action, level := p.pos[0], p.pos[1]
	sf := paths.StateFile()
	switch action {
	case "set":
		if !has(effort.Order, level) {
			c.errf("error: level must be one of %s", strings.Join(effort.Order, ", "))
			return 2
		}
		sc, key := scope(p)
		if _, err := state.Update("effort", sc, key, level, sf); err != nil {
			c.errf("error: %v", err)
			return 1
		}
	case "clear":
		sc, key := scope(p)
		if _, err := state.Update("effort", sc, key, nil, sf); err != nil {
			c.errf("error: %v", err)
			return 1
		}
	case "force":
		if _, err := state.Update("effort", "force", "", level == "on", sf); err != nil {
			c.errf("error: %v", err)
			return 1
		}
	}
	st := state.Load(sf, 0)["effort"]
	cfg := c.cfg()
	c.outf("state   %s", orderedJSON(st, []string{"default", "clients", "providers", "models", "force"}, config.Truthy))
	c.outf("config  %s", orderedJSON(cfg.Section("effort"), []string{"default", "force", "clients", "models"}, config.Truthy))
	c.outf("precedence: #marker in the message > x-mux-effort header > model@suffix > the client's own value > model > provider > client > global default")
	return 0
}

func cmdFast(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "fast", strs: []string{"client", "provider"},
		pos: []posArg{{name: "action", optional: true, def: "show", choices: []string{"show", "on", "off", "auto"}}}}, args)
	if done {
		return rc
	}
	sf := paths.StateFile()
	if a := p.pos[0]; a == "on" || a == "off" || a == "auto" {
		sc, key := scope(p)
		var v any
		switch a {
		case "on":
			v = true
		case "off":
			v = false
		}
		if _, err := state.Update("fast", sc, key, v, sf); err != nil {
			c.errf("error: %v", err)
			return 1
		}
	}
	st := state.Load(sf, 0)["fast"]
	cfg := c.cfg()
	c.outf("state   %s", orderedJSON(st, []string{"default", "clients", "providers"}, notNoneOrEmptyMap))
	c.outf("config  %s", orderedJSON(cfg.Section("fast"), []string{"clients"}, notNoneOrEmptyMap))
	c.outf("states: on / off / auto (auto = the client decides). Only providers with `fast = true` honour it. Header x-mux-fast: 1|0 and model@fast override per request.")
	return 0
}

func sinceTS(s string) (float64, error) {
	if len(s) < 2 {
		return 0, fmt.Errorf("bad --since %q", s)
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	unit := map[byte]float64{'m': 60, 'h': 3600, 'd': 86400}[s[len(s)-1]]
	if err != nil || unit == 0 {
		return 0, fmt.Errorf("--since must look like 30m, 2h or 7d")
	}
	return float64(time.Now().UnixNano())/1e9 - float64(n)*unit, nil
}

func cmdStats(c *ctx, args []string) int {
	p, rc, done := c.parse(spec{name: "stats", strs: []string{"since", "by"}, choices: map[string][]string{"by": {"provider", "client", "model", "endpoint", "status"}}}, args)
	if done {
		return rc
	}
	since, by := p.strs["since"], p.strs["by"]
	if since == "" {
		since = "24h"
	}
	if by == "" {
		by = "provider"
	}
	ts, err := sinceTS(since)
	if err != nil {
		c.errf("error: %v", err)
		return 2
	}
	rows := ledger.Summarize(ledger.Read(ts, ""), by)
	if len(rows) == 0 {
		c.outf("no requests in that window")
		return 0
	}
	c.outf("%s %s %s %s %s %s", padR(by, 24), padL("reqs", 6), padL("err", 4), padL("ttfb ms", 8), padL("total ms", 9), padL("bytes", 10))
	for _, r := range rows {
		c.outf("%s %s %s %s %s %s", padR(r.Key, 24), padL(strconv.Itoa(r.Requests), 6), padL(strconv.Itoa(r.Errors), 4), padL(strconv.Itoa(r.AvgTTFB), 8), padL(strconv.Itoa(r.AvgTotal), 9), padL(strconv.FormatInt(r.Bytes, 10), 10))
	}
	return 0
}
