package experimental

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/httpx"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/secrets"
)

// ZedCloud is Zed's hosted-model backend.
const ZedCloud = "https://cloud.zed.dev"

var mcpGeneric = map[string]bool{"list_mcp_resources": true, "list_mcp_resource_templates": true, "read_mcp_resource": true}

var zedItems = map[string]bool{"message": true, "function_call": true, "function_call_output": true, "custom_tool_call": true,
	"custom_tool_call_output": true, "reasoning": true, "compaction": true, "compaction_summary": true}

// Zed talks to Zed's hosted models as a Responses-API upstream (EXPERIMENTAL, provider kind "zed").
//
// Flow (same as the Zed editor): access token from the desktop keyring (written when you sign in to Zed)
// -> POST /client/llm_tokens -> short-lived LLM JWT -> POST /completions {provider, model, provider_request}.
// For provider "open_ai" provider_request is a plain OpenAI Responses request and the reply is NDJSON
// {"event": <Responses event>} / {"status": ...}, which is turned back into SSE.
//
// Requests go through the provider's `proxy` (or ZED_PROXY, or the proxy from Zed's settings.json; none by default)
// because OpenAI models are geo-blocked from some edges (HTTP 451). MCP tools are dropped (they are ~25% of every
// turn's input, billed against the plan); set ZED_MCP_ALLOW=agentmemory,codegraph or `mcp_allow` to keep some.
// Needs `secret-tool` (libsecret, Linux). Not an official API.
type Zed struct {
	proxy    *string // nil: ZED_PROXY, then Zed's settings.json, then none
	mcpAllow *string // nil: ZED_MCP_ALLOW
	version  string

	mu       sync.Mutex
	llmTok   string
	llmExp   float64
	models   []any
	modelsAt time.Time
}

// NewZed: proxy and mcpAllow are nil when the provider config does not set them.
func NewZed(proxy *string, mcpAllow *string) *Zed {
	v := os.Getenv("ZED_VERSION")
	if v == "" {
		v = "1.28.1"
	}
	return &Zed{proxy: proxy, mcpAllow: mcpAllow, version: v}
}

var proxyRe = regexp.MustCompile(`(?m)^\s*"proxy"\s*:\s*"([^"]+)"`)

func (z *Zed) proxyURL() string {
	if z.proxy != nil {
		return *z.proxy
	}
	if v, ok := os.LookupEnv("ZED_PROXY"); ok {
		return v
	}
	if h, err := os.UserHomeDir(); err == nil {
		if b, err := os.ReadFile(h + "/.config/zed/settings.json"); err == nil {
			if m := proxyRe.FindSubmatch(b); m != nil {
				return string(m[1])
			}
		}
	}
	return ""
}

var uidRe = regexp.MustCompile(`attribute\.username = (\d+)`)

func zedCreds() (uid, tok string, err error) {
	cmd := exec.Command("secret-tool", "search", "url", "https://zed.dev")
	cmd.Env = secrets.ToolEnv()
	out, _ := cmd.CombinedOutput() // secret-tool prints item attributes on stderr
	m := uidRe.FindSubmatch(out)
	if m == nil {
		return "", "", errors.New("no Zed credential in the keyring: sign in to Zed once")
	}
	uid = string(m[1])
	c2 := exec.Command("secret-tool", "lookup", "url", "https://zed.dev", "username", uid)
	c2.Env = secrets.ToolEnv()
	b, _ := c2.Output()
	return uid, strings.TrimSpace(string(b)), nil
}

func (z *Zed) client() (*http.Client, error) { return httpx.ProxyClient(z.proxyURL()) }

// do sends one request to Zed cloud. body nil = GET, otherwise POST of the JSON body.
func (z *Zed) do(ctx context.Context, path string, headers map[string]string, body *jsonx.Object, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	c, err := z.client()
	if err != nil {
		return nil, nil, err
	}
	method, data := "GET", []byte(nil)
	if body != nil {
		method, data = "POST", jsonx.MustMarshal(body)
	}
	return httpx.Do(ctx, c, method, ZedCloud+path, data, headers, timeout)
}

