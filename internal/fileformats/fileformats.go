package fileformats

import (
	"encoding/json"
	"fmt"
	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
	"os"
	"path/filepath"
	"strings"
)

// StripJSONC removes comments and trailing commas outside JSON strings.
func StripJSONC(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		c := text[i]
		if c == '"' {
			j := i + 1
			for j < len(text) && text[j] != '"' {
				if text[j] == '\\' {
					j += 2
				} else {
					j++
				}
			}
			if j < len(text) {
				j++
			}
			b.WriteString(text[i:j])
			i = j
			continue
		}
		if strings.HasPrefix(text[i:], "//") {
			for i < len(text) && text[i] != '\n' {
				i++
			}
			continue
		}
		if strings.HasPrefix(text[i:], "/*") {
			j := strings.Index(text[i+2:], "*/")
			if j < 0 {
				break
			}
			i += j + 4
			continue
		}
		b.WriteByte(c)
		i++
	}
	s := b.String()
	b.Reset()
	for i := 0; i < len(s); {
		if s[i] == '"' {
			j := i + 1
			for j < len(s) && s[j] != '"' {
				if s[j] == '\\' {
					j += 2
				} else {
					j++
				}
			}
			if j < len(s) {
				j++
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		if s[i] == ',' {
			j := i + 1
			for j < len(s) && strings.ContainsRune(" \t\r\n", rune(s[j])) {
				j++
			}
			if j < len(s) && (s[j] == '}' || s[j] == ']') {
				i++
				continue
			}
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}
func LoadsJSONC(text string) (any, error) {
	var v any
	d := json.NewDecoder(strings.NewReader(StripJSONC(text)))
	d.UseNumber()
	e := d.Decode(&v)
	return v, e
}
func LoadYAML(text string) (any, error) {
	var v any
	e := yaml.Unmarshal([]byte(text), &v)
	return v, e
}
func LoadAny(path string) (any, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	s := string(b)
	switch strings.ToLower(filepath.Ext(path)) {
	case ".json", ".jsonc":
		return LoadsJSONC(s)
	case ".toml":
		var v map[string]any
		_, e = toml.Decode(s, &v)
		return v, e
	case ".yaml", ".yml":
		return LoadYAML(s)
	default:
		return nil, fmt.Errorf("unsupported config format: %s", filepath.Base(path))
	}
}

// Dig follows dotted object keys and numeric sequence indexes.
func Dig(v any, dotted string) (any, error) {
	for _, p := range strings.Split(dotted, ".") {
		switch x := v.(type) {
		case map[string]any:
			y, ok := x[p]
			if !ok {
				return nil, fmt.Errorf("missing key %s", p)
			}
			v = y
		case []any:
			var i int
			if _, e := fmt.Sscan(p, &i); e != nil || i < 0 || i >= len(x) {
				return nil, fmt.Errorf("invalid index %s", p)
			}
			v = x[i]
		default:
			return nil, fmt.Errorf("cannot dig %s", p)
		}
	}
	return v, nil
}
