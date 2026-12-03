// Package claudemsg translates OpenAI Responses requests to Anthropic Messages and streams the answer back as
// Responses SSE. One Upstream per Anthropic-style provider carries its base URL, its auth headers and whether it is the
// OAuth (Claude Code login) flavour. OAuth needs the Claude Code identity: a fixed system prefix and mcp__-prefixed tool
// names. An API-key upstream sends neither.
package claudemsg

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/httpx"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

const CCPrefix = "You are Claude Code, Anthropic's official CLI for Claude."

// Tag marks reasoning.encrypted_content we produced (thinking blocks + signatures).
const Tag = "claude:"

// Upstream is one Anthropic-style endpoint.
type Upstream struct {
	API     string
	OAuth   bool
	Headers func() (map[string]string, error)

	mu     sync.Mutex
	limits map[string][2]int // model -> (max_input_tokens, max_tokens)
}

func NewUpstream(base string, headers func() (map[string]string, error), oauth bool) *Upstream {
	b := strings.TrimSuffix(strings.TrimRight(base, "/"), "/v1")
	return &Upstream{API: b + "/v1", OAuth: oauth, Headers: headers, limits: map[string][2]int{}}
}

// SetLimit records the token limits of a model (tests, static configuration).
func (u *Upstream) SetLimit(model string, maxInput, maxTokens int) {
	u.mu.Lock()
	u.limits[model] = [2]int{maxInput, maxTokens}
	u.mu.Unlock()
}

func (u *Upstream) limit(model string) ([2]int, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	l, ok := u.limits[model]
	return l, ok
}

// ListModels is GET /v1/models?limit=100 in the OpenAI-ish shape, remembering the token limits per model.
func (u *Upstream) ListModels(ctx context.Context) (*jsonx.Object, error) {
	h, err := u.Headers()
	if err != nil {
		return nil, err
	}
	resp, cancel, err := httpx.Do(ctx, nil, "GET", u.API+"/models?limit=100", nil, h, 30*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP Error %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	o, err := jsonx.ParseObject(body)
	if err != nil {
		return nil, err
	}
	data := []any{}
	u.mu.Lock()
	for _, m := range o.Arr("data") {
		mo, ok := m.(*jsonx.Object)
		if !ok {
			continue
		}
		in, out := intOr(mo.Val("max_input_tokens"), 200000), intOr(mo.Val("max_tokens"), 64000)
		u.limits[mo.Str("id")] = [2]int{in, out}
		data = append(data, jsonx.Obj("id", mo.Val("id"), "object", "model", "max_input_tokens", in, "max_tokens", out))
	}
	u.mu.Unlock()
	return jsonx.Obj("object", "list", "data", data), nil
}

func intOr(v any, def int) int {
	if n, ok := jsonx.Int(v); ok && n != 0 {
		return n
	}
	return def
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
		f, err := x.Float64()
		return err != nil || f != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case *jsonx.Object:
		return x != nil && x.Len() > 0
	}
	return true
}

// Relay is the native Messages passthrough (Claude Desktop/Code): the model id is already the upstream id; swap in the
// provider's auth and stream the answer back as-is. subpath is /messages or /messages/count_tokens (query kept).
func (u *Upstream) Relay(ctx context.Context, j *jsonx.Object, subpath string, clientBeta string, w http.ResponseWriter) error {
	j.Delete("service_tier")
	if u.OAuth {
		var sys []any
		switch s := j.Val("system").(type) {
		case string:
			sys = []any{jsonx.Obj("type", "text", "text", s)}
		case []any:
			sys = s
		}
		first, _ := firstText(sys)
		if !strings.HasPrefix(first, CCPrefix) { // OAuth answers 429 "Error" without it
			j.Set("system", append([]any{jsonx.Obj("type", "text", "text", CCPrefix)}, sys...))
		}
	}
	h, err := u.Headers()
	if err != nil {
		return err
	}
	if clientBeta != "" { // keep the client's betas (context-1m, effort, ...) on top of the OAuth ones
		var seen = map[string]bool{}
		var merged []string
		for _, b := range append(strings.Split(h["anthropic-beta"], ","), strings.Split(clientBeta, ",")...) {
			if b != "" && !seen[b] {
				seen[b] = true
				merged = append(merged, b)
			}
		}
		h["anthropic-beta"] = strings.Join(merged, ",")
	}
	resp, cancel, err := httpx.Do(ctx, nil, "POST", u.API+subpath, jsonx.MustMarshal(j), h, 900*time.Second)
	if err != nil {
		return err
	}
	defer cancel()
	defer resp.Body.Close()
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.StatusCode)
	return httpx.Relay(w, resp.Body)
}

