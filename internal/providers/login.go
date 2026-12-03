package providers

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/LuuKhoaHoc/router-mux/internal/chatbridge"
	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/experimental"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/provider"
)

// responsesOnly serves /v1/responses and /v1/chat/completions from a Responses-speaking upstream.
type responsesOnly struct {
	provider.Base
	stream        func(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error
	chatDefaultEf string
}

func (p *responsesOnly) ApplyEffort(c *provider.Ctx, level string) {
	provider.ApplyEffortDefault(&p.Base, c, level)
}

func (p *responsesOnly) Serve(ctx context.Context, c *provider.Ctx, w http.ResponseWriter) error {
	switch c.Endpoint {
	case "responses":
		dropForeignReasoning(c.J)
		return p.stream(ctx, c.J, w)
	case "chat":
		return chatbridge.Serve(ctx, c.J, w, pipeOpen(p.stream), p.chatDefaultEf)
	}
	return provider.Errorf(400, fmt.Sprintf("%s provider '%s' supports /v1/responses and /v1/chat/completions only", p.Kind(), p.Name()))
}

// CodexLogin is kind = "codex-login" (EXPERIMENTAL: the ChatGPT plan login of the Codex CLI).
type CodexLogin struct{ responsesOnly }

func NewCodexLogin(name string, cfg config.Table) *CodexLogin {
	experimental.ConfigureCodex(cfg.Str("auth_file"))
	p := &CodexLogin{responsesOnly{Base: provider.NewBase(name, "codex-login", cfg, "chat", "responses")}}
	p.stream = func(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error {
		j = j.Clone()
		j.Set("model", "openai-codex/"+j.Str("model"))
		return experimental.CodexStream(ctx, j, w)
	}
	p.Fetch = func(ctx context.Context) ([]string, error) {
		ms, err := experimental.CodexModels(ctx)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, m := range ms {
			if mo, ok := m.(*jsonx.Object); ok {
				ids = append(ids, mo.Str("slug"))
			}
		}
		return ids, nil
	}
	return p
}

func (p *CodexLogin) RawModels(ctx context.Context) ([]byte, error) {
	ms, err := experimental.CodexModels(ctx)
	if err != nil {
		return nil, err
	}
	data := []any{}
	for _, m := range ms {
		if mo, ok := m.(*jsonx.Object); ok {
			data = append(data, jsonx.Obj("id", mo.Val("slug"), "object", "model"))
		}
	}
	return jsonx.Marshal(jsonx.Obj("object", "list", "data", data))
}

// Zed is kind = "zed" (EXPERIMENTAL: Zed's hosted models through the Zed login).
type Zed struct {
	responsesOnly
	z *experimental.Zed
}

func optStr(cfg config.Table, k string) *string {
	v, ok := cfg[k]
	if !ok {
		return nil
	}
	switch x := v.(type) {
	case string:
		return &x
	case []any:
		var parts []string
		for _, e := range x {
			parts = append(parts, fmt.Sprint(e))
		}
		s := strings.Join(parts, ",")
		return &s
	}
	return nil
}

func NewZed(name string, cfg config.Table) *Zed {
	p := &Zed{responsesOnly: responsesOnly{Base: provider.NewBase(name, "zed", cfg, "chat", "responses"), chatDefaultEf: "medium"}}
	p.z = experimental.NewZed(optStr(cfg, "proxy"), optStr(cfg, "mcp_allow"))
	p.stream = func(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error {
		j = j.Clone()
		j.Set("model", "zed/"+j.Str("model"))
		return p.z.Stream(ctx, j, w)
	}
	p.Fetch = func(ctx context.Context) ([]string, error) {
		o, err := p.z.ListModels(ctx)
		if err != nil {
			return nil, err
		}
		var ids []string
		for _, m := range o.Arr("data") {
			if mo, ok := m.(*jsonx.Object); ok {
				ids = append(ids, mo.Str("id"))
			}
		}
		return ids, nil
	}
	return p
}

func (p *Zed) RawModels(ctx context.Context) ([]byte, error) {
	o, err := p.z.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	return jsonx.Marshal(o)
}