func (z *Zed) doJSON(ctx context.Context, path string, headers map[string]string, body *jsonx.Object) (int, []byte, error) {
	resp, cancel, err := z.do(ctx, path, headers, body, 60*time.Second)
	if err != nil {
		return 0, nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	return resp.StatusCode, b, err
}

func zedJWTExp(tok string) float64 {
	parts := strings.Split(tok, ".")
	if len(parts) >= 2 {
		if raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "=")); err == nil {
			if o, err := jsonx.ParseObject(raw); err == nil {
				if f, ok := jsonx.Num(o.Val("exp")); ok {
					return f
				}
			}
		}
	}
	return float64(time.Now().Unix()) + 300
}

func (z *Zed) llmToken(ctx context.Context, force bool) (string, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if !force && z.llmTok != "" && z.llmExp-60 > float64(time.Now().Unix()) {
		return z.llmTok, nil
	}
	uid, tok, err := zedCreds()
	if err != nil {
		return "", err
	}
	h := map[string]string{"Authorization": uid + " " + tok, "Content-Type": "application/json", "User-Agent": "Zed/" + z.version}
	status, data, err := z.doJSON(ctx, "/client/users/me", h, nil)
	if err != nil {
		return "", err
	}
	if status != 200 {
		return "", fmt.Errorf("Zed access token rejected (HTTP %d): sign in to Zed again", status)
	}
	me, err := jsonx.ParseObject(data)
	if err != nil {
		return "", err
	}
	status, data, err = z.doJSON(ctx, "/client/llm_tokens", h, jsonx.Obj("organization_id", me.Val("default_organization_id")))
	if err != nil {
		return "", err
	}
	if status != 200 {
		return "", fmt.Errorf("llm_tokens HTTP %d: %s", status, trunc(string(data), 160))
	}
	o, err := jsonx.ParseObject(data)
	if err != nil || o.Str("token") == "" {
		return "", errors.New("llm_tokens: no token in the reply")
	}
	z.llmTok, z.llmExp = o.Str("token"), zedJWTExp(o.Str("token"))
	return z.llmTok, nil
}

func (z *Zed) headers(tok string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + tok, "Content-Type": "application/json", "User-Agent": "Zed/" + z.version,
		"x-zed-version": z.version, "x-zed-client-supports-status-messages": "true",
		"x-zed-client-supports-stream-ended-request-completion-status": "true"}
}

func (z *Zed) rawModels(ctx context.Context) ([]any, error) {
	z.mu.Lock()
	if z.models != nil && time.Since(z.modelsAt) <= 300*time.Second {
		m := z.models
		z.mu.Unlock()
		return m, nil
	}
	z.mu.Unlock()
	var status int
	var data []byte
	for _, force := range []bool{false, true} {
		tok, err := z.llmToken(ctx, force)
		if err != nil {
			return nil, err
		}
		status, data, err = z.doJSON(ctx, "/models", z.headers(tok), nil)
		if err != nil {
			return nil, err
		}
		if status != 401 {
			break
		}
	}
	if status != 200 {
		return nil, fmt.Errorf("/models HTTP %d: %s", status, trunc(string(data), 160))
	}
	o, err := jsonx.ParseObject(data)
	if err != nil {
		return nil, err
	}
	models := o.Arr("models")
	if models == nil {
		models = []any{}
	}
	z.mu.Lock()
	z.models, z.modelsAt = models, time.Now()
	z.mu.Unlock()
	return models, nil
}

// ListModels is the body of /v1/zed/models (only OpenAI-provider models are supported).
func (z *Zed) ListModels(ctx context.Context) (*jsonx.Object, error) {
	models, err := z.rawModels(ctx)
	if err != nil {
		return nil, err
	}
	data := []any{}
	for _, m := range models {
		mo, ok := m.(*jsonx.Object)
		if !ok || mo.Str("provider") != "open_ai" {
			continue
		}
		data = append(data, jsonx.Obj("id", mo.Val("id"), "context_length", mo.Val("max_token_count"),
			"capabilities", jsonx.Obj("vision", truthy(mo.Val("supports_images")))))
	}
	return jsonx.Obj("object", "list", "data", data), nil
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case *jsonx.Object:
		return x.Len() > 0
	}
	f, ok := jsonx.Num(v)
	return !ok || f != 0
}

func zedSSE(w http.ResponseWriter, ev *jsonx.Object) error {
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Str("type"), jsonx.MustMarshal(ev)); err != nil {
		return err
	}
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	return nil
}

