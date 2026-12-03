package golden

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/config"
	"github.com/LuuKhoaHoc/router-mux/internal/effort"
	"github.com/LuuKhoaHoc/router-mux/internal/fast"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/router"
	"github.com/LuuKhoaHoc/router-mux/internal/secrets"
)

func load(t *testing.T) *jsonx.Object {
	t.Helper()
	b, err := os.ReadFile("core.json")
	if err != nil {
		t.Fatal(err)
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

// plain converts the jsonx model into the shapes TOML decoding gives: map[string]any, []any, int64, float64, string, bool.
func plain(v any) any {
	switch x := v.(type) {
	case *jsonx.Object:
		m := map[string]any{}
		for _, k := range x.Keys() {
			m[k] = plain(x.Val(k))
		}
		return m
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = plain(e)
		}
		return out
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i
		}
		f, _ := x.Float64()
		return f
	}
	return v
}

func tbl(v any) config.Table {
	m, _ := plain(v).(map[string]any)
	return config.Table(m)
}

func rowsOf(o *jsonx.Object, k string) []*jsonx.Object {
	var out []*jsonx.Object
	for _, r := range o.Arr(k) {
		out = append(out, r.(*jsonx.Object))
	}
	return out
}

func ms(o any) string { return string(jsonx.MustMarshal(o)) }

func strs(v any) []string {
	var out []string
	for _, e := range v.([]any) {
		out = append(out, e.(string))
	}
	return out
}

func TestParseSuffix(t *testing.T) {
	for _, r := range rowsOf(load(t), "parse_suffix") {
		in := r.Str("in")
		base, lvl, f := effort.ParseSuffix(in)
		want := r.Arr("out")
		wl, _ := want[1].(string)
		var wf *bool
		if b, ok := want[2].(bool); ok {
			wf = &b
		}
		if base != want[0].(string) || lvl != wl || !reflect.DeepEqual(f, wf) {
			t.Errorf("%q: got (%q,%q,%v) want %v", in, base, lvl, f, want)
		}
	}
}

func TestStripMarkers(t *testing.T) {
	for _, r := range rowsOf(load(t), "strip_markers") {
		j := r.Obj("in").Clone()
		lvl := effort.StripMarkers(j)
		wl, _ := r.Val("level").(string)
		if lvl != wl || ms(j) != ms(r.Val("out")) {
			t.Errorf("%s: got %q %s\n want %q %s", ms(r.Val("in")), lvl, ms(j), wl, ms(r.Val("out")))
		}
	}
}

func TestClamp(t *testing.T) {
	for _, r := range rowsOf(load(t), "clamp") {
		if got := effort.Clamp(r.Str("level"), strs(r.Val("sup"))); got != r.Str("out") {
			t.Errorf("%v: got %q want %q", ms(r), got, r.Str("out"))
		}
	}
}

func hdr(o *jsonx.Object) map[string]string {
	m := map[string]string{}
	for _, k := range o.Keys() {
		m[k] = o.Str(k)
	}
	return m
}

func TestEffortResolve(t *testing.T) {
	rows := rowsOf(load(t), "effort_resolve")
	if len(rows) < 200 {
		t.Fatalf("only %d vectors", len(rows))
	}
	for _, r := range rows {
		j := r.Obj("body").Clone()
		me, _ := r.Val("model_effort").(string)
		lvl, src := effort.Resolve(j, r.Str("ep"), hdr(r.Obj("headers")), me, effort.Inputs{Provider: "p", Model: "m", Client: "c1",
			Cfg: tbl(r.Val("cfg")), State: plain(r.Val("st")).(map[string]any), ProviderCfg: tbl(r.Val("pc"))})
		wl, _ := r.Val("level").(string)
		ws, _ := r.Val("source").(string)
		if lvl != wl || src != ws || ms(j) != ms(r.Val("out")) {
			t.Fatalf("%s\n got %q/%q %s\n want %q/%q %s", ms(r), lvl, src, ms(j), wl, ws, ms(r.Val("out")))
		}
	}
}

func TestEffortApply(t *testing.T) {
	for _, r := range rowsOf(load(t), "effort_apply") {
		j := r.Obj("body").Clone()
		src, _ := r.Val("src").(string)
		effort.Apply(j, r.Str("ep"), r.Str("level"), r.Str("style"), src)
		if ms(j) != ms(r.Val("out")) {
			t.Fatalf("%s\n got %s", ms(r), ms(j))
		}
	}
}

func opt(v any) *bool {
	if b, ok := v.(bool); ok {
		return &b
	}
	return nil
}

func TestFastResolve(t *testing.T) {
	for _, r := range rowsOf(load(t), "fast_resolve") {
		got := fast.Resolve(hdr(r.Obj("headers")), opt(r.Val("mf")), fast.Inputs{Provider: "p", Client: r.Str("client"),
			Cfg: tbl(r.Val("cfg")), State: plain(r.Val("st")).(map[string]any), ProviderCfg: tbl(r.Val("pc"))})
		if !reflect.DeepEqual(got, opt(r.Val("out"))) {
			t.Fatalf("%s\n got %v", ms(r), got)
		}
	}
}

func TestFastApply(t *testing.T) {
	for _, r := range rowsOf(load(t), "fast_apply") {
		j := r.Obj("body").Clone()
		got := fast.Apply(j, opt(r.Val("want")), tbl(r.Val("pc")), r.Str("model"))
		if !reflect.DeepEqual(got, opt(r.Val("ret"))) || ms(j) != ms(r.Val("out")) {
			t.Fatalf("%s\n got %v %s", ms(r), got, ms(j))
		}
	}
}

