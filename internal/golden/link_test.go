package golden

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LuuKhoaHoc/router-mux/internal/difflib"
	"github.com/LuuKhoaHoc/router-mux/internal/discover"
	"github.com/LuuKhoaHoc/router-mux/internal/fileformats"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonedit"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/link"
)

func loadLink(t *testing.T) *jsonx.Object {
	t.Helper()
	b, err := os.ReadFile("link.json")
	if err != nil {
		t.Fatal(err)
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func TestDifflib(t *testing.T) {
	rows := rowsOf(loadLink(t), "difflib")
	if len(rows) < 40 {
		t.Fatalf("only %d vectors", len(rows))
	}
	for i, r := range rows {
		n := r.Str("name")
		got := difflib.Unified(difflib.SplitLines(r.Str("a")), difflib.SplitLines(r.Str("b")), "a/"+n, "b/"+n)
		if got != r.Str("out") {
			t.Errorf("case %d (%s): diff differs\n got  %q\n want %q", i, n, got, r.Str("out"))
		}
	}
}

func TestStripJSONC(t *testing.T) {
	for _, r := range rowsOf(loadLink(t), "strip_jsonc") {
		if got := fileformats.StripJSONC(r.Str("in")); got != r.Str("out") {
			t.Errorf("%q: got %q want %q", r.Str("in"), got, r.Str("out"))
		}
	}
}

func TestInsertMember(t *testing.T) {
	rows := rowsOf(loadLink(t), "insert_member")
	for _, r := range rows {
		got, err := jsonedit.InsertMember(r.Str("in"), strs(r.Val("path")), r.Str("key"), r.Str("val"))
		switch {
		case r.Has("error"):
			if err == nil || err.Error() != r.Str("error") {
				t.Errorf("%q: error got %v want %q", r.Str("in"), err, r.Str("error"))
			}
		case err != nil || got != r.Str("text"):
			t.Errorf("%q: got %q (%v) want %q", r.Str("in"), got, err, r.Str("text"))
		}
		if got := jsonedit.RemoveBlock(r.Str("in")); got != r.Str("removed") {
			t.Errorf("remove_block %q: got %q want %q", r.Str("in"), got, r.Str("removed"))
		}
		if jsonedit.HasBlock(r.Str("in")) != r.Bool("has") {
			t.Errorf("has_block %q", r.Str("in"))
		}
	}
}

func dumpHome(t *testing.T, home string) map[string]string {
	d := map[string]string{}
	_ = filepath.Walk(home, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(home, p)
			d[rel] = string(b)
		}
		return nil
	})
	return d
}