func firstText(sys []any) (string, bool) {
	if len(sys) == 0 {
		return "", false
	}
	o, ok := sys[0].(*jsonx.Object)
	if !ok {
		return "", false
	}
	return o.Str("text"), true
}

// ---------- request ----------

// Wire is the tool name sent upstream: OAuth billing classifier wants mcp__-prefixed names; API keys keep the name.
func Wire(name string, oauth bool) string {
	w := name
	if oauth && !strings.HasPrefix(name, "mcp__") {
		w = "mcp__" + name
	}
	if len([]rune(w)) > 64 {
		h := sha1.Sum([]byte(w))
		w = string([]rune(w)[:55]) + "_" + hex.EncodeToString(h[:])[:8]
	}
	return w
}

// Schema flattens oneOf/allOf/anyOf at the top level of an input_schema into one object (Anthropic rejects them).
func Schema(sc *jsonx.Object) *jsonx.Object {
	out := jsonx.NewObject()
	if sc != nil {
		out = sc.Clone()
	}
	var branches []*jsonx.Object
	for _, k := range []string{"oneOf", "anyOf", "allOf"} {
		if arr, ok := out.Val(k).([]any); ok {
			for _, b := range arr {
				if bo, ok := b.(*jsonx.Object); ok {
					branches = append(branches, bo)
				}
			}
		}
		out.Delete(k)
	}
	if len(branches) > 0 {
		props := jsonx.NewObject()
		if p := out.Obj("properties"); p != nil {
			props = p.Clone()
		}
		var alts []string
		for _, b := range branches {
			if p := b.Obj("properties"); p != nil {
				for _, k := range p.Keys() {
					props.Set(k, p.Val(k))
				}
			}
		}
		out.Set("properties", props)
		out.Delete("required") // branch-specific required can't be merged; the tool validates itself
		for _, b := range branches {
			if reqs, ok := b.Val("required").([]any); ok && len(reqs) > 0 {
				var names []string
				for _, r := range reqs {
					names = append(names, fmt.Sprint(r))
				}
				alts = append(alts, strings.Join(names, ","))
			}
		}
		if len(alts) > 0 {
			d, _ := out.Val("description").(string)
			out.Set("description", strings.TrimSpace(d+" Required field sets (one of): "+strings.Join(alts, " | ")))
		}
	}
	out.Set("type", "object")
	if !out.Has("properties") {
		out.Set("properties", jsonx.NewObject())
	}
	return out
}

// Loose is the set of top-level properties with no declared type (e.g. call_mcp_tool.Arguments): Claude may send them as a JSON string.
func Loose(sc *jsonx.Object) map[string]bool {
	r := map[string]bool{}
	if p := sc.Obj("properties"); p != nil {
		for _, k := range p.Keys() {
			v, ok := p.Val(k).(*jsonx.Object)
			if !ok {
				continue
			}
			if !(v.Has("type") || v.Has("anyOf") || v.Has("oneOf") || v.Has("allOf") || v.Has("$ref") || v.Has("enum")) {
				r[k] = true
			}
		}
	}
	return r
}

func pyLstripFirst(s string) string {
	t := strings.TrimLeft(s, " \t\n\r\v\f\x1c\x1d\x1e\x1f\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000")
	if t == "" {
		return ""
	}
	return t[:1]
}

// Unstring re-parses JSON-in-a-string values of untyped properties so hosts expecting an object/array accept them.
func Unstring(args string, loose map[string]bool) string {
	v, err := jsonx.Parse([]byte(args))
	d, ok := v.(*jsonx.Object)
	if err != nil || !ok {
		return args
	}
	changed := false
	for _, k := range sortedBool(loose) {
		s, ok := d.Val(k).(string)
		if !ok {
			continue
		}
		if c := pyLstripFirst(s); c == "{" || c == "[" {
			if nv, err := jsonx.Parse([]byte(s)); err == nil {
				d.Set(k, nv)
				changed = true
			}
		}
	}
	if !changed {
		return args
	}
	return string(jsonx.MustMarshalPy(d))
}

