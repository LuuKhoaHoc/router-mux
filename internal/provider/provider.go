// Package provider holds the interface every upstream implements and the per-request context the server hands it.
package provider

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/effort"
	"github.com/LuuKhoaHoc/router-mux/internal/glob"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

// Ctx is one request after routing: J is the JSON body (model already rewritten to the upstream id), Body the raw bytes.
type Ctx struct {
	Method    string
	Endpoint  string // chat | responses | messages | other
	Subpath   string // path after /v1, with query: /chat/completions?x=1
	J         *jsonx.Object
	Body      []byte
	Headers   map[string]string // client headers, lower-cased keys
	Client    string
	Model     string
	Provider  string
	Effort    string
	EffortSrc string
	Fast      *bool
}

// Error is a failure that maps to an HTTP status for the client (ProviderError in the Python code).
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Errorf builds an *Error.
func Errorf(status int, msg string) *Error { return &Error{Status: status, Message: msg} }

// Provider is one configured upstream.
type Provider interface {
	Name() string
	Kind() string
	Cfg() config.Table
	Supports(endpoint string) bool
	Hidden(model string) bool
	// ListModels is the cached, filtered model id list (never errors: it keeps the last list).
	ListModels() []string
	// RawModels is the body of GET /v1/<provider>/models.
	RawModels(ctx context.Context) ([]byte, error)
	NormalizeModel(model string) string
	ApplyEffort(c *Ctx, level string)
	Serve(ctx context.Context, c *Ctx, w http.ResponseWriter) error
}

// Base carries what every kind shares; kinds embed it and set Fetch.
type Base struct {
	name, kind string
	cfg        config.Table
	Endpoints  []string
	Fetch      func(ctx context.Context) ([]string, error)

	mu     sync.Mutex
	ids    []string
	at     time.Time
	errMsg string
}

func NewBase(name, kind string, cfg config.Table, endpoints ...string) Base {
	if len(endpoints) == 0 {
		endpoints = []string{"chat", "responses", "messages", "other"}
	}
	return Base{name: name, kind: kind, cfg: cfg, Endpoints: endpoints}
}

func (b *Base) Name() string        { return b.name }
func (b *Base) Kind() string        { return b.kind }
func (b *Base) Cfg() config.Table   { return b.cfg }
func (b *Base) ModelsError() string { b.mu.Lock(); defer b.mu.Unlock(); return b.errMsg }

func (b *Base) Supports(endpoint string) bool {
	for _, e := range b.Endpoints {
		if e == endpoint {
			return true
		}
	}
	return false
}

func (b *Base) Hidden(model string) bool {
	for _, p := range b.cfg.List("hide_models") {
		if glob.Match(model, p) {
			return true
		}
	}
	return false
}

func (b *Base) filter(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, m := range ids {
		if !b.Hidden(m) {
			out = append(out, m)
		}
	}
	return out
}

// ListModels: a static `models` list wins; otherwise the upstream list cached for five minutes.
func (b *Base) ListModels() []string {
	if static := b.cfg.List("models"); len(static) > 0 {
		return b.filter(static)
	}
	b.mu.Lock()
	if time.Since(b.at) < 300*time.Second {
		ids := b.ids
		b.mu.Unlock()
		return ids
	}
	b.mu.Unlock()
	var ids []string
	var msg string
	if b.Fetch != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		got, err := b.Fetch(ctx)
		cancel()
		if err != nil { // network, auth, parse: keep the last list
			b.mu.Lock()
			ids = b.ids
			b.mu.Unlock()
			msg = trunc(err.Error(), 200)
		} else {
			ids = b.filter(got)
		}
	}
	b.mu.Lock()
	b.ids, b.at, b.errMsg = ids, time.Now(), msg
	b.mu.Unlock()
	return ids
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// RawModelsDefault is the OpenAI-shaped list of ListModels.
func (b *Base) RawModelsDefault() []byte {
	data := []any{}
	for _, m := range b.ListModels() {
		data = append(data, jsonx.Obj("id", m, "object", "model"))
	}
	return jsonx.MustMarshal(jsonx.Obj("object", "list", "data", data))
}

func (b *Base) NormalizeModel(m string) string { return m }

func (b *Base) EffortAllowed(model string) bool {
	pats := b.cfg.List("effort_models")
	if len(pats) == 0 {
		return true
	}
	for _, p := range pats {
		if glob.Match(model, p) {
			return true
		}
	}
	return false
}

// ApplyEffortDefault writes the level the way the provider's effort_style asks (reasoning_effort / reasoning.effort or a
// model-id suffix limited to effort_style_models).
func ApplyEffortDefault(b *Base, c *Ctx, level string) {
	if !b.EffortAllowed(c.Model) {
		return
	}
	style := b.cfg.Str("effort_style")
	if style == "" {
		style = "param"
	}
	if pats := b.cfg.List("effort_style_models"); style == "suffix" && len(pats) > 0 {
		match := false
		for _, p := range pats {
			if glob.Match(c.Model, p) {
				match = true
				break
			}
		}
		if !match {
			style = "param"
		}
	}
	effort.Apply(c.J, c.Endpoint, level, style, c.EffortSrc)
}
