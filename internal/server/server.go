// Package server is the HTTP front: security gates, routing, effort / fast, redaction, ledger.
//
// Gates, in order: Host header (DNS-rebinding defence) -> Origin header (browsers never get in) -> token.
// Everything after the gates only talks to providers from the config; the client chooses a model, never a host.
package server

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/chatbridge"
	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/effort"
	"github.com/LuuKhoaHoc/router-mux/internal/experimental"
	"github.com/LuuKhoaHoc/router-mux/internal/fast"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/ledger"
	"github.com/LuuKhoaHoc/router-mux/internal/paths"
	"github.com/LuuKhoaHoc/router-mux/internal/provider"
	"github.com/LuuKhoaHoc/router-mux/internal/providers"
	"github.com/LuuKhoaHoc/router-mux/internal/router"
	"github.com/LuuKhoaHoc/router-mux/internal/secrets"
	"github.com/LuuKhoaHoc/router-mux/internal/state"
	"github.com/LuuKhoaHoc/router-mux/internal/version"
)

const jsonType = "application/json"

var localHosts = map[string]bool{"localhost": true, "127.0.0.1": true, "::1": true}

var (
	nonID   = regexp.MustCompile(`[^a-z0-9_.-]+`)
	uaSplit = regexp.MustCompile(`[ /]`)
)

// ClientID is the stable name of the calling tool: Codex sends `originator`, most others a recognisable User-Agent product.
func ClientID(h map[string]string) string {
	o := strings.TrimSpace(h["originator"])
	if o == "" {
		if ua := strings.TrimSpace(h["user-agent"]); ua != "" {
			o = uaSplit.Split(ua, 2)[0]
		}
	}
	o = strings.Trim(nonID.ReplaceAllString(strings.ToLower(o), "_"), "_")
	if o == "" {
		return "unknown"
	}
	return o
}

// EndpointOf classifies the path after /v1.
func EndpointOf(sub string) string {
	path, _, _ := strings.Cut(sub, "?")
	path = strings.TrimRight(path, "/")
	switch path {
	case "/chat/completions":
		return "chat"
	case "/responses":
		return "responses"
	case "/messages", "/messages/count_tokens":
		return "messages"
	case "/models":
		return "models"
	}
	return "other"
}

// App is config + providers, reloaded when config.toml changes (checked at most every 2 s).
type App struct {
	cfgPath string
	fixed   bool

	mu       sync.Mutex
	checked  time.Time
	mtime    int64
	cfg      *config.Config
	provs    *providers.Registry
	literals []secrets.Literal
}

// NewApp loads the config; a config with errors is refused. cfg != nil pins the config (no reload).
func NewApp(cfg *config.Config, cfgPath string) (*App, error) {
	a := &App{cfgPath: cfgPath, fixed: cfg != nil}
	if cfg == nil {
		cfg = config.Load(cfgPath)
	}
	if err := a.load(cfg); err != nil {
		return nil, err
	}
	return a, nil
}

func fileMtime(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return st.ModTime().UnixNano()
}

func (a *App) load(cfg *config.Config) error {
	if len(cfg.Errors) > 0 {
		return errors.New(strings.Join(cfg.Errors, "; "))
	}
	reg := providers.Build(cfg)
	var lits []secrets.Literal
	sec := cfg.Section("security")
	for _, name := range sec.List("redact_env") {
		lits = append(lits, secrets.Literal{Label: name, Value: os.Getenv(name)})
	}
	for _, name := range cfg.ProviderNames {
		p := cfg.Providers()[name]
		ref := p.Str("api_key")
		if secrets.IsRef(ref) {
			if k := strings.SplitN(ref, ":", 2)[0]; k == "env" || k == "file" {
				if v, err := secrets.Resolve(ref, false); err == nil {
					lits = append(lits, secrets.Literal{Label: name + "-key", Value: v})
				}
			}
		}
	}
	a.cfg, a.provs, a.literals = cfg, reg, lits
	if cfg.Path != "" {
		a.mtime = fileMtime(cfg.Path)
	}
	return nil
}