func sortedBool(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

type backEntry struct {
	ns, name, kind string
	loose          map[string]bool
}

type nameKey struct{ ns, name string }

func runeCut(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Tools converts Responses tools to Messages tools; back maps the wire name to the original (namespace, name).
// Hosted tools (web_search, ...) are dropped: Claude has no Responses-hosted equivalent.
func Tools(tools []any, oauth bool) ([]any, map[string]backEntry, []string) {
	out := []any{}
	back := map[string]backEntry{}
	var order []string
	add := func(t *jsonx.Object, ns string) {
		flat := t.Str("name")
		if ns != "" {
			flat = ns + "__" + flat
		}
		w := Wire(flat, oauth)
		var schema *jsonx.Object
		if t.Str("type") == "custom" {
			schema = jsonx.Obj("type", "object", "properties", jsonx.Obj("input", jsonx.Obj("type", "string")), "required", []any{"input"})
			back[w] = backEntry{ns, t.Str("name"), "custom", map[string]bool{}}
		} else {
			schema = Schema(t.Obj("parameters"))
			back[w] = backEntry{ns, t.Str("name"), "function", Loose(schema)}
		}
		order = append(order, w)
		desc, _ := t.Val("description").(string)
		out = append(out, jsonx.Obj("name", w, "description", runeCut(desc, 10000), "input_schema", schema))
	}
	for _, x := range tools {
		t, ok := x.(*jsonx.Object)
		if !ok {
			continue
		}
		switch t.Str("type") {
		case "namespace":
			for _, c := range t.Arr("tools") {
				if co, ok := c.(*jsonx.Object); ok {
					add(co, t.Str("name"))
				}
			}
		case "function", "custom":
			add(t, "")
		}
	}
	return out, back, order
}

func parts(content any) []any {
	switch c := content.(type) {
	case string:
		if c == "" {
			return []any{}
		}
		return []any{jsonx.Obj("type", "text", "text", c)}
	case []any:
		out := []any{}
		for _, x := range c {
			p, ok := x.(*jsonx.Object)
			if !ok {
				continue
			}
			t := p.Str("type")
			switch {
			case (t == "input_text" || t == "output_text" || t == "text") && truthy(p.Val("text")):
				out = append(out, jsonx.Obj("type", "text", "text", p.Val("text")))
			case t == "input_image" && truthy(p.Val("image_url")):
				u, _ := p.Val("image_url").(string)
				if strings.HasPrefix(u, "data:") {
					mt, data, _ := strings.Cut(u[5:], ";base64,")
					out = append(out, jsonx.Obj("type", "image", "source", jsonx.Obj("type", "base64", "media_type", mt, "data", data)))
				} else {
					out = append(out, jsonx.Obj("type", "image", "source", jsonx.Obj("type", "url", "url", u)))
				}
			}
		}
		return out
	}
	return []any{}
}

// EffortFields is the thinking/effort part of a Messages body for one level, per model family (empty when the model takes none).
func EffortFields(e, model string) *jsonx.Object {
	e = strings.ToLower(e)
	if strings.Contains(model, "haiku-4") || strings.Contains(model, "-3-") {
		return jsonx.NewObject()
	}
	if e == "none" {
		if strings.Contains(model, "sonnet-5-5") { // API rejects "disabled" here; between_tools = no thinking before the answer
			return jsonx.Obj("thinking", jsonx.Obj("type", "between_tools"))
		}
		if strings.Contains(model, "opus-5-5") || strings.Contains(model, "fable") {
			return jsonx.NewObject()
		}
		return jsonx.Obj("thinking", jsonx.Obj("type", "disabled"))
	}
	if strings.Contains(model, "4-5") { // legacy manual-thinking family
		b, ok := map[string]int{"minimal": 2000, "low": 4000, "medium": 8000, "high": 16000}[e]
		if !ok {
			b = 32000
		}
		return jsonx.Obj("thinking", jsonx.Obj("type", "enabled", "budget_tokens", b))
	}
	switch e {
	case "minimal":
		e = "low"
	case "ultra":
		e = "max"
	}
	if e == "xhigh" && strings.Contains(model, "4-6") {
		e = "max"
	}
	return jsonx.Obj("thinking", jsonx.Obj("type", "adaptive", "display", "summarized"), "output_config", jsonx.Obj("effort", e))
}

func requestEffort(j *jsonx.Object, model string) *jsonx.Object {
	e := "medium"
	if r := j.Obj("reasoning"); r != nil {
		if s, ok := r.Val("effort").(string); ok && s != "" {
			e = s
		}
	}
	return EffortFields(e, model)
}

type msg struct {
	role    string
	content []any
}

func (m *msg) obj() *jsonx.Object { return jsonx.Obj("role", m.role, "content", m.content) }

func typeOf(b any) string {
	if o, ok := b.(*jsonx.Object); ok {
		return o.Str("type")
	}
	return ""
}

func insert(s []any, i int, blocks []any) []any {
	out := make([]any, 0, len(s)+len(blocks))
	out = append(out, s[:i]...)
	out = append(out, blocks...)
	return append(out, s[i:]...)
}

// ToMessages builds the Anthropic body for a Responses request j; back maps wire tool names to their origin.
func (u *Upstream) ToMessages(ctx context.Context, j *jsonx.Object) (*jsonx.Object, map[string]backEntry, error) {
	model := j.Str("model")
	tools, back, order := Tools(arr(j.Val("tools")), u.OAuth)
	rev := map[nameKey]string{}
	for _, w := range order {
		b := back[w]
		rev[nameKey{b.ns, b.name}] = w
	}
	system := []any{}
	if u.OAuth {
		system = append(system, jsonx.Obj("type", "text", "text", CCPrefix))
	}
	if truthy(j.Val("instructions")) {
		system = append(system, jsonx.Obj("type", "text", "text", j.Val("instructions")))
	}
	if txt := j.Obj("text"); txt != nil {
		if f := txt.Obj("format"); f != nil && f.Str("type") == "json_schema" {
			system = append(system, jsonx.Obj("type", "text", "text", "Reply with only a JSON object matching this schema:\n"+string(jsonx.MustMarshalPy(f.Val("schema")))))
		}
	}
	var msgs []*msg
	var pending []any
	push := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(msgs); n > 0 && msgs[n-1].role == role {
			m := msgs[n-1]
			switch {
			case role == "assistant" && typeOf(blocks[0]) == "text": // text must precede tool_use
				i := len(m.content)
				for k, b := range m.content {
					if typeOf(b) == "tool_use" {
						i = k
						break
					}
				}
				m.content = insert(m.content, i, blocks)
			case role == "user" && typeOf(blocks[0]) == "tool_result": // tool_results go first
				i := len(m.content)
				for k, b := range m.content {
					if typeOf(b) != "tool_result" {
						i = k
						break
					}
				}
				m.content = insert(m.content, i, blocks)
			default:
				m.content = append(m.content, blocks...)
			}
			return
		}
		msgs = append(msgs, &msg{role, append([]any{}, blocks...)})
	}
	assistant := func(blocks []any) {
		all := append(append([]any{}, pending...), blocks...)
		pending = nil
		push("assistant", all)
	}
	var items []any
	switch in := j.Val("input").(type) {
	case string:
		if in != "" { // Responses API also accepts a bare string
			items = []any{jsonx.Obj("type", "message", "role", "user", "content", in)}
		}
	case []any:
		items = in
	}
	for _, x := range items {
		it, ok := x.(*jsonx.Object)
		if !ok {
			return nil, nil, fmt.Errorf("AttributeError: input item is not an object")
		}
		t := "message"
		if v, has := it.Get("type"); has {
			t, _ = v.(string)
		}
		switch t {
		case "message":
			switch it.Str("role") {
			case "system", "developer":
				system = append(system, parts(it.Val("content"))...)
			case "assistant":
				assistant(parts(it.Val("content")))
			default:
				push("user", parts(it.Val("content")))
			}
		case "reasoning":
			enc, _ := it.Val("encrypted_content").(string)
			if strings.HasPrefix(enc, Tag) {
				raw, err := base64.StdEncoding.DecodeString(enc[len(Tag):])
				if err != nil {
					return nil, nil, fmt.Errorf("binascii.Error: %v", err)
				}
				v, err := jsonx.Parse(raw)
				if err != nil {
					return nil, nil, fmt.Errorf("JSONDecodeError: %v", err)
				}
				if a, ok := v.([]any); ok {
					pending = append(pending, a...)
				}
			}
		case "function_call", "custom_tool_call":
			name, has := it.Get("name")
			if !has {
				return nil, nil, fmt.Errorf("KeyError: 'name'")
			}
			ns := it.Str("namespace")
			w, found := rev[nameKey{ns, fmt.Sprint(name)}]
			if !found {
				flat := fmt.Sprint(name)
				if ns != "" {
					flat = ns + "__" + flat
				}
				w = Wire(flat, u.OAuth)
			}
			var inp any
			if t == "custom_tool_call" {
				in, has := it.Get("input")
				if !has {
					in = ""
				}
				inp = jsonx.Obj("input", in)
			} else {
				a := it.Val("arguments")
				s, _ := a.(string)
				if !truthy(a) {
					s = "{}"
				}
				v, err := jsonx.Parse([]byte(s))
				if err != nil {
					v = jsonx.Obj("raw", a)
				}
				inp = v
			}
			cid, has := it.Get("call_id")
			if !has {
				return nil, nil, fmt.Errorf("KeyError: 'call_id'")
			}
			assistant([]any{jsonx.Obj("type", "tool_use", "id", cid, "name", w, "input", inp)})
		case "function_call_output", "custom_tool_call_output":
			out := it.Val("output")
			var content any
			if s, ok := out.(string); ok {
				content = s
			} else {
				content = parts(out)
			}
			if !truthy(it.Val("call_id")) { // Codex Desktop injects page snapshots with no call and no call_id
				var text string
				if s, ok := content.(string); ok {
					text = s
				} else {
					var ls []string
					for _, b := range content.([]any) {
						if bo, ok := b.(*jsonx.Object); ok {
							ls = append(ls, bo.Str("text"))
						}
					}
					text = strings.Join(ls, "\n")
				}
				name := "tool"
				if n, ok := it.Val("name").(string); ok && n != "" {
					name = n
				}
				push("user", []any{jsonx.Obj("type", "text", "text", "["+name+" output]\n"+text)})
				continue
			}
			if !truthy(content) {
				content = "(empty)"
			}
			push("user", []any{jsonx.Obj("type", "tool_result", "tool_use_id", it.Val("call_id"), "content", content)})
		}
	}

	// every tool_use needs a tool_result right after it (interrupted turns leave orphans)
	var fixed []*msg
	for k, m := range msgs {
		fixed = append(fixed, m)
		if m.role != "assistant" {
			continue
		}
		var ids []any
		for _, b := range m.content {
			if bo, ok := b.(*jsonx.Object); ok && bo.Str("type") == "tool_use" {
				ids = append(ids, bo.Val("id"))
			}
		}
		if len(ids) == 0 {
			continue
		}
		var nxt *msg
		if k+1 < len(msgs) && msgs[k+1].role == "user" {
			nxt = msgs[k+1]
		}
		have := map[string]bool{}
		if nxt != nil {
			for _, b := range nxt.content {
				if bo, ok := b.(*jsonx.Object); ok {
					have[fmt.Sprint(bo.Val("tool_use_id"))] = true
				}
			}
		}
		var miss []any
		for _, id := range ids {
			if !have[fmt.Sprint(id)] {
				miss = append(miss, jsonx.Obj("type", "tool_result", "tool_use_id", id, "content", "(no output: interrupted)"))
			}
		}
		switch {
		case len(miss) > 0 && nxt != nil:
			nxt.content = insert(nxt.content, 0, miss)
		case len(miss) > 0:
			fixed = append(fixed, &msg{"user", miss})
		}
	}
	msgs = fixed
	if len(msgs) == 0 || msgs[0].role != "user" {
		msgs = append([]*msg{{"user", []any{jsonx.Obj("type", "text", "text", "(continue)")}}}, msgs...)
	}

	// prompt caching: system, tools, last message
	ephemeral := func() *jsonx.Object { return jsonx.Obj("type", "ephemeral") }
	if len(system) > 0 {
		if o, ok := system[len(system)-1].(*jsonx.Object); ok {
			o.Set("cache_control", ephemeral())
		}
	}
	if len(tools) > 0 {
		tools[len(tools)-1].(*jsonx.Object).Set("cache_control", ephemeral())
	}
	last := msgs[len(msgs)-1]
	if o, ok := last.content[len(last.content)-1].(*jsonx.Object); ok {
		o.Set("cache_control", ephemeral())
	}
	lim, ok := u.limit(model)
	if !ok {
		_, _ = u.ListModels(ctx)
		lim, ok = u.limit(model)
	}
	maxTok := 32000
	if ok {
		maxTok = lim[1]
	}
	ms := make([]any, len(msgs))
	for i, m := range msgs {
		ms[i] = m.obj()
	}
	body := jsonx.Obj("model", model, "max_tokens", maxTok, "messages", ms, "stream", true)
	ef := requestEffort(j, model)
	for _, k := range ef.Keys() {
		body.Set(k, ef.Val(k))
	}
	if len(system) > 0 {
		body.Set("system", system)
	}
	if len(tools) > 0 {
		body.Set("tools", tools)
		par := true
		if v, has := j.Get("parallel_tool_calls"); has {
			par = truthy(v)
		}
		body.Set("tool_choice", jsonx.Obj("type", "auto", "disable_parallel_tool_use", !par))
	}
	return body, back, nil
}

func arr(v any) []any { a, _ := v.([]any); return a }

// ---------- response ----------

func newID(prefix string) string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func sse(w io.Writer, fl http.Flusher, ev *jsonx.Object) error {
	_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Str("type"), jsonx.MustMarshalPy(ev))
	if fl != nil {
		fl.Flush()
	}
	return err
}