func TestLink(t *testing.T) {
	rows := rowsOf(loadLink(t), "link")
	if len(rows) < 70 {
		t.Fatalf("only %d scenarios", len(rows))
	}
	for i, r := range rows {
		sc := r.Obj("scenario")
		tmp := t.TempDir()
		home, xdg := filepath.Join(tmp, "home"), filepath.Join(tmp, "xdg")
		t.Setenv("XDG_CONFIG_HOME", xdg)
		_ = os.MkdirAll(home, 0o755)
		files := sc.Obj("files")
		for _, rel := range files.Keys() {
			if c, ok := files.Val(rel).(string); ok {
				p := filepath.Join(home, rel)
				_ = os.MkdirAll(filepath.Dir(p), 0o755)
				if err := os.WriteFile(p, []byte(c), 0o644); err != nil {
					t.Fatal(err)
				}
			}
		}
		harness := sc.Str("harness")
		label := func(k string) string { return harness + "#" + itoa(i) + "/" + k }
		fix := func(s string) string { return strings.ReplaceAll(s, home, "<HOME>") }
		for _, st := range r.Arr("steps") {
			s := st.(*jsonx.Object)
			kind := s.Str("kind")
			var plan link.Plan
			var err error
			if kind == "unlink" {
				plan, err = link.PlanUnlink(harness, home)
			} else {
				plan, err = link.PlanLink(harness, home, sc.Str("base"), "tok-é-123", sc.Bool("env"), strs(sc.Val("models")), true)
			}
			if s.Has("error") {
				if err == nil || fix(err.Error()) != s.Str("error") {
					t.Errorf("%s: error got %v want %q", label(kind), err, s.Str("error"))
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: unexpected error %v", label(kind), err)
				continue
			}
			rel, _ := filepath.Rel(home, plan.Path)
			chk := func(name, got, want string) {
				if got != want {
					t.Errorf("%s %s:\n got  %q\n want %q", label(kind), name, got, want)
				}
			}
			chk("path", rel, s.Str("path"))
			chk("old", fix(plan.Old), s.Str("old"))
			chk("new", fix(plan.New), s.Str("new"))
			chk("diff", fix(plan.Diff()), s.Str("diff"))
			chk("notes", strings.Join(plan.Notes, "|"), strings.Join(strs(s.Val("notes")), "|"))
			if plan.Created != s.Bool("created") || plan.Changed() != s.Bool("changed") {
				t.Errorf("%s created/changed got %v/%v", label(kind), plan.Created, plan.Changed())
			}
			reg := "null"
			if plan.Registry != nil {
				reg = string(jsonx.MustMarshal(plan.Registry))
			}
			if want := string(jsonx.MustMarshal(s.Val("registry"))); reg != want {
				t.Errorf("%s registry got %s want %s", label(kind), reg, want)
			}
			bak, err := link.Apply(plan, kind != "unlink")
			if err != nil {
				t.Errorf("%s apply: %v", label(kind), err)
				continue
			}
			if (bak != "") != s.Bool("backup") {
				t.Errorf("%s backup got %q", label(kind), bak)
			}
			want := s.Obj("files")
			got := dumpHome(t, home)
			for k, v := range got {
				if strings.HasSuffix(k, ".tmp") {
					t.Errorf("%s leftover %s", label(kind), k)
				}
				_ = v
			}
			for _, k := range want.Keys() {
				if g, ok := got[k]; !ok || fix(g) != want.Str(k) {
					t.Errorf("%s file %s:\n got  %q (exists=%v)\n want %q", label(kind), k, fix(g), ok, want.Str(k))
				}
			}
			for k := range got {
				if !want.Has(k) {
					t.Errorf("%s unexpected file %s", label(kind), k)
				}
			}
			lk := ""
			if b, err := os.ReadFile(filepath.Join(xdg, "router-mux", "links.json")); err == nil {
				lk = fix(string(b))
			}
			wl, _ := s.Val("links").(string)
			chk("links.json", lk, wl)
		}
		if home == "" {
			t.Fatal()
		}
	}
}

func TestDiscover(t *testing.T) {
	rows := rowsOf(loadLink(t), "discover")
	for i, r := range rows {
		sc := r.Obj("scenario")
		home := t.TempDir()
		files := sc.Obj("files")
		for _, rel := range files.Keys() {
			p := filepath.Join(home, rel)
			_ = os.MkdirAll(filepath.Dir(p), 0o755)
			_ = os.WriteFile(p, []byte(files.Str(rel)), 0o644)
		}
		env := sc.Obj("env")
		var sources []string
		if sc.Val("sources") != nil {
			sources = strs(sc.Val("sources"))
		}
		cands, skipped, _ := discover.Discover(discover.Options{Home: home, Env: func(k string) string { return env.Str(k) }, MuxPort: int(mustInt(sc.Val("port"))), Sources: sources, Existing: strs(sc.Val("existing"))})
		fix := func(s string) string { return strings.ReplaceAll(s, home, "<HOME>") }
		cd := func(c discover.Candidate) string {
			notes := c.Notes
			if notes == nil {
				notes = []string{}
			}
			models := c.Models
			if models == nil {
				models = []string{}
			}
			return string(jsonx.MustMarshal(jsonx.Obj("name", c.Name, "kind", c.Kind, "base_url", c.BaseURL, "api_key", fix(c.APIKey), "source", c.Source, "models", models, "notes", notes, "experimental", c.Experimental)))
		}
		want := r.Arr("candidates")
		if len(cands) != len(want) {
			t.Errorf("scenario %d: %d candidates, want %d", i, len(cands), len(want))
			continue
		}
		for j, c := range cands {
			if got, w := cd(c), ms(want[j]); got != w {
				t.Errorf("scenario %d cand %d:\n got  %s\n want %s", i, j, got, w)
			}
			if got, w := fix(discover.Render(c)), r.Arr("render")[j].(string); got != w {
				t.Errorf("scenario %d render %d:\n got  %q\n want %q", i, j, got, w)
			}
		}
		ws := r.Arr("skipped")
		if len(skipped) != len(ws) {
			t.Errorf("scenario %d: %d skipped, want %d", i, len(skipped), len(ws))
			continue
		}
		for j, s := range skipped {
			if got, w := cd(s.C), ms(ws[j].(*jsonx.Object).Val("c")); got != w || s.Reason != ws[j].(*jsonx.Object).Str("why") {
				t.Errorf("scenario %d skipped %d: got %s", i, j, got)
			}
		}
	}
}

func TestDiscoverHelpers(t *testing.T) {
	g := loadLink(t)
	for _, r := range rowsOf(g, "slug") {
		if got := discover.Slug(r.Str("in")); got != r.Str("out") {
			t.Errorf("slug %q: got %q want %q", r.Str("in"), got, r.Str("out"))
		}
	}
	for _, r := range rowsOf(g, "norm_url") {
		if got := discover.NormURL(r.Str("in")); got != r.Str("out") {
			t.Errorf("norm_url %q: got %q want %q", r.Str("in"), got, r.Str("out"))
		}
	}
	for _, r := range rowsOf(g, "is_mux") {
		if got := discover.IsMux(r.Str("url"), int(mustInt(r.Val("port")))); got != r.Bool("out") {
			t.Errorf("is_mux %q: got %v", r.Str("url"), got)
		}
	}
}
