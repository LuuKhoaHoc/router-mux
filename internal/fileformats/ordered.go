package fileformats

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"

	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

// LoadOrdered parses a config file by extension into jsonx values (objects keep file order, like Python dicts).
func LoadOrdered(path string) (any, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := string(b)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".jsonc":
		return jsonx.Parse([]byte(StripJSONC(text)))
	case ".toml":
		return loadTOMLOrdered(b)
	case ".yaml", ".yml":
		var n yaml.Node
		if err := yaml.Unmarshal(b, &n); err != nil {
			return nil, err
		}
		if n.Kind == 0 {
			return nil, nil
		}
		return fromYAML(&n), nil
	}
	return nil, fmt.Errorf("unsupported config format: %s", filepath.Base(path))
}

func fromYAML(n *yaml.Node) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return fromYAML(n.Content[0])
	case yaml.MappingNode:
		o := jsonx.NewObject()
		for i := 0; i+1 < len(n.Content); i += 2 {
			o.Set(n.Content[i].Value, fromYAML(n.Content[i+1]))
		}
		return o
	case yaml.SequenceNode:
		a := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			a = append(a, fromYAML(c))
		}
		return a
	case yaml.AliasNode:
		return fromYAML(n.Alias)
	}
	var v any
	if err := n.Decode(&v); err != nil {
		return n.Value
	}
	switch x := v.(type) {
	case int:
		return json.Number(fmt.Sprint(x))
	case int64:
		return json.Number(fmt.Sprint(x))
	case uint64:
		return json.Number(fmt.Sprint(x))
	case float64:
		return json.Number(fmt.Sprint(x))
	}
	return v
}

func loadTOMLOrdered(b []byte) (any, error) {
	var m map[string]any
	md, err := toml.Decode(string(b), &m)
	if err != nil {
		return nil, err
	}
	order := map[string]int{}
	for i, k := range md.Keys() { // md.Keys() lists every key in file order
		order[strings.Join(k, "\x00")] = i
	}
	return orderTOML(m, nil, order), nil
}

func orderTOML(v any, path []string, order map[string]int) any {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		pos := func(k string) int {
			if i, ok := order[strings.Join(append(append([]string{}, path...), k), "\x00")]; ok {
				return i
			}
			return 1 << 30
		}
		sort.SliceStable(keys, func(i, j int) bool {
			pi, pj := pos(keys[i]), pos(keys[j])
			if pi != pj {
				return pi < pj
			}
			return keys[i] < keys[j]
		})
		o := jsonx.NewObject()
		for _, k := range keys {
			o.Set(k, orderTOML(x[k], append(append([]string{}, path...), k), order))
		}
		return o
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = orderTOML(e, path, order)
		}
		return out
	case []map[string]any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = orderTOML(e, path, order)
		}
		return out
	case int64:
		return json.Number(fmt.Sprint(x))
	case float64:
		return json.Number(fmt.Sprint(x))
	}
	return v
}
