// Package link plugs router-mux into other tools (`router-mux link <tool>`) and takes it out again (`unlink`).
//
// Rules: nothing is written without --apply (the default is a diff); the file is backed up once as <file>.router-mux.bak; the
// change is a marked block that unlink removes, so the rest of the file is never rewritten. Tools whose settings hold no
// comments-safe place for a block (Claude Code's plain JSON) get an exact key edit that remembers the previous values.
package link

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/difflib"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonedit"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/paths"
)

var Harnesses = []string{"codex", "omp", "opencode", "zed", "claude-code"}

const (
	Name      = "router-mux"
	HashBegin = "# >>> router-mux (managed by `router-mux link`; remove with `router-mux unlink`)"
	HashEnd   = "# <<< router-mux"
)

// hashCore is the block itself; a blank line right before it goes with it (see strip).
var hashCore = regexp.MustCompile(`(?s)[ \t]*# >>> router-mux.*?\n.*?[ \t]*# <<< router-mux[ \t]*\n?`)

type LinkError struct{ Message string }

func (e LinkError) Error() string { return e.Message }

func errf(format string, a ...any) error { return LinkError{fmt.Sprintf(format, a...)} }

type Plan struct {
	Harness  string
	Path     string
	Old, New string
	Notes    []string
	Created  bool
	Registry *jsonx.Object
}

func (p Plan) Changed() bool { return p.Old != p.New }

func (p Plan) withReg() Plan {
	if p.Registry == nil {
		p.Registry = jsonx.NewObject()
	}
	return p
}

func (p Plan) Diff() string {
	n := filepath.Base(p.Path)
	return difflib.Unified(difflib.SplitLines(p.Old), difflib.SplitLines(p.New), "a/"+n, "b/"+n)
}

// ---- registry ----------------------------------------------------------------------------------------------------------
func regPath() string { return filepath.Join(paths.ConfigDir(), "links.json") }

func regLoad() *jsonx.Object {
	b, err := os.ReadFile(regPath())
	if err != nil {
		return jsonx.NewObject()
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		return jsonx.NewObject()
	}
	return o
}

func sortKeys(v any) any {
	switch x := v.(type) {
	case *jsonx.Object:
		keys := x.Keys()
		sort.Strings(keys)
		o := jsonx.NewObject()
		for _, k := range keys {
			o.Set(k, sortKeys(x.Val(k)))
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = sortKeys(e)
		}
		return out
	}
	return v
}

func regSave(o *jsonx.Object) error {
	p := regPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o777); err != nil {
		return err
	}
	b, err := jsonx.MarshalIndentPy(sortKeys(o), 2, true)
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o666) // like Path.write_text: the umask decides
}

// ---- helpers -----------------------------------------------------------------------------------------------------------
// FetchModels lists model ids from a running mux; nil when it is not reachable.
func FetchModels(baseURL, token string, timeout time.Duration) []string {
	req, err := http.NewRequest("GET", strings.TrimRight(baseURL, "/")+"/models", nil)
	if err != nil {
		return nil
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "router-mux")
	r, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil
	}
	defer r.Body.Close()
	if r.StatusCode >= 400 {
		return nil
	}
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		return nil
	}
	var ids []string
	for _, m := range o.Arr("data") {
		if mo, ok := m.(*jsonx.Object); ok && mo.Str("id") != "" {
			ids = append(ids, mo.Str("id"))
		}
	}
	return ids
}

func tomlStr(s string) string { return jsonx.QuotePy(s, false) }

func strip(s string) string {
	var out strings.Builder
	last := 0
	for last <= len(s) {
		loc := hashCore.FindStringIndex(s[last:])
		if loc == nil {
			break
		}
		start, end := last+loc[0], last+loc[1]
		if start-1 >= last && start >= 2 && s[start-1] == '\n' && s[start-2] == '\n' { // (?:(?<=\n)\n)?
			start--
		}
		out.WriteString(s[last:start])
		last = end
		if end == start { // empty match cannot happen (the block has literal text), kept as a guard
			break
		}
	}
	out.WriteString(s[last:])
	return out.String()
}

func read(p string) (string, bool, error) {
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return "", true, nil
	}
	return string(b), false, err
}