// Current returns the live config and providers, reloading when the file changed.
func (a *App) Current() (*config.Config, *providers.Registry) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fixed || a.cfg.Path == "" {
		return a.cfg, a.provs
	}
	if time.Since(a.checked) >= 2*time.Second {
		a.checked = time.Now()
		if m := fileMtime(a.cfg.Path); m != a.mtime {
			if err := a.load(config.Load(a.cfg.Path)); err != nil {
				a.mtime = m
				fmt.Fprintf(os.Stderr, "[mux] config reload failed, keeping the old one: %s\n", trunc(err.Error(), 300))
			} else {
				fmt.Fprintln(os.Stderr, "[mux] config reloaded")
			}
		}
	}
	return a.cfg, a.provs
}

func trunc(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Tokens are the accepted mux tokens: the token file, ROUTER_MUX_TOKEN, then extra_tokens references.
func (a *App) Tokens(cfg *config.Config) []string {
	auth := cfg.Section("auth")
	tf := auth.Str("token_file")
	if tf == "" {
		tf = paths.TokenFile()
	}
	var out []string
	if b, err := os.ReadFile(paths.Expand(tf)); err == nil {
		out = append(out, strings.TrimSpace(string(b)))
	}
	if v := os.Getenv("ROUTER_MUX_TOKEN"); v != "" {
		out = append(out, v)
	}
	for _, r := range auth.List("extra_tokens") {
		if v, err := secrets.Resolve(r, false); err == nil {
			out = append(out, v)
		}
	}
	keep := out[:0]
	for _, t := range out {
		if t != "" {
			keep = append(keep, t)
		}
	}
	return keep
}

// TokenOK compares against every token: no early exit on the first match.
func (a *App) TokenOK(cfg *config.Config, presented string) bool {
	if presented == "" {
		return false
	}
	ok := 0
	for _, t := range a.Tokens(cfg) {
		ok |= subtle.ConstantTimeCompare([]byte(presented), []byte(t))
	}
	if ok == 0 && config.Truthy(cfg.Section("auth")["accept_codex_login"]) {
		return experimental.IsLoginToken(presented)
	}
	return ok == 1
}

// HostOK is the DNS-rebinding defence.
func HostOK(cfg *config.Config, hostHeader string) bool {
	s := cfg.Server()
	host := strings.ToLower(strings.TrimSpace(hostHeader))
	name := host
	switch {
	case strings.HasPrefix(host, "[") && strings.Contains(host, "]"):
		name = host[1:strings.Index(host, "]")]
	case strings.Count(host, ":") == 1:
		name = host[:strings.LastIndex(host, ":")]
	}
	allowed := map[string]bool{strings.ToLower(strings.Trim(fmt.Sprint(s["host"]), "[]")): true}
	for k := range localHosts {
		allowed[k] = true
	}
	for _, h := range s.List("allowed_hosts") {
		allowed[strings.ToLower(h)] = true
	}
	if allowed[name] {
		return true
	}
	return config.Truthy(s["allow_remote"]) && len(s.List("allowed_hosts")) == 0 // exposed on purpose, token required
}

// OriginOK: a request without Origin is not from a browser.
func OriginOK(cfg *config.Config, origin string) bool {
	if origin == "" {
		return true
	}
	for _, o := range cfg.Server().List("allowed_origins") {
		if o == origin {
			return true
		}
	}
	return false
}

// redact applies the outbound filter to a request body.
func (a *App) redact(cfg *config.Config, j *jsonx.Object) (*jsonx.Object, []string) {
	sec := cfg.Section("security")
	if !config.Truthy(sec["redact_outbound"]) {
		return j, nil
	}
	lits := append([]secrets.Literal{}, a.literals...)
	for _, t := range a.Tokens(cfg) {
		lits = append(lits, secrets.Literal{Label: "mux-token", Value: t})
	}
	text, hits := secrets.Redact(string(jsonx.MustMarshal(j)), lits, sec.Bool("redact_patterns", true))
	if len(hits) == 0 {
		return j, nil
	}
	if o, err := jsonx.ParseObject([]byte(text)); err == nil {
		return o, hits
	}
	return j, hits
}

// recorder wraps the ResponseWriter to remember status, bytes and time to first byte.
type recorder struct {
	http.ResponseWriter
	status int
	n      int64
	first  time.Time
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = 200
	}
	if r.first.IsZero() {
		r.first = time.Now()
	}
	n, err := r.ResponseWriter.Write(b)
	r.n += int64(n)
	return n, err
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Server is the http.Handler.
type Server struct{ App *App }

type reqInfo struct {
	provider, model, endpoint, client, effort, effortSrc string
	fast                                                 *bool
	redacted                                             []string
	hasCfg                                               bool
	cfg                                                  *config.Config
}

func writeJSON(w http.ResponseWriter, code int, body []byte, hdr ...[2]string) {
	w.Header().Set("Content-Type", jsonType)
	for _, h := range hdr {
		w.Header().Set(h[0], h[1])
	}
	w.WriteHeader(code)
	w.Write(body)
}

func writeErr(w http.ResponseWriter, code int, msg, typ string, hdr ...[2]string) {
	if typ == "" {
		typ = "invalid_request_error"
	}
	writeJSON(w, code, jsonx.MustMarshal(jsonx.Obj("error", jsonx.Obj("message", msg, "type", typ))), hdr...)
}

func (s *Server) ServeHTTP(w0 http.ResponseWriter, r *http.Request) {
	rec := &recorder{ResponseWriter: w0}
	t0 := time.Now()
	info := &reqInfo{}
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			fmt.Fprintf(os.Stderr, "[mux] internal error %T: %s\n", p, trunc(fmt.Sprint(p), 300))
			if rec.status == 0 {
				writeErr(rec, 502, fmt.Sprintf("router-mux: %T", p), "upstream_error")
			}
		}
		s.logAndLedger(rec, r, info, t0)
	}()
	cfg, provs := s.App.Current()
	info.cfg, info.hasCfg = cfg, true
	s.handle(rec, r, cfg, provs, info)
}

