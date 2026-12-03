package jsonedit

import (
	"fmt"
	"regexp"
	"strings"
)

const Begin = "// >>> router-mux (managed by `router-mux link`; remove with `router-mux unlink`)"
const End = "// <<< router-mux"

var blockRE = regexp.MustCompile(`(?s)[ \t]*// >>> router-mux.*?\n.*?[ \t]*// <<< router-mux[ \t]*\n?`)

type JsoncError struct{ Message string }

func (e JsoncError) Error() string   { return e.Message }
func RemoveBlock(text string) string { return blockRE.ReplaceAllString(text, "") }
func HasBlock(text string) bool      { return strings.Contains(text, "// >>> router-mux") }
func skip(s string, i int) int {
	for i < len(s) {
		switch {
		case strings.ContainsRune(" \t\r\n", rune(s[i])):
			i++
		case strings.HasPrefix(s[i:], "//"):
			for i < len(s) && s[i] != '\n' {
				i++
			}
		case strings.HasPrefix(s[i:], "/*"):
			j := strings.Index(s[i+2:], "*/")
			if j < 0 {
				return len(s)
			}
			i += j + 4
		default:
			return i
		}
	}
	return i
}
func stringEnd(s string, i int) int {
	j := i + 1
	for j < len(s) && s[j] != '"' {
		if s[j] == '\\' {
			j += 2
		} else {
			j++
		}
	}
	return j
}
func valueEnd(s string, i int) (int, error) {
	if i >= len(s) {
		return i, nil
	}
	c := s[i]
	if c == '"' {
		return stringEnd(s, i) + 1, nil
	}
	if c == '{' || c == '[' {
		depth, j := 0, i
		for j < len(s) {
			if s[j] == '"' {
				j = stringEnd(s, j)
			} else if strings.HasPrefix(s[j:], "//") || strings.HasPrefix(s[j:], "/*") {
				j = skip(s, j) - 1
			} else if s[j] == '{' || s[j] == '[' {
				depth++
			} else if s[j] == '}' || s[j] == ']' {
				depth--
				if depth == 0 {
					return j + 1, nil
				}
			}
			j++
		}
		return 0, JsoncError{"unbalanced brackets"}
	}
	j := i
	for j < len(s) && !strings.ContainsRune(",}] \t\r\n/", rune(s[j])) {
		j++
	}
	return j, nil
}

// findMember walks the members of the object whose `{` is at o and returns the value start of the first member named want.
// It stops at the match, so text after it is never inspected (like the Python generator).
func findMember(s string, o int, want string) (int, bool, error) {
	i := skip(s, o+1)
	for i < len(s) && s[i] != '}' {
		if s[i] != '"' {
			return 0, false, JsoncError{"expected a key"}
		}
		ke := stringEnd(s, i)
		key := s[i+1 : min(ke, len(s))]
		i = skip(s, ke+1)
		if i >= len(s) || s[i] != ':' {
			return 0, false, JsoncError{"expected ':'"}
		}
		vs := skip(s, i+1)
		if key == want {
			return vs, true, nil
		}
		ve, e := valueEnd(s, vs)
		if e != nil {
			return 0, false, e
		}
		i = skip(s, ve)
		if i < len(s) && s[i] == ',' {
			i = skip(s, i+1)
		}
	}
	return 0, false, nil
}
func indent(s string, pos int) string {
	i := strings.LastIndex(s[:pos], "\n") + 1
	j := i
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	return s[i:j]
}
func InsertMember(text string, path []string, key, valueJSON string) (string, error) {
	text = RemoveBlock(text)
	root := skip(text, 0)
	if root >= len(text) {
		text = "{\n}\n"
		root = 0
	}
	if text[root] != '{' {
		return "", JsoncError{"the file does not contain a JSON object"}
	}
	o := root
	missing := append([]string(nil), path...)
	for len(missing) > 0 {
		found, ok, e := findMember(text, o, missing[0])
		if e != nil {
			return "", e
		}
		if !ok {
			break
		}
		if text[found] != '{' {
			return "", JsoncError{fmt.Sprintf("`%s` exists but is not an object", missing[0])}
		}
		o = found
		missing = missing[1:]
	}
	member := `"` + key + `": ` + valueJSON
	for i := len(missing) - 1; i >= 0; i-- {
		member = `"` + missing[i] + "\": {\n" + member + "\n}"
	}
	base := indent(text, o) + "  "
	lines := strings.Split(member, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = base + l
		}
	}
	member = strings.Join(lines, "\n")
	n := skip(text, o+1)
	nonempty := n < len(text) && text[n] != '}'
	tail := ""
	if text[o+1:o+2] != "\n" && text[o+1:o+2] != "\r" {
		tail = "\n"
	}
	block := "\n" + base + Begin + "\n" + member
	if nonempty {
		block += ","
	}
	block += "\n" + base + End + tail
	return text[:o+1] + block + text[o+1:], nil
}