func jsoncTarget(home string, names ...string) string {
	for _, n := range names {
		if _, err := os.Stat(filepath.Join(home, n)); err == nil {
			return filepath.Join(home, n)
		}
	}
	return filepath.Join(home, names[0])
}

type ctx struct {
	baseURL, token string
	env            bool
	models         []string
}

var (
	codexUnmanaged    = regexp.MustCompile(`(?m)^\[model_providers\.(?:"router-mux"|router-mux)\]`)
	ompUnmanaged      = regexp.MustCompile(`(?m)^\s+router-mux:\s*$`)
	ompProviders      = regexp.MustCompile(`(?m)^providers:[ \t]*\n`)
	ompProvidersInl   = regexp.MustCompile(`(?m)^providers:`)
	jsonUnmanagedName = regexp.MustCompile(`(?m)^\s*"router-mux"\s*:`)
)

// ---- per tool ----------------------------------------------------------------------------------------------------------
func planCodex(home string, c ctx) (Plan, error) {
	p := filepath.Join(home, ".codex", "config.toml")
	old, created, err := read(p)
	if err != nil {
		return Plan{}, err
	}
	base := strip(old)
	if codexUnmanaged.MatchString(base) {
		return Plan{}, errf("%s already has an unmanaged [model_providers.router-mux]; remove it or edit it by hand", p)
	}
	auth := "experimental_bearer_token = " + tomlStr(c.token)
	if c.env {
		auth = `env_key = "ROUTER_MUX_TOKEN"`
	}
	block := HashBegin + "\n[model_providers.router-mux]\nname = \"router-mux\"\nbase_url = " + tomlStr(c.baseURL) + "\n" +
		"wire_api = \"responses\"\n" + auth + "\n" + HashEnd + "\n"
	sep := ""
	if base != "" && !strings.HasSuffix(base, "\n\n") {
		if strings.HasSuffix(base, "\n") {
			sep = "\n"
		} else {
			sep = "\n\n"
		}
	}
	notes := []string{"use it: codex -c 'model_provider=\"router-mux\"' -m <provider>/<model>   (the default model_provider is not changed)"}
	if c.env {
		notes = append(notes, "export ROUTER_MUX_TOKEN=$(router-mux token) where Codex starts (GUI launchers do not read your shell profile)")
	}
	return Plan{Harness: "codex", Path: p, Old: old, New: base + sep + block, Notes: notes, Created: created}, nil
}

func planOmp(home string, c ctx) (Plan, error) {
	p := filepath.Join(home, ".omp", "agent", "models.yml")
	old, created, err := read(p)
	if err != nil {
		return Plan{}, err
	}
	base := strip(old)
	if ompUnmanaged.MatchString(base) {
		return Plan{}, errf("%s already has an unmanaged `router-mux:` provider; remove it or edit it by hand", p)
	}
	block := "  " + HashBegin + "\n  router-mux:\n    baseUrl: " + c.baseURL + "\n    auth: apiKey\n    apiKey: " + c.token + "\n" +
		"    api: openai-completions\n    discovery:\n      type: openai-models-list\n  " + HashEnd + "\n"
	var nw string
	if loc := ompProviders.FindStringIndex(base); loc != nil {
		nw = base[:loc[1]] + block + base[loc[1]:]
	} else if ompProvidersInl.MatchString(base) {
		return Plan{}, errf("%s: `providers:` is written inline; add the provider by hand", p)
	} else {
		sep := ""
		if base != "" && !strings.HasSuffix(base, "\n") {
			sep = "\n"
		}
		nw = base + sep + "providers:\n" + block
	}
	return Plan{Harness: "omp", Path: p, Old: old, New: nw, Notes: []string{"omp has no env-reference for apiKey that router-mux relies on, so the token is written literally"}, Created: created}, nil
}

