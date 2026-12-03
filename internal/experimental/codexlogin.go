// Package experimental holds the providers that reuse a personal login outside the vendor's official client.
// EXPERIMENTAL: not official APIs; they may break, and using a login this way may violate the vendor's terms (see SECURITY.md).
package experimental

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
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

// CodexURL is the ChatGPT-plan Codex backend used as a Responses-API upstream (provider kind "codex-login").
const CodexURL = "https://chatgpt.com/backend-api/codex/responses"

// CodexModelsURL is the plan's model list, as the Codex CLI fetches it. client_version gates which models appear.
const CodexModelsURL = "https://chatgpt.com/backend-api/codex/models?client_version=0.173.0"

var codexDrop = []string{"max_output_tokens", "max_tokens", "temperature", "top_p", "user", "metadata"}

var (
	codexMu   sync.Mutex
	codexAuth = expand(envOr("CODEX_AUTH_FILE", "~/.codex/auth.json"))
)

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func expand(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return h + p[1:]
		}
	}
	return p
}

// ConfigureCodex sets the auth file (a provider's auth_file overrides CODEX_AUTH_FILE). Empty keeps the current one.
func ConfigureCodex(authFile string) {
	if authFile == "" {
		return
	}
	codexMu.Lock()
	codexAuth = expand(authFile)
	codexMu.Unlock()
}

func codexAuthFile() string { codexMu.Lock(); defer codexMu.Unlock(); return codexAuth }

// jwtExp is the exp claim of a JWT, 0 when it cannot be read.
func jwtExp(tok string) float64 {
	parts := strings.Split(tok, ".")
	if len(parts) < 2 {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	o, err := jsonx.ParseObject(raw)
	if err != nil {
		return 0
	}
	f, _ := jsonx.Num(o.Val("exp"))
	return f
}

func codexTokens() (*jsonx.Object, error) {
	b, err := os.ReadFile(codexAuthFile())
	if err != nil {
		return nil, err
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		return nil, err
	}
	t := o.Obj("tokens")
	if t == nil {
		return nil, errors.New("no tokens in the Codex auth file")
	}
	return t, nil
}

// CodexCreds returns the access token and account id. The token is NEVER refreshed here: a refresh rotates the
// refresh token and would log the Codex CLI out.
func CodexCreds() (token, account string, err error) {
	t, err := codexTokens()
	if err != nil {
		return "", "", err
	}
	token, account = t.Str("access_token"), t.Str("account_id")
	if token == "" || account == "" {
		return "", "", errors.New("incomplete Codex login")
	}
	if jwtExp(token) < float64(time.Now().Unix())+60 {
		return "", "", errors.New("openai-codex token expired: run `codex` once to refresh ~/.codex/auth.json")
	}
	return token, account, nil
}

// IsLoginToken reports whether tok is the current ChatGPT access token of the Codex login (constant-time compare).
func IsLoginToken(tok string) bool {
	if tok == "" {
		return false
	}
	t, err := codexTokens()
	if err != nil {
		return false
	}
	cur := t.Str("access_token")
	return cur != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(cur)) == 1
}

// CodexModels returns the visible models of the signed-in ChatGPT plan (full catalog entries).
func CodexModels(ctx context.Context) ([]any, error) {
	token, account, err := CodexCreds()
	if err != nil {
		return nil, err
	}
	resp, cancel, err := httpx.Do(ctx, nil, "GET", CodexModelsURL, nil, map[string]string{
		"Authorization": "Bearer " + token, "chatgpt-account-id": account, "originator": "codex_cli_rs",
		"User-Agent": "codex_cli_rs/0.173.0"}, 30*time.Second)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP Error %d", resp.StatusCode)
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		return nil, err
	}
	var out []any
	for _, m := range o.Arr("models") {
		if mo, ok := m.(*jsonx.Object); ok && mo.Str("visibility") == "list" {
			out = append(out, mo)
		}
	}
	return out, nil
}

func writeJSONError(w http.ResponseWriter, tag string, code int, msg, typ string) {
	fmt.Fprintf(os.Stderr, "[mux] %s error %d: %s\n", tag, code, trunc(msg, 400))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	w.Write(jsonx.MustMarshal(jsonx.Obj("error", jsonx.Obj("message", msg, "type", typ))))
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}

// CodexStream serves a Responses request from the ChatGPT-plan backend: SSE when the client asked to stream,
// otherwise the final response object.
func CodexStream(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error {
	j = j.Clone()
	if m := strings.TrimPrefix(j.Str("model"), "openai-codex/"); m != j.Str("model") {
		j.Set("model", m)
	}
	wantStream := j.Bool("stream")
	for _, k := range codexDrop {
		j.Delete(k)
	}
	j.Set("stream", true)
	j.Set("store", false)
	if !j.Has("instructions") {
		j.Set("instructions", "You are a helpful assistant.")
	}
	token, account, err := CodexCreds()
	if err != nil {
		writeJSONError(w, "openai-codex", 401, "[route_openai] "+err.Error(), "upstream_error")
		return nil
	}
	resp, cancel, err := httpx.Do(ctx, nil, "POST", CodexURL, jsonx.MustMarshal(j), map[string]string{
		"Authorization": "Bearer " + token, "chatgpt-account-id": account, "originator": "codex_cli_rs",
		"OpenAI-Beta": "responses=experimental", "Content-Type": "application/json",
		"Accept": "text/event-stream", "User-Agent": "codex_cli_rs/0.1"}, 900*time.Second)
	if err != nil {
		writeJSONError(w, "openai-codex", 502, fmt.Sprintf("[route_openai] %v", err), "upstream_error")
		return nil
	}
	defer cancel()
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 500))
		writeJSONError(w, "openai-codex", resp.StatusCode, fmt.Sprintf("[route_openai] upstream %d: %s", resp.StatusCode, b), "upstream_error")
		return nil
	}
	if wantStream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		return httpx.Relay(w, resp.Body)
	}
	var final any
	br := bufio.NewReaderSize(resp.Body, 1<<20)
	for {
		line, err := br.ReadString('\n')
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "data:") && strings.Contains(line, `"response.completed"`) {
			if o, perr := jsonx.ParseObject([]byte(line[5:])); perr == nil {
				final = o.Val("response")
			}
		}
		if err != nil {
			break
		}
	}
	if final == nil {
		writeJSONError(w, "openai-codex", 502, "[route_openai] stream ended without response.completed", "upstream_error")
		return nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(200)
	w.Write(jsonx.MustMarshal(final))
	return nil
}