type provs struct{ names, fs map[string]bool }

func (p provs) Has(n string) bool        { return p.names[n] }
func (p provs) FastSuffix(n string) bool { return p.fs[n] }

func TestRouter(t *testing.T) {
	o := load(t).Obj("router")
	p := provs{map[string]bool{}, map[string]bool{}}
	for _, n := range strs(o.Val("providers")) {
		p.names[n] = true
	}
	for _, n := range strs(o.Val("fast_suffix")) {
		p.fs[n] = true
	}
	al := map[string]string{}
	for _, k := range o.Obj("aliases").Keys() {
		al[k] = o.Obj("aliases").Str(k)
	}
	for _, r := range rowsOf(o, "rows") {
		got := router.Resolve(r.Str("model"), al, p, r.Str("default"))
		want := r.Val("out")
		if want == nil {
			if got != nil {
				t.Errorf("%s: got %+v want nil", ms(r), got)
			}
			continue
		}
		w := want.([]any)
		we, _ := w[2].(string)
		if got == nil || got.Provider != w[0] || got.Model != w[1] || got.Effort != we || !reflect.DeepEqual(got.Fast, opt(w[3])) || got.Public != w[4] {
			t.Errorf("%s: got %+v", ms(r), got)
		}
	}
}

func TestRedactScan(t *testing.T) {
	g := load(t)
	for _, r := range rowsOf(g, "redact") {
		var lits []secrets.Literal
		for _, l := range r.Arr("lits") {
			a := l.([]any)
			lits = append(lits, secrets.Literal{Label: a[0].(string), Value: a[1].(string)})
		}
		out, hit := secrets.Redact(r.Str("text"), lits, r.Bool("pat"))
		if out != r.Str("out") || !reflect.DeepEqual(hit, strs(r.Val("hit"))) && !(len(hit) == 0 && len(r.Arr("hit")) == 0) {
			t.Errorf("%s\n got %q %v", ms(r), out, hit)
		}
	}
	for _, r := range rowsOf(g, "scan") {
		got := secrets.Scan(r.Str("text"))
		want := strs(r.Val("out"))
		if len(got) != len(want) || (len(got) > 0 && !reflect.DeepEqual(got, want)) {
			t.Errorf("%s: got %v", ms(r), got)
		}
	}
}

func TestResolveDescribe(t *testing.T) {
	t.Setenv("GOLD_ENV", "val-1234")
	g := load(t)
	for _, r := range rowsOf(g, "resolve") {
		v, err := secrets.Resolve(r.Str("ref"), r.Bool("required"))
		if we, _ := r.Val("err").(string); we != "" {
			// error text names the exception class in Python; compare the part before " (" for reference errors
			if err == nil || strings.SplitN(err.Error(), " (", 2)[0] != strings.SplitN(we, " (", 2)[0] {
				t.Errorf("%s: err %v", ms(r), err)
			}
			continue
		}
		wv, _ := r.Val("val").(string)
		if err != nil || v != wv {
			t.Errorf("%s: got %q %v", ms(r), v, err)
		}
	}
	for _, r := range rowsOf(g, "describe") {
		if got := secrets.Describe(r.Str("ref")); got != r.Str("out") {
			t.Errorf("%s: %q", ms(r), got)
		}
	}
	for _, r := range rowsOf(g, "is_ref") {
		if got := secrets.IsRef(r.Str("in")); got != r.Bool("out") {
			t.Errorf("%s: %v", ms(r), got)
		}
	}
}

func TestConfig(t *testing.T) {
	g := load(t)
	for _, r := range rowsOf(g, "config") {
		c, err := config.Parse(r.Str("toml"), "")
		if r.Bool("parse_error") {
			if err == nil {
				t.Errorf("expected parse error for %q", r.Str("toml"))
			}
			continue
		}
		if err != nil {
			t.Errorf("%q: %v", r.Str("toml"), err)
			continue
		}
		join := func(v any) string { return strings.Join(strs(v), "\n") }
		if strings.Join(c.Errors, "\n") != join(r.Val("errors")) {
			t.Errorf("%q\n errors got  %q\n errors want %q", r.Str("toml"), c.Errors, strs(r.Val("errors")))
		}
		if strings.Join(c.Warnings, "\n") != join(r.Val("warnings")) {
			t.Errorf("%q\n warnings got  %q\n warnings want %q", r.Str("toml"), c.Warnings, strs(r.Val("warnings")))
		}
		if strings.Join(c.ProviderNames, ",") != join2(r.Val("providers")) || strings.Join(c.AliasNames, ",") != join2(r.Val("aliases")) {
			t.Errorf("%q: order got %v %v want %v %v", r.Str("toml"), c.ProviderNames, c.AliasNames, r.Val("providers"), r.Val("aliases"))
		}
		if !reflect.DeepEqual(map[string]any(c.Server()), plain(r.Val("server"))) || !reflect.DeepEqual(map[string]any(c.Section("auth")), plain(r.Val("auth"))) {
			t.Errorf("%q: sections differ\n got %v\n want %v", r.Str("toml"), c.Server(), plain(r.Val("server")))
		}
	}
	for _, r := range rowsOf(g, "loopback") {
		if config.IsLoopback(r.Str("host")) != r.Bool("loop") || config.IsLocalHost(r.Str("host")) != r.Bool("local") {
			t.Errorf("%s: got %v %v", ms(r), config.IsLoopback(r.Str("host")), config.IsLocalHost(r.Str("host")))
		}
	}
}

func join2(v any) string { return strings.Join(strs(v), ",") }

var _ = fmt.Sprint
var _ = time.Now