func planOpencode(home string, c ctx) (Plan, error) {
	p := jsoncTarget(home, ".config/opencode/opencode.jsonc", ".config/opencode/opencode.json")
	old, created, err := read(p)
	if err != nil {
		return Plan{}, err
	}
	key := c.token
	if c.env {
		key = "{env:ROUTER_MUX_TOKEN}"
	}
	models := jsonx.NewObject()
	for _, m := range c.models {
		models.Set(m, jsonx.Obj("name", m))
	}
	vb, _ := jsonx.MarshalIndentPy(jsonx.Obj("npm", "@ai-sdk/openai-compatible", "name", "router-mux",
		"options", jsonx.Obj("baseURL", c.baseURL, "apiKey", key), "models", models), 2, true)
	if jsonUnmanagedName.MatchString(jsonedit.RemoveBlock(old)) {
		return Plan{}, errf("%s already has an unmanaged \"router-mux\" provider; remove it or edit it by hand", p)
	}
	nw, err := jsonedit.InsertMember(old, []string{"provider"}, Name, string(vb))
	if err != nil {
		var je jsonedit.JsoncError
		if errors.As(err, &je) {
			return Plan{}, errf("%s: %s", p, je.Message)
		}
		return Plan{}, err
	}
	var notes []string
	if len(c.models) == 0 {
		notes = append(notes, "the mux was not reachable, so no models were listed: start it and run link again to refresh")
	}
	notes = append(notes, "opencode lists models explicitly: run `router-mux link opencode --apply` again after adding providers")
	return Plan{Harness: "opencode", Path: p, Old: old, New: nw, Notes: notes, Created: created}, nil
}

func planZed(home string, c ctx) (Plan, error) {
	p := filepath.Join(home, ".config", "zed", "settings.json")
	old, created, err := read(p)
	if err != nil {
		return Plan{}, err
	}
	models := []any{}
	for _, m := range c.models {
		models = append(models, jsonx.Obj("name", m, "display_name", m, "max_tokens", 128000))
	}
	vb, _ := jsonx.MarshalIndentPy(jsonx.Obj("api_url", c.baseURL, "available_models", models), 2, true)
	if jsonUnmanagedName.MatchString(jsonedit.RemoveBlock(old)) {
		return Plan{}, errf("%s already has an unmanaged \"router-mux\" entry; remove it or edit it by hand", p)
	}
	nw, err := jsonedit.InsertMember(old, []string{"language_models", "openai_compatible"}, Name, string(vb))
	if err != nil {
		var je jsonedit.JsoncError
		if errors.As(err, &je) {
			return Plan{}, errf("%s: %s", p, je.Message)
		}
		return Plan{}, err
	}
	notes := []string{"Zed keeps API keys out of settings.json: paste the token (router-mux token) in Zed's provider settings, or export it as ROUTER_MUX_API_KEY before starting Zed",
		"max_tokens is set to 128000 for every model: adjust per model if you know the real context size"}
	return Plan{Harness: "zed", Path: p, Old: old, New: nw, Notes: notes, Created: created}, nil
}

var claudeKeys = []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_AUTH_TOKEN"}

func planClaude(home string, c ctx, unlink bool) (Plan, error) {
	p := filepath.Join(home, ".claude", "settings.json")
	old, created, err := read(p)
	if err != nil {
		return Plan{}, err
	}
	d := jsonx.NewObject()
	if strings.TrimSpace(old) != "" {
		o, perr := jsonx.ParseObject([]byte(old))
		if perr != nil {
			return Plan{}, errf("%s is not plain JSON (comments?): set ANTHROPIC_BASE_URL and ANTHROPIC_AUTH_TOKEN by hand", p)
		}
		d = o
	}
	env := d.Obj("env")
	if env == nil {
		env = jsonx.NewObject()
		d.Set("env", env)
	}
	var prev *jsonx.Object
	if e := regLoad().Obj("claude-code"); e != nil {
		prev = e.Obj("prev")
	}
	if prev == nil {
		prev = jsonx.NewObject()
		for _, k := range claudeKeys {
			prev.Set(k, env.Val(k))
		}
	}
	if unlink {
		for _, k := range claudeKeys {
			if v := prev.Val(k); v == nil {
				env.Delete(k)
			} else {
				env.Set(k, v)
			}
		}
		if env.Len() == 0 {
			d.Delete("env")
		}
	} else {
		env.Set("ANTHROPIC_BASE_URL", strings.TrimSuffix(c.baseURL, "/v1"))
		env.Set("ANTHROPIC_AUTH_TOKEN", c.token)
	}
	b, err := jsonx.MarshalIndentPy(d, 2, false)
	if err != nil {
		return Plan{}, err
	}
	notes := []string{"this redirects Claude Code to the mux for every session: models must be written provider/model (for example anthropic/claude-sonnet-5-5)"}
	return Plan{Harness: "claude-code", Path: p, Old: old, New: string(b) + "\n", Notes: notes, Created: created, Registry: jsonx.Obj("prev", prev)}, nil
}

