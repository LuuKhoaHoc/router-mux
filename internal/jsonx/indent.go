package jsonx

import (
	"bytes"
	"fmt"
	"sort"
	"strings"
)

// MarshalIndentPy encodes like Python's json.dumps(v, indent=indent, ensure_ascii=ascii): "," item separator, ": " key
// separator, empty containers as {} and [], keys in insertion order.
func MarshalIndentPy(v any, indent int, ascii bool) ([]byte, error) {
	var b bytes.Buffer
	if err := writeIndent(&b, v, indent, 0, ascii); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func strLoose(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\b':
			b.WriteString(`\b`)
		case r == '\f':
			b.WriteString(`\f`)
		case r < 0x20:
			fmt.Fprintf(b, `\u%04x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

func writeIndent(b *bytes.Buffer, v any, indent, level int, ascii bool) error {
	pad := func(l int) { b.WriteString("\n" + strings.Repeat(" ", indent*l)) }
	s := func(x string) {
		if ascii {
			strPy(b, x)
		} else {
			strLoose(b, x)
		}
	}
	switch x := v.(type) {
	case string:
		s(x)
	case []string:
		a := make([]any, len(x))
		for i, e := range x {
			a[i] = e
		}
		return writeIndent(b, a, indent, level, ascii)
	case []any:
		if len(x) == 0 {
			b.WriteString("[]")
			return nil
		}
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			pad(level + 1)
			if err := writeIndent(b, e, indent, level+1, ascii); err != nil {
				return err
			}
		}
		pad(level)
		b.WriteByte(']')
	case *Object:
		if x == nil {
			b.WriteString("null")
			return nil
		}
		if len(x.keys) == 0 {
			b.WriteString("{}")
			return nil
		}
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			pad(level + 1)
			s(k)
			b.WriteString(": ")
			if err := writeIndent(b, x.m[k], indent, level+1, ascii); err != nil {
				return err
			}
		}
		pad(level)
		b.WriteByte('}')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		o := NewObject()
		for _, k := range keys {
			o.Set(k, x[k])
		}
		return writeIndent(b, o, indent, level, ascii)
	default:
		return write(b, v)
	}
	return nil
}

// QuotePy is json.dumps(s, ensure_ascii=ascii) for one string.
func QuotePy(s string, ascii bool) string {
	var b bytes.Buffer
	if ascii {
		strPy(&b, s)
	} else {
		strLoose(&b, s)
	}
	return b.String()
}