func (s *Server) logAndLedger(rec *recorder, r *http.Request, info *reqInfo, t0 time.Time) {
	if rec.status >= 400 {
		p, m := info.provider, info.model
		if p == "" {
			p = "-"
		}
		if m == "" {
			m = "-"
		}
		fmt.Fprintf(os.Stderr, "[mux] %d %s %s provider=%s model=%s\n", rec.status, r.Method, r.URL.Path, p, m)
	}
	if !info.hasCfg || !config.Truthy(info.cfg.Section("log")["ledger"]) {
		return
	}
	var ttfb, status, red, ef, es, cl, pr, md, ep any
	if !rec.first.IsZero() {
		ttfb = round(rec.first.Sub(t0))
	}
	if rec.status != 0 {
		status = rec.status
	}
	if len(info.redacted) > 0 {
		a := make([]any, len(info.redacted))
		for i, x := range info.redacted {
			a[i] = x
		}
		red = a
	}
	nz := func(s string) any {
		if s == "" {
			return nil
		}
		return s
	}
	ef, es, cl, pr, md, ep = nz(info.effort), nz(info.effortSrc), nz(info.client), nz(info.provider), nz(info.model), nz(info.endpoint)
	var fa any
	if info.fast != nil {
		fa = *info.fast
	}
	ledger.Record(jsonx.Obj("client", cl, "provider", pr, "model", md, "endpoint", ep, "status", status, "ttfb_ms", ttfb,
		"total_ms", round(time.Since(t0)), "bytes", rec.n, "effort", ef, "effort_src", es, "fast", fa, "redacted", red),
		info.cfg.Section("log").Float("ledger_max_mb", 20), "")
}

func round(d time.Duration) int { return int(d.Seconds()*1000 + 0.5) }

func lowerHeaders(r *http.Request) map[string]string {
	h := make(map[string]string, len(r.Header)+1)
	for k, vs := range r.Header {
		h[strings.ToLower(k)] = vs[len(vs)-1]
	}
	if r.Host != "" {
		h["host"] = r.Host
	}
	return h
}

const tokenMsg = "missing or invalid router-mux token (send it as Authorization: Bearer <token> or x-api-key)"