// zedItem turns short-hand {"role", "content": str} items into typed message items, which is all Zed's parser accepts.
func zedItem(i *jsonx.Object) *jsonx.Object {
	i = i.Clone()
	if !i.Has("type") && i.Has("role") {
		i.Set("type", "message")
	}
	if i.Str("type") == "reasoning" && i.Has("content") && i.Val("content") == nil { // Codex replays reasoning with content: null
		i.Delete("content")
	}
	if (i.Str("type") == "function_call" || i.Str("type") == "custom_tool_call") && truthy(i.Val("namespace")) {
		ns := fmt.Sprint(i.Val("namespace"))
		i.Delete("namespace")
		i.Set("name", ns+"__"+fmt.Sprint(i.Val("name")))
	}
	if i.Str("type") == "message" {
		if s, ok := i.Val("content").(string); ok {
			kind := "input_text"
			if i.Str("role") == "assistant" {
				kind = "output_text"
			}
			i.Set("content", []any{jsonx.Obj("type", kind, "text", s)})
		}
	}
	return i
}

type nsName struct{ ns, name string }

// zedTools: Zed's parser takes only function/custom tools. Codex namespaces are flattened into "<namespace>__<name>"
// (amap remembers the split so replies can be mapped back); built-in tool types are dropped.
func (z *Zed) tools(tools []any) ([]any, map[string]nsName) {
	allowStr := os.Getenv("ZED_MCP_ALLOW")
	if z.mcpAllow != nil {
		allowStr = *z.mcpAllow
	}
	allow := map[string]bool{}
	for _, x := range strings.Split(allowStr, ",") {
		if x = strings.TrimSpace(x); x != "" {
			allow[x] = true
		}
	}
	out, amap, seen := []any{}, map[string]nsName{}, map[string]bool{}
	for _, ti := range tools {
		t, ok := ti.(*jsonx.Object)
		if !ok {
			continue
		}
		ns := ""
		if t.Str("type") == "namespace" {
			ns = t.Str("name")
		}
		if ns != "" && strings.HasPrefix(ns, "mcp__") && !allow[strings.Trim(ns[5:], "_")] { // MCP schemas cost credit every turn
			continue
		}
		if len(allow) == 0 && mcpGeneric[t.Str("name")] {
			continue
		}
		us := []any{t}
		if ns != "" {
			us = t.Arr("tools")
		}
		for _, ui := range us {
			u, ok := ui.(*jsonx.Object)
			if !ok || (u.Str("type") != "function" && u.Str("type") != "custom") {
				continue
			}
			flat := u.Str("name")
			if ns != "" {
				flat = ns + "__" + u.Str("name")
			}
			if seen[flat] {
				continue
			}
			seen[flat] = true
			c := u.Clone()
			c.Set("name", flat)
			out = append(out, c)
			if ns != "" {
				amap[flat] = nsName{ns, u.Str("name")}
			}
		}
	}
	return out, amap
}

// zedBack restores namespace/name on tool calls coming back from Zed so Codex can route them to the MCP server.
func zedBack(ev *jsonx.Object, amap map[string]nsName) {
	fix := func(v any) {
		it, ok := v.(*jsonx.Object)
		if !ok || (it.Str("type") != "function_call" && it.Str("type") != "custom_tool_call") {
			return
		}
		if r, ok := amap[it.Str("name")]; ok {
			it.Set("namespace", r.ns)
			it.Set("name", r.name)
		}
	}
	fix(ev.Val("item"))
	if resp := ev.Obj("response"); resp != nil {
		for _, o := range resp.Arr("output") {
			fix(o)
		}
	}
	if r, ok := amap[ev.Str("name")]; ok {
		ev.Set("name", r.name)
	}
}

type badRequest struct{ msg string }

func (e *badRequest) Error() string { return e.msg }

