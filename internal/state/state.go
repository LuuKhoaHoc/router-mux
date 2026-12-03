// Package state holds the runtime switches (fast, effort) that the CLI flips and the server reads on every request,
// so no restart is needed.
//
// state.json: {"fast": {"default": bool|null, "clients": {}, "providers": {}}, "effort": {"default": str|null, ...}}
// A missing key means "auto": follow the client. Only an explicit true/false (or level) overrides.
package state

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/paths"
)

// LegacyFast is the per-client switch file written by the Codex Fast plugin: {"codex_desktop": false}.
const LegacyFast = "fast.json"

// Data is the whole state. Treat a value returned by Load as read-only.
type Data map[string]map[string]any

var (
	mu    sync.Mutex
	cache struct {
		path    string
		mtime   [2]int64
		data    Data
		checked time.Time
		set     bool
	}
)

func empty() Data {
	return Data{
		"fast":   {"default": nil, "clients": map[string]any{}, "providers": map[string]any{}},
		"effort": {"default": nil, "clients": map[string]any{}, "providers": map[string]any{}, "models": map[string]any{}},
	}
}

func mtime(p string) int64 {
	st, err := os.Stat(p)
	if err != nil {
		return -1
	}
	return st.ModTime().UnixNano()
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if sub, ok := v.(map[string]any); ok {
			out[k] = cloneMap(sub)
		} else {
			out[k] = v
		}
	}
	return out
}

func clone(d Data) Data {
	out := Data{}
	for k, v := range d {
		out[k] = cloneMap(v)
	}
	return out
}

// Load is the current state, re-read when the file changed (checked at most every maxAge).
func Load(path string, maxAge time.Duration) Data {
	p := path
	if p == "" {
		p = paths.StateFile()
	}
	mu.Lock()
	defer mu.Unlock()
	now := time.Now()
	if cache.set && cache.path == p && now.Sub(cache.checked) < maxAge {
		return cache.data
	}
	cache.checked = now
	legacy := filepath.Join(filepath.Dir(p), LegacyFast)
	mt := [2]int64{mtime(p), mtime(legacy)}
	if !cache.set || cache.path != p || cache.mtime != mt {
		data := empty()
		if mt[1] != -1 { // plugin switches first; state.json (the CLI) wins per key
			if b, err := os.ReadFile(legacy); err == nil {
				var flat map[string]any
				if json.Unmarshal(b, &flat) == nil {
					for k, v := range flat {
						if bv, ok := v.(bool); ok {
							data["fast"]["clients"].(map[string]any)[k] = bv
						}
					}
				}
			}
		}
		if mt[0] != -1 {
			if b, err := os.ReadFile(p); err == nil {
				var disk map[string]any
				if json.Unmarshal(b, &disk) == nil {
					for sec := range data {
						ds, ok := disk[sec].(map[string]any)
						if !ok {
							continue
						}
						for a, b := range ds {
							if a != "clients" {
								data[sec][a] = b
							}
						}
						if cl, ok := ds["clients"].(map[string]any); ok {
							for a, b := range cl {
								data[sec]["clients"].(map[string]any)[a] = b
							}
						}
					}
				}
			}
		}
		cache.path, cache.mtime, cache.data, cache.set = p, mt, data, true
	}
	return cache.data
}

// Save writes the state atomically and forces the next Load to re-read.
func Save(d Data, path string) error {
	p := path
	if p == "" {
		p = paths.StateFile()
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(d); err != nil { // map keys are sorted, like sort_keys=True
		return err
	}
	b := bytes.TrimRight(buf.Bytes(), "\n")
	tmp := p[:len(p)-len(filepath.Ext(p))] + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		return err
	}
	mu.Lock()
	cache.set = false
	mu.Unlock()
	return nil
}

// Update sets (value != nil) or clears (nil) one entry; scopes "default" and "force" ignore key.
func Update(section, scope, key string, value any, path string) (Data, error) {
	data := clone(Load(path, 0))
	if data[section] == nil {
		data[section] = map[string]any{}
	}
	if scope == "default" || scope == "force" {
		data[section][scope] = value
	} else {
		table, ok := data[section][scope].(map[string]any)
		if !ok {
			table = map[string]any{}
			data[section][scope] = table
		}
		if value == nil {
			delete(table, key)
		} else {
			table[key] = value
		}
	}
	return data, Save(data, path)
}

// Table is data[section][scope] as a map (nil when absent).
func (d Data) Table(section, scope string) map[string]any {
	m, _ := d[section][scope].(map[string]any)
	return m
}