func (s *Server) handle(w *recorder, r *http.Request, cfg *config.Config, provs *providers.Registry, info *reqInfo) {
	if r.Method == http.MethodOptions { // no CORS: a browser preflight never succeeds
		writeErr(w, 403, "cross-origin requests are not allowed", "forbidden")
		return
	}
	h := lowerHeaders(r)
	if !HostOK(cfg, h["host"]) {
		writeErr(w, 403, "Host header not allowed", "forbidden")
		return
	}
	if !OriginOK(cfg, h["origin"]) {
		writeErr(w, 403, "browser requests are not allowed", "forbidden")
		return
	}
	path := strings.TrimRight(r.URL.Path, "/")
	if path == "" {
		path = "/"
	}
	if path == "/healthz" {
		writeJSON(w, 200, jsonx.MustMarshal(jsonx.Obj("ok", true)))
		return
	}
	if config.Truthy(cfg.Section("auth")["required"]) {
		bearer := h["authorization"]
		var presented string
		if len(bearer) >= 7 && strings.EqualFold(bearer[:7], "bearer ") {
			presented = strings.TrimSpace(bearer[7:])
		} else {
			presented = strings.TrimSpace(h["x-api-key"])
		}
		if !s.App.TokenOK(cfg, presented) {
			writeErr(w, 401, tokenMsg, "authentication_error", [2]string{"WWW-Authenticate", "Bearer"})
			return
		}
	}
	sub := path
	if strings.HasPrefix(path, "/v1/") || path == "/v1" {
		sub = path[3:]
	}
	if path == "/v1/mux/status" {
		pm := jsonx.NewObject()
		for _, n := range provs.Names() {
			pm.Set(n, provs.Get(n).Kind())
		}
		st := state.Load("", 0)
		so := jsonx.NewObject()
		for _, k := range sortedKeys(st) {
			so.Set(k, toObj(st[k]))
		}
		writeJSON(w, 200, jsonx.MustMarshal(jsonx.Obj("version", version.Version, "providers", pm, "state", so)))
		return
	}
	if r.URL.RawQuery != "" {
		sub += "?" + r.URL.RawQuery
	}
	endpoint := EndpointOf(sub)
	info.endpoint, info.client = endpoint, ClientID(h)
	if endpoint == "models" && r.Method == http.MethodGet {
		_, anth := h["anthropic-version"]
		s.models(w, r, cfg, provs, anth)
		return
	}
	pm := strings.Split(strings.Trim(strings.SplitN(sub, "?", 2)[0], "/"), "/")
	if r.Method == http.MethodGet && len(pm) == 2 && pm[1] == "models" && provs.Has(pm[0]) { // /v1/<provider>/models
		raw, err := provs.Get(pm[0]).RawModels(r.Context())
		if err != nil {
			writeErr(w, 502, fmt.Sprintf("[%s] %s", pm[0], trunc(errName(err)+": "+err.Error(), 200)), "upstream_error")
			return
		}
		writeJSON(w, 200, raw)
		return
	}
	var body []byte
	if r.Method == "POST" || r.Method == "PUT" || r.Method == "PATCH" || r.Method == "DELETE" {
		limit := int64(cfg.Server().Int("max_body_mb", 64)) * 1_000_000
		if r.ContentLength > limit {
			writeErr(w, 413, "request body too large", "")
			return
		}
		b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
		if err != nil {
			writeErr(w, 400, "bad request body", "")
			return
		}
		if int64(len(b)) > limit {
			writeErr(w, 413, "request body too large", "")
			return
		}
		body = b
	}
	var j *jsonx.Object
	ct, hasCT := h["content-type"]
	if !hasCT {
		ct = "json"
	}
	if len(body) > 0 && strings.Contains(ct, "json") {
		if o, err := jsonx.ParseObject(body); err == nil {
			j = o
		}
	}
	model := ""
	modelOK := false
	if j != nil {
		if m, ok := j.Val("model").(string); ok && m != "" {
			model, modelOK = m, true
		}
	}
	def := cfg.Section("defaults").Str("provider")
	if def == "" && provs.Len() == 1 {
		def = provs.Names()[0]
	}
	var route *router.Route
	switch {
	case modelOK:
		route = router.Resolve(model, cfg.Aliases(), provs, def)
		if route == nil {
			writeErr(w, 404, fmt.Sprintf("unknown model %s: use provider/model (see GET /v1/models)", pyRepr(model)), "model_not_found")
			return
		}
	case endpoint == "chat" || endpoint == "responses" || endpoint == "messages":
		writeErr(w, 400, "request body needs a `model`", "")
		return
	case def != "":
		route = &router.Route{Provider: def}
	default:
		writeErr(w, 400, "no model in the request and no default provider configured", "")
		return
	}
	prov := provs.Get(route.Provider)
	if mp := cfg.Section("defaults").Str("messages_provider"); endpoint == "messages" && !prov.Supports("messages") && provs.Has(mp) {
		// Claude clients send bare Anthropic ids (claude-sonnet-5-5) to /v1/messages: they belong to the Anthropic provider
		route = &router.Route{Provider: mp, Model: route.Model, Effort: route.Effort, Fast: route.Fast, Public: mp + "/" + route.Model}
		prov = provs.Get(mp)
	}
	if route.Model != "" {
		route.Model = prov.NormalizeModel(route.Model)
	}
	info.provider = route.Provider
	info.model = route.Public
	if info.model == "" {
		info.model = route.Provider
	}
	if route.Model != "" && prov.Hidden(route.Model) {
		writeErr(w, 404, fmt.Sprintf("model %s is hidden by router-mux", pyRepr(route.Public)), "model_not_found")
		return
	}
	if !prov.Supports(endpoint) {
		writeErr(w, 400, fmt.Sprintf("provider %s (kind %s) does not support this endpoint: %s", pyRepr(route.Provider), prov.Kind(), path), "")
		return
	}
	ctx := &provider.Ctx{Method: r.Method, Endpoint: endpoint, Subpath: sub, J: j, Body: body, Headers: h, Client: info.client,
		Model: route.Model, Provider: route.Provider}
	if j != nil {
		if route.Model != "" {
			j.Set("model", route.Model)
		}
		if endpoint == "chat" || endpoint == "responses" {
			if n := chatbridge.FixToolSchemas(j); n > 0 {
				fmt.Fprintf(os.Stderr, "[mux] normalised %d Gemini type enum(s) in tool schemas\n", n)
			}
		}
		st := state.Load("", 500*time.Millisecond)
		if endpoint == "chat" || endpoint == "responses" || endpoint == "messages" {
			lvl, src := effort.Resolve(j, endpoint, h, route.Effort, effort.Inputs{Provider: route.Provider, Model: route.Model, Client: ctx.Client,
				Cfg: cfg.Section("effort"), State: st["effort"], ProviderCfg: prov.Cfg()})
			if lvl != "" {
				ctx.Effort, ctx.EffortSrc = lvl, src
				prov.ApplyEffort(ctx, lvl)
				info.effort, info.effortSrc = lvl, src
			}
		}
		want := fast.Resolve(h, route.Fast, fast.Inputs{Provider: route.Provider, Client: ctx.Client, Cfg: cfg.Section("fast"),
			State: st["fast"], ProviderCfg: prov.Cfg()})
		ctx.Fast = fast.Apply(j, want, prov.Cfg(), route.Model)
		if ctx.Fast != nil {
			info.fast = ctx.Fast
		}
		nj, hits := s.App.redact(cfg, ctx.J)
		ctx.J = nj
		if len(hits) > 0 {
			u := uniqSorted(hits)
			info.redacted = u
			fmt.Fprintf(os.Stderr, "[mux] redacted %s from a request to %s\n", strings.Join(u, ","), route.Provider)
		}
	}
	if err := prov.Serve(r.Context(), ctx, w); err != nil {
		var pe *provider.Error
		switch {
		case errors.As(err, &pe):
			s.safeError(w, pe.Status, pe.Message)
		case errors.Is(err, context.Canceled):
			// client went away
		default:
			fmt.Fprintf(os.Stderr, "[mux] internal error %s: %s\n", errName(err), trunc(err.Error(), 300))
			s.safeError(w, 502, "router-mux: "+errName(err))
		}
	}
}