func (z *Zed) open(ctx context.Context, j *jsonx.Object) (*http.Response, context.CancelFunc, map[string]nsName, error) {
	model := strings.TrimPrefix(j.Str("model"), "zed/")
	models, err := z.rawModels(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	known := map[string]string{}
	for _, m := range models {
		if mo, ok := m.(*jsonx.Object); ok {
			known[mo.Str("id")] = mo.Str("provider")
		}
	}
	prov, ok := known[model]
	if !ok {
		ids := make([]string, 0, len(known))
		for id := range known {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		return nil, nil, nil, &badRequest{fmt.Sprintf("unknown Zed model %q; available: %v", model, ids)}
	}
	if prov != "open_ai" {
		return nil, nil, nil, &badRequest{fmt.Sprintf("Zed provider %q is not supported by the mux (open_ai only)", prov)}
	}
	j = j.Clone()
	if s, ok := j.Val("input").(string); ok { // Zed's parser only takes the item-list form
		j.Set("input", []any{jsonx.Obj("type", "message", "role", "user", "content", []any{jsonx.Obj("type", "input_text", "text", s)})})
	}
	tools, amap := z.tools(j.Arr("tools"))
	items := []any{}
	for _, it := range j.Arr("input") {
		if io, ok := it.(*jsonx.Object); ok {
			if c := zedItem(io); zedItems[c.Str("type")] { // Zed's parser rejects other item types
				items = append(items, c)
			}
		}
	}
	j.Set("input", items)
	j.Set("tools", tools)
	pr := j.Clone()
	pr.Set("model", model)
	pr.Set("stream", true)
	body := jsonx.Obj("thread_id", newUUID(), "prompt_id", newUUID(), "intent", "user_prompt",
		"provider", "open_ai", "model", model, "provider_request", pr)
	if dbg := os.Getenv("ZED_DEBUG"); dbg != "" { // dump the outgoing provider_request (no credentials in it)
		_ = os.WriteFile(dbg, jsonx.MustMarshal(pr), 0o600)
	}
	for _, force := range []bool{false, true} { // one retry with a fresh LLM token when the JWT is rejected
		tok, err := z.llmToken(ctx, force)
		if err != nil {
			return nil, nil, nil, err
		}
		resp, cancel, err := z.do(ctx, "/completions", z.headers(tok), body, 900*time.Second)
		if err != nil {
			return nil, nil, nil, err
		}
		if resp.StatusCode != 401 || force {
			return resp, cancel, amap, nil
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		cancel()
	}
	return nil, nil, nil, errors.New("unreachable")
}

// Stream serves a Responses request from Zed: SSE when streaming, otherwise one JSON response.
func (z *Zed) Stream(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error {
	wantStream := j.Bool("stream")
	resp, cancel, amap, err := z.open(ctx, j)
	if err != nil {
		var br *badRequest
		if errors.As(err, &br) {
			writeJSONError(w, "zed", 400, br.msg, "invalid_request_error")
		} else {
			writeJSONError(w, "zed", 502, fmt.Sprintf("[zed] %v", err), "upstream_error")
		}
		return nil
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		code := resp.StatusCode
		if code == 0 {
			code = 502
		}
		writeJSONError(w, "zed", code, fmt.Sprintf("[zed %d] %s", resp.StatusCode, trunc(string(b), 600)), "upstream_error")
		return nil
	}
	if wantStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
	}
	var final any
	br := bufio.NewReaderSize(resp.Body, 1<<20)
	for {
		raw, rerr := br.ReadBytes('\n')
		line := strings.TrimSpace(string(raw))
		if line != "" {
			obj, perr := jsonx.ParseObject([]byte(line))
			if perr == nil {
				if ev := obj.Obj("event"); ev != nil {
					zedBack(ev, amap)
					if ev.Str("type") == "response.completed" {
						final = ev.Val("response")
					}
					if wantStream {
						if err := zedSSE(w, ev); err != nil {
							return err
						}
					}
				} else if st, ok := obj.Get("status"); ok {
					name, data := "", any(obj)
					switch s := st.(type) {
					case string:
						name = s
					case *jsonx.Object:
						if ks := s.Keys(); len(ks) > 0 {
							name, data = ks[0], s.Val(ks[0])
						}
					}
					if name == "failed" {
						msg := fmt.Sprint(data)
						if d, ok := data.(*jsonx.Object); ok {
							msg = d.Str("message")
						}
						if wantStream {
							return zedSSE(w, jsonx.Obj("type", "response.failed", "response", jsonx.Obj("status", "failed",
								"error", jsonx.Obj("code", "zed_failed", "message", msg))))
						}
						writeJSONError(w, "zed", 502, "[zed] "+msg, "upstream_error")
						return nil
					}
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	if !wantStream {
		if final == nil {
			final = jsonx.Obj("error", "no response.completed from Zed")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.Write(jsonx.MustMarshal(final))
	}
	return nil
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
