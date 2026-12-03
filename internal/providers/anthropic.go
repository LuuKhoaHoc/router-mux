package providers

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/chatbridge"
	"github.com/LuuKhoaHoc/router-mux/internal/claudemsg"
	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/effort"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/paths"
	"github.com/LuuKhoaHoc/router-mux/internal/provider"
	"github.com/LuuKhoaHoc/router-mux/internal/secrets"
)

const oauthBeta = "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,fine-grained-tool-streaming-2025-05-14"

var (
	verOnce sync.Once
	ccVer   = "2.1.310"
)

func claudeCodeVersion() string {
	verOnce.Do(func() {
		if exe := secrets.LookPath("claude"); exe != "" {
			cmd := exec.Command(exe, "--version")
			cmd.Env = secrets.ToolEnv()
			done := make(chan []byte, 1)
			go func() { b, _ := cmd.Output(); done <- b }()
			select {
			case b := <-done:
				if f := strings.Fields(string(b)); len(f) > 0 {
					ccVer = f[0]
				}
			case <-time.After(5 * time.Second):
				_ = cmd.Process.Kill()
			}
		}
	})
	return ccVer
}

// Anthropic is kind = "anthropic" (API key) and, with OAuth set, "claude-oauth" (EXPERIMENTAL: the Claude Code login).
type Anthropic struct {
	provider.Base
	up    *claudemsg.Upstream
	oauth bool
}

func NewAnthropic(name string, cfg config.Table, oauth bool) *Anthropic {
	kind := "anthropic"
	if oauth {
		kind = "claude-oauth"
	}
	p := &Anthropic{Base: provider.NewBase(name, kind, cfg), oauth: oauth}
	base := cfg.Str("base_url")
	if base == "" {
		base = "https://api.anthropic.com"
	}
	p.up = claudemsg.NewUpstream(base, p.authHeaders, oauth)
	p.Fetch = func(ctx context.Context) ([]string, error) {
		o, err := p.up.ListModels(ctx)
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

func (p *Anthropic) extra(h map[string]string) {
	for k, v := range p.Cfg().Table("headers") {
		h[k] = fmt.Sprint(v)
	}
}

func (p *Anthropic) authHeaders() (map[string]string, error) {
	if p.oauth {
		tok, err := p.token()
		if err != nil {
			return nil, err
		}
		h := map[string]string{"Authorization": "Bearer " + tok, "anthropic-version": "2023-06-01", "anthropic-beta": oauthBeta,
			"user-agent": "claude-code/" + claudeCodeVersion() + " (external, cli)", "x-app": "cli", "content-type": "application/json"}
		p.extra(h)
		return h, nil
	}
	key, err := secrets.Resolve(p.Cfg().Str("api_key"), true)
	if err != nil {
		return nil, err
	}
	h := map[string]string{"x-api-key": key, "anthropic-version": "2023-06-01", "content-type": "application/json", "user-agent": "router-mux"}
	p.extra(h)
	return h, nil
}

func (p *Anthropic) token() (string, error) {
	if cmdline := p.Cfg().Str("token_cmd"); cmdline != "" {
		argv, err := secrets.Split(cmdline)
		if err != nil || len(argv) == 0 {
			return "", provider.Errorf(502, fmt.Sprintf("token_cmd of provider '%s' failed: ValueError: %v", p.Name(), err))
		}
		exe := argv[0]
		if !strings.Contains(exe, "/") {
			exe = secrets.LookPath(exe)
		}
		if exe == "" {
			return "", provider.Errorf(502, fmt.Sprintf("token_cmd of provider '%s' failed: FileNotFoundError: %s", p.Name(), argv[0]))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, exe, argv[1:]...)
		cmd.Env = secrets.ToolEnv()
		b, _ := cmd.Output()
		t := strings.TrimSpace(string(b))
		if t == "" {
			return "", provider.Errorf(401, fmt.Sprintf("token_cmd of provider '%s' returned nothing", p.Name()))
		}
		return t, nil
	}
	f := p.Cfg().Str("credentials_file")
	if f == "" {
		f = "~/.claude/.credentials.json"
	}
	var o *jsonx.Object
	if b, err := os.ReadFile(paths.Expand(f)); err == nil {
		if root, err := jsonx.ParseObject(b); err == nil {
			o = root.Obj("claudeAiOauth")
		}
	}
	if o == nil {
		return "", provider.Errorf(401, "no Claude Code login found: sign in with `claude` once, or set token_cmd")
	}
	exp, _ := jsonx.Num(o.Val("expiresAt"))
	if exp/1000 < float64(time.Now().Unix())+60 { // never refreshed here: that would rotate the refresh token and log Claude Code out
		return "", provider.Errorf(401, "the Claude Code login has expired: run `claude` once to refresh it")
	}
	tok, ok := o.Val("accessToken").(string)
	if !ok {
		return "", provider.Errorf(401, "no Claude Code login found: sign in with `claude` once, or set token_cmd")
	}
	return tok, nil
}

func (p *Anthropic) RawModels(ctx context.Context) ([]byte, error) {
	o, err := p.up.ListModels(ctx)
	if err != nil {
		return nil, err
	}
	return jsonx.Marshal(o)
}

// NormalizeModel: haiku-5.5 / claude/haiku-5-5 style ids -> claude-haiku-5-5.
func (p *Anthropic) NormalizeModel(m string) string {
	if !strings.HasPrefix(m, "claude-") {
		for _, pre := range []string{"haiku-", "sonnet-", "opus-", "fable-"} {
			if strings.HasPrefix(m, pre) {
				m = "claude-" + m
				break
			}
		}
	}
	return strings.ReplaceAll(m, ".", "-")
}

func (p *Anthropic) ApplyEffort(c *provider.Ctx, level string) {
	if !p.EffortAllowed(c.Model) {
		return
	}
	if c.Endpoint == "messages" {
		if f := claudemsg.EffortFields(level, c.Model); f.Len() > 0 {
			c.J.Delete("thinking")
			c.J.Delete("output_config")
			for _, k := range f.Keys() {
				c.J.Set(k, f.Val(k))
			}
		}
		return
	}
	effort.Apply(c.J, c.Endpoint, level, "param", "")
}

func (p *Anthropic) Serve(ctx context.Context, c *provider.Ctx, w http.ResponseWriter) error {
	if c.J == nil && c.Endpoint != "other" {
		return provider.Errorf(400, "request body must be a JSON object")
	}
	switch c.Endpoint {
	case "messages":
		return p.up.Relay(ctx, c.J, c.Subpath, c.Headers["anthropic-beta"], w)
	case "responses":
		return p.up.Stream(ctx, c.J, w)
	case "chat":
		return chatbridge.Serve(ctx, c.J, w, pipeOpen(p.up.Stream), "")
	}
	return provider.Errorf(400, fmt.Sprintf("%s provider '%s' supports /v1/messages, /v1/responses and /v1/chat/completions only", p.Kind(), p.Name()))
}