func (s *Server) safeError(w *recorder, code int, msg string) {
	if w.status != 0 {
		return
	}
	typ := "invalid_request_error"
	if code >= 500 {
		typ = "upstream_error"
	}
	writeErr(w, code, msg, typ)
}

func errName(err error) string {
	var ne net.Error
	var ue interface{ Unwrap() error }
	switch {
	case errors.As(err, &ne):
		return "URLError"
	case errors.As(err, &ue):
		return fmt.Sprintf("%T", errors.Unwrap(err))
	}
	t := fmt.Sprintf("%T", err)
	return strings.TrimPrefix(t, "*")
}

func uniqSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range in {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// pyRepr mimics Python's repr() of a str (single quotes unless the text has a single quote and no double quote).
func pyRepr(s string) string {
	q := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		q = `"`
	}
	var b strings.Builder
	b.WriteString(q)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == q:
			b.WriteString(`\` + q)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			b.WriteString(fmt.Sprintf(`\x%02x`, r))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(q)
	return b.String()
}

func sortedKeys(d state.Data) []string {
	ks := make([]string, 0, len(d))
	for k := range d {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func toObj(v any) any {
	switch x := v.(type) {
	case map[string]any:
		ks := make([]string, 0, len(x))
		for k := range x {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		o := jsonx.NewObject()
		for _, k := range ks {
			o.Set(k, toObj(x[k]))
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = toObj(e)
		}
		return out
	case int64:
		return strconv.FormatInt(x, 10) // not used by state, kept for safety
	case float64:
		return x
	}
	return v
}

func (s *Server) models(w http.ResponseWriter, r *http.Request, cfg *config.Config, provs *providers.Registry, anthropic bool) {
	type res struct{ ids []string }
	names := provs.Names()
	results := make([][]string, len(names))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 8)
	for i, n := range names {
		wg.Add(1)
		go func(i int, n string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem; _ = recover() }()
			results[i] = provs.Get(n).ListModels()
		}(i, n)
	}
	wg.Wait()
	type item struct{ id, owner string }
	var ids []item
	for i, n := range names {
		if v, ok := provs.Get(n).Cfg()["listed"].(bool); ok && !v {
			continue
		}
		for _, m := range results[i] {
			ids = append(ids, item{n + "/" + m, n})
		}
	}
	for _, alias := range cfg.AliasNames {
		target := cfg.Aliases()[alias]
		if router.Resolve(target, map[string]string{}, provs, "") != nil {
			ids = append(ids, item{alias, "alias"})
		}
	}
	if anthropic {
		data := make([]any, len(ids))
		for i, it := range ids {
			data[i] = jsonx.Obj("type", "model", "id", it.id, "display_name", it.id, "created_at", "1970-01-01T00:00:00Z")
		}
		var first, last any
		if len(ids) > 0 {
			first, last = ids[0].id, ids[len(ids)-1].id
		}
		writeJSON(w, 200, jsonx.MustMarshal(jsonx.Obj("data", data, "has_more", false, "first_id", first, "last_id", last)))
		return
	}
	data := make([]any, len(ids))
	for i, it := range ids {
		data[i] = jsonx.Obj("id", it.id, "object", "model", "owned_by", it.owner)
	}
	writeJSON(w, 200, jsonx.MustMarshal(jsonx.Obj("object", "list", "data", data)))
}

// Listen binds the configured address (or the overrides) and returns the server.
func Listen(app *App, host string, port int) (*http.Server, net.Listener, error) {
	cfg, _ := app.Current()
	sc := cfg.Server()
	if host == "" {
		host = fmt.Sprint(sc["host"])
	}
	if port < 0 {
		port = sc.Int("port", 18780)
	}
	l, err := net.Listen("tcp", net.JoinHostPort(strings.Trim(host, "[]"), strconv.Itoa(port)))
	if err != nil {
		return nil, nil, err
	}
	return &http.Server{Handler: &Server{App: app}, ReadHeaderTimeout: 30 * time.Second}, l, nil
}