// PlanLink computes the change for one tool; models nil asks the running mux.
func PlanLink(harness, home, baseURL, token string, env bool, models []string, modelsGiven bool) (Plan, error) {
	known := false
	for _, h := range Harnesses {
		known = known || h == harness
	}
	if !known {
		return Plan{}, errf("unknown tool '%s'; choose from %s", harness, strings.Join(Harnesses, ", "))
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if !modelsGiven {
		models = FetchModels(baseURL, token, 5*time.Second)
	}
	c := ctx{baseURL: strings.TrimRight(baseURL, "/"), token: token, env: env, models: models}
	var p Plan
	var err error
	switch harness {
	case "codex":
		p, err = planCodex(home, c)
	case "omp":
		p, err = planOmp(home, c)
	case "opencode":
		p, err = planOpencode(home, c)
	case "zed":
		p, err = planZed(home, c)
	default:
		p, err = planClaude(home, c, false)
	}
	return p.withReg(), err
}

// PlanUnlink computes what removes the block (or restores the previous Claude Code values).
func PlanUnlink(harness, home string) (Plan, error) {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	if harness == "claude-code" {
		if !regLoad().Has("claude-code") {
			return Plan{}, errf("claude-code was not linked by router-mux")
		}
		p, err := planClaude(home, ctx{}, true)
		return p.withReg(), err
	}
	var p string
	var edit func(string) string
	switch harness {
	case "codex":
		p, edit = filepath.Join(home, ".codex/config.toml"), strip
	case "omp":
		p, edit = filepath.Join(home, ".omp/agent/models.yml"), strip
	case "opencode":
		p, edit = jsoncTarget(home, ".config/opencode/opencode.jsonc", ".config/opencode/opencode.json"), jsonedit.RemoveBlock
	case "zed":
		p, edit = filepath.Join(home, ".config/zed/settings.json"), jsonedit.RemoveBlock
	default:
		return Plan{}, errf("unknown tool '%s'; choose from %s", harness, strings.Join(Harnesses, ", "))
	}
	old, _, err := read(p)
	if err != nil {
		return Plan{}, err
	}
	return Plan{Harness: harness, Path: p, Old: old, New: edit(old)}.withReg(), nil
}

var emptyAfterUnlink = regexp.MustCompile(`\A\s*(\{\s*\}|providers:)?\s*\z`)

// Apply writes the plan (backup once, keep the file mode). It returns the backup path or "".
func Apply(p Plan, linking bool) (string, error) {
	reg := regLoad()
	backup := ""
	var mode os.FileMode = 0o600
	if st, err := os.Stat(p.Path); err == nil {
		mode = st.Mode().Perm()
		bak := p.Path + ".router-mux.bak"
		if _, berr := os.Stat(bak); linking && berr != nil {
			if err := copyFile(p.Path, bak, st); err != nil {
				return "", err
			}
			backup = bak
		}
	} else if err := os.MkdirAll(filepath.Dir(p.Path), 0o777); err != nil {
		return "", err
	}
	tmp := p.Path + ".router-mux.tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return "", err
	}
	if _, err := f.WriteString(p.New); err != nil {
		f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p.Path); err != nil {
		return "", err
	}
	if linking {
		created := p.Created
		if prev := reg.Obj(p.Harness); prev != nil && prev.Bool("created") {
			created = true
		}
		e := jsonx.Obj("file", p.Path, "created", created)
		if p.Registry != nil {
			for _, k := range p.Registry.Keys() {
				e.Set(k, p.Registry.Val(k))
			}
		}
		reg.Set(p.Harness, e)
	} else {
		entry := reg.Obj(p.Harness)
		reg.Delete(p.Harness)
		if entry != nil && entry.Bool("created") && emptyAfterUnlink.MatchString(p.New) { // we created the file and nothing else is in it
			_ = os.Remove(p.Path)
		}
	}
	return backup, regSave(reg)
}

func copyFile(src, dst string, st os.FileInfo) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	if err := os.WriteFile(dst, b, st.Mode().Perm()); err != nil {
		return err
	}
	_ = os.Chmod(dst, st.Mode().Perm())
	return os.Chtimes(dst, st.ModTime(), st.ModTime())
}

var _ = json.Number("")