func jsonErr(w http.ResponseWriter, code int, msg, typ string) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, err := w.Write(jsonx.MustMarshalPy(jsonx.Obj("error", jsonx.Obj("message", msg, "type", typ))))
	return err
}

func num(v any) int {
	n, _ := jsonx.Int(v)
	return n
}

type block struct {
	o    *jsonx.Object
	json strings.Builder
	id   string
}

// Stream calls Anthropic and writes a Responses-API SSE stream to w.
func (u *Upstream) Stream(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error {
	body, back, err := u.ToMessages(ctx, j)
	if err != nil {
		return jsonErr(w, 400, "[route_claude] "+err.Error(), "invalid_request_error")
	}
	h, err := u.Headers()
	if err != nil {
		return err
	}
	resp, cancel, err := httpx.Do(ctx, nil, "POST", u.API+"/messages", jsonx.MustMarshal(body), h, 900*time.Second)
	if err != nil {
		return err
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		return jsonErr(w, resp.StatusCode, fmt.Sprintf("[anthropic %d] %s", resp.StatusCode, strings.ToValidUTF8(string(b), "\uFFFD")), "upstream_error")
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	rid := newID("resp_")
	resp0 := jsonx.Obj("id", rid, "object", "response", "created_at", time.Now().Unix(), "model", j.Val("model"), "status", "in_progress", "output", []any{})
	if err := sse(w, fl, jsonx.Obj("type", "response.created", "response", resp0)); err != nil {
		return err
	}
	usage := jsonx.NewObject()
	blocks := map[int]*block{}
	out := []any{}
	done := func(item *jsonx.Object) error {
		out = append(out, item)
		return sse(w, fl, jsonx.Obj("type", "response.output_item.done", "output_index", len(out)-1, "item", item))
	}
	rd := bufio.NewReaderSize(resp.Body, 64*1024)
	for {
		raw, rerr := rd.ReadString('\n')
		line := strings.TrimSpace(strings.ToValidUTF8(raw, "\uFFFD"))
		if strings.HasPrefix(line, "data:") {
			ev, perr := jsonx.ParseObject([]byte(line[5:]))
			if perr != nil {
				return fmt.Errorf("JSONDecodeError: %v", perr)
			}
			switch t := ev.Str("type"); t {
			case "message_start":
				usage = jsonx.NewObject()
				if m := ev.Obj("message"); m != nil {
					if uo := m.Obj("usage"); uo != nil {
						usage = uo
					}
				}
			case "content_block_start":
				cb := ev.Obj("content_block")
				if cb == nil {
					cb = jsonx.NewObject()
				}
				b := &block{o: cb.Clone()}
				blocks[num(ev.Val("index"))] = b
				if b.o.Str("type") == "text" {
					b.id = newID("msg_")
					if err := sse(w, fl, jsonx.Obj("type", "response.output_item.added", "output_index", len(out), "item",
						jsonx.Obj("type", "message", "id", b.id, "role", "assistant", "status", "in_progress", "content", []any{}))); err != nil {
						return err
					}
				}
			case "content_block_delta":
				b, ok := blocks[num(ev.Val("index"))]
				d := ev.Obj("delta")
				if !ok || d == nil {
					return fmt.Errorf("KeyError: %v", ev.Val("index"))
				}
				switch d.Str("type") {
				case "text_delta":
					b.o.Set("text", b.o.Str("text")+d.Str("text"))
					if err := sse(w, fl, jsonx.Obj("type", "response.output_text.delta", "item_id", b.id, "output_index", len(out), "content_index", 0, "delta", d.Str("text"))); err != nil {
						return err
					}
				case "thinking_delta":
					b.o.Set("thinking", b.o.Str("thinking")+d.Str("thinking"))
				case "signature_delta":
					b.o.Set("signature", b.o.Str("signature")+d.Str("signature"))
				case "input_json_delta":
					b.json.WriteString(d.Str("partial_json"))
				}
			case "content_block_stop":
				idx := num(ev.Val("index"))
				b, ok := blocks[idx]
				if !ok {
					return fmt.Errorf("KeyError: %d", idx)
				}
				delete(blocks, idx)
				switch bt := b.o.Str("type"); bt {
				case "thinking", "redacted_thinking":
					summary := []any{}
					if th := b.o.Str("thinking"); th != "" {
						summary = append(summary, jsonx.Obj("type", "summary_text", "text", th))
					}
					enc := Tag + base64.StdEncoding.EncodeToString(jsonx.MustMarshalPy([]any{b.o}))
					if err := done(jsonx.Obj("type", "reasoning", "id", newID("rs_"), "summary", summary, "encrypted_content", enc)); err != nil {
						return err
					}
				case "text":
					if err := done(jsonx.Obj("type", "message", "id", b.id, "role", "assistant", "status", "completed",
						"content", []any{jsonx.Obj("type", "output_text", "text", b.o.Str("text"), "annotations", []any{})})); err != nil {
						return err
					}
				case "tool_use":
					wn := b.o.Str("name")
					be, found := back[wn]
					if !found {
						be = backEntry{"", strings.TrimPrefix(wn, "mcp__"), "function", map[string]bool{}}
					}
					args := b.json.String()
					if args == "" {
						args = "{}"
					}
					args = Unstring(args, be.loose)
					var item *jsonx.Object
					if be.kind == "custom" {
						v, perr := jsonx.Parse([]byte(args))
						ao, isObj := v.(*jsonx.Object)
						if perr != nil || !isObj {
							return fmt.Errorf("AttributeError: custom tool arguments are not an object")
						}
						in, has := ao.Get("input")
						if !has {
							in = ""
						}
						item = jsonx.Obj("type", "custom_tool_call", "id", newID("ctc_"), "call_id", b.o.Val("id"), "name", be.name, "input", in, "status", "completed")
					} else {
						item = jsonx.Obj("type", "function_call", "id", newID("fc_"), "call_id", b.o.Val("id"), "name", be.name, "arguments", args, "status", "completed")
					}
					if be.ns != "" {
						item.Set("namespace", be.ns)
					}
					if err := done(item); err != nil {
						return err
					}
				}
			case "message_delta":
				if uo := ev.Obj("usage"); uo != nil {
					for _, k := range uo.Keys() {
						usage.Set(k, uo.Val(k))
					}
				}
			case "error":
				e := ev.Obj("error")
				if e == nil {
					e = jsonx.NewObject()
				}
				resp0.Set("status", "failed")
				resp0.Set("error", jsonx.Obj("code", e.Val("type"), "message", e.Val("message")))
				return sse(w, fl, jsonx.Obj("type", "response.failed", "response", resp0))
			}
		}
		if rerr != nil {
			if rerr != io.EOF && rerr != io.ErrUnexpectedEOF { // Python's chunked reader treats a truncated body as end of stream
				return rerr
			}
			break
		}
	}
	cached := num(usage.Val("cache_read_input_tokens"))
	inp := num(usage.Val("input_tokens")) + cached + num(usage.Val("cache_creation_input_tokens"))
	outTok := num(usage.Val("output_tokens"))
	resp0.Set("status", "completed")
	resp0.Set("output", out)
	resp0.Set("usage", jsonx.Obj("input_tokens", inp, "input_tokens_details", jsonx.Obj("cached_tokens", cached),
		"output_tokens", outTok, "output_tokens_details", jsonx.Obj("reasoning_tokens", 0), "total_tokens", inp+outTok))
	return sse(w, fl, jsonx.Obj("type", "response.completed", "response", resp0))
}

var _ = os.Stderr
