// Package providers turns config tables into provider.Provider values, by kind.
package providers

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/chatbridge"
	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/httpx"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/provider"
	"github.com/LuuKhoaHoc/router-mux/internal/secrets"
)

var forwardRequest = map[string]bool{"content-type": true, "accept": true, "openai-beta": true, "openai-organization": true,
	"openai-project": true, "idempotency-key": true, "x-request-id": true}

var dropResponse = map[string]bool{"transfer-encoding": true, "connection": true, "content-length": true, "keep-alive": true,
	"set-cookie": true, "content-encoding": true}

// OpenAI is kind = "openai": any OpenAI-compatible server (OpenAI, OpenRouter, Ollama, LM Studio, vLLM, LiteLLM, 9Router, ...).
type OpenAI struct {
	provider.Base
}

func NewOpenAI(name string, cfg config.Table) *OpenAI {
	p := &OpenAI{Base: provider.NewBase(name, "openai", cfg, "chat", "responses", "other")}
	p.Fetch = p.fetchModels
	return p
}

func (p *OpenAI) base() string { return strings.TrimRight(p.Cfg().Str("base_url"), "/") }

func (p *OpenAI) headers(c *provider.Ctx) map[string]string {
	h := map[string]string{}
	if c != nil {
		for k, v := range c.Headers {
			if forwardRequest[k] {
				h[k] = v
			}
		}
	}
	if ref := p.Cfg().Str("api_key"); ref != "" {
		if key, err := secrets.Resolve(ref, false); err == nil && key != "" {
			h["Authorization"] = "Bearer " + key
		}
	}
	for k, v := range p.Cfg().Table("headers") {
		h[k] = fmt.Sprint(v)
	}
	if _, ok := h["User-Agent"]; !ok {
		h["User-Agent"] = "router-mux"
	}
	return h
}

func (p *OpenAI) fetchModels(ctx context.Context) ([]string, error) {
	if !p.Cfg().Bool("discover_models", true) {
		return nil, nil
	}
	resp, cancel, err := httpx.Do(ctx, nil, "GET", p.base()+"/models", nil, p.headers(nil), 15*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	body, err := readAll(resp.Body, 32<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	o, err := jsonx.ParseObject(body)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, m := range o.Arr("data") {
		if mo, ok := m.(*jsonx.Object); ok && mo.Str("id") != "" {
			ids = append(ids, mo.Str("id"))
		}
	}
	return ids, nil
}

func (p *OpenAI) RawModels(ctx context.Context) ([]byte, error) { return p.RawModelsDefault(), nil }

func (p *OpenAI) ApplyEffort(c *provider.Ctx, level string) {
	provider.ApplyEffortDefault(&p.Base, c, level)
}

func (p *OpenAI) Serve(ctx context.Context, c *provider.Ctx, w http.ResponseWriter) error {
	data := c.Body
	if c.J != nil {
		if c.Endpoint == "responses" {
			dropForeignReasoning(c.J)
		}
		data = jsonx.MustMarshal(c.J)
	}
	timeout := time.Duration(p.Cfg().Int("timeout", 600)) * time.Second
	resp, cancel, err := httpx.Do(ctx, nil, c.Method, p.base()+c.Subpath, data, p.headers(c), timeout)
	if err != nil {
		return err
	}
	defer cancel()
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		if dropResponse[strings.ToLower(k)] {
			continue
		}
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	isSSE := strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream")
	if resp.StatusCode == 200 && c.Endpoint == "chat" && isSSE && p.Cfg().Bool("fix_empty_stream", false) {
		return relayEmptySafe(resp.Body, w)
	}
	return httpx.Relay(w, resp.Body)
}

// sseState reports whether one chat SSE event carries text or a tool call, and the chunk that ends the turn with finish_reason=stop.
func sseState(ev []byte) (has bool, end *jsonx.Object) {
	for _, line := range strings.Split(strings.ReplaceAll(string(ev), "\r\n", "\n"), "\n") {
		if !strings.HasPrefix(line, "data:") || strings.TrimSpace(line[5:]) == "[DONE]" {
			continue
		}
		j, err := jsonx.ParseObject([]byte(line[5:]))
		if err != nil {
			continue
		}
		for _, ch := range j.Arr("choices") {
			c, ok := ch.(*jsonx.Object)
			if !ok {
				continue
			}
			d := c.Obj("delta")
			if d != nil && (truthy(d.Val("content")) || truthy(d.Val("tool_calls"))) {
				has = true
			}
			if c.Str("finish_reason") == "stop" {
				end = j
			}
		}
	}
	return has, end
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return x != ""
	case []any:
		return len(x) > 0
	case bool:
		return x
	case *jsonx.Object:
		return x.Len() > 0
	}
	return true
}

func fallbackEvent(end *jsonx.Object) []byte {
	c := jsonx.Obj("id", end.Val("id"), "object", "chat.completion.chunk", "created", end.Val("created"), "model", end.Val("model"),
		"choices", []any{jsonx.Obj("index", 0, "delta", jsonx.Obj("content", chatbridge.EmptyReply), "finish_reason", nil)})
	return append(append([]byte("data: "), jsonx.MustMarshal(c)...), '\n', '\n')
}

// relayEmptySafe passes chat SSE through event by event; a turn that ends with finish_reason=stop but no text and no
// tool call gets a short fallback text (some agent harnesses turn an empty stream into an error and retry forever).
func relayEmptySafe(r interface{ Read([]byte) (int, error) }, w http.ResponseWriter) error {
	fl, _ := w.(http.Flusher)
	var buf []byte
	seen := false
	tmp := make([]byte, 64*1024)
	write := func(b []byte) error {
		if _, err := w.Write(b); err != nil {
			return err
		}
		if fl != nil {
			fl.Flush()
		}
		return nil
	}
	for {
		n, err := r.Read(tmp)
		buf = append(buf, tmp[:n]...)
		for {
			i := bytes.Index(buf, []byte("\n\n"))
			if i < 0 {
				break
			}
			ev := buf[:i]
			head, end := sseState(ev)
			seen = seen || head
			if end != nil && !seen {
				if werr := write(fallbackEvent(end)); werr != nil {
					return werr
				}
				seen = true
			}
			if werr := write(append(append([]byte{}, ev...), '\n', '\n')); werr != nil {
				return werr
			}
			buf = buf[i+2:]
		}
		if err != nil {
			if len(buf) > 0 {
				if werr := write(buf); werr != nil {
					return werr
				}
			}
			if err.Error() == "EOF" {
				return nil
			}
			return err
		}
	}
}
