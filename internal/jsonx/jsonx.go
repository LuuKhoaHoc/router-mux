// Package jsonx is JSON with the properties a proxy needs and encoding/json's map[string]any lacks:
// objects keep their key order (tool schemas and prompt-cache prefixes depend on it), and numbers keep
// their original text (json.Number), so a request that is forwarded without changes is not rewritten.
//
// Value model after Parse: nil, bool, json.Number, string, []any, *Object.
// Marshal also accepts int, int64, float64 and map[string]any (keys sorted) so callers can build bodies naturally.
package jsonx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
)

// Object is a JSON object that remembers insertion order.
type Object struct {
	keys []string
	m    map[string]any
}

func NewObject() *Object { return &Object{m: map[string]any{}} }

// Obj builds an object from alternating key, value arguments: Obj("a", 1, "b", "x").
func Obj(kv ...any) *Object {
	o := NewObject()
	for i := 0; i+1 < len(kv); i += 2 {
		o.Set(kv[i].(string), kv[i+1])
	}
	return o
}

// Read accessors are nil-safe: a nil *Object behaves like an empty one, so chains like j.Obj("a").Str("b") never panic.
func (o *Object) Len() int {
	if o == nil {
		return 0
	}
	return len(o.keys)
}

func (o *Object) Keys() []string {
	if o == nil {
		return nil
	}
	return append([]string(nil), o.keys...)
}

func (o *Object) Has(k string) bool { _, ok := o.Get(k); return ok }

func (o *Object) Get(k string) (any, bool) {
	if o == nil {
		return nil, false
	}
	v, ok := o.m[k]
	return v, ok
}

// Val returns the value or nil when the key is absent (Python's dict.get).
func (o *Object) Val(k string) any { v, _ := o.Get(k); return v }

// Set adds or replaces a key. A new key goes last; an existing key keeps its position.
func (o *Object) Set(k string, v any) {
	if _, ok := o.m[k]; !ok {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

func (o *Object) Delete(k string) {
	if _, ok := o.m[k]; !ok {
		return
	}
	delete(o.m, k)
	for i, kk := range o.keys {
		if kk == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

// Str returns the string at k, or "" when absent or not a string.
func (o *Object) Str(k string) string { s, _ := o.Val(k).(string); return s }

// Obj returns the object at k, or nil.
func (o *Object) Obj(k string) *Object { v, _ := o.Val(k).(*Object); return v }

// Arr returns the array at k, or nil.
func (o *Object) Arr(k string) []any { v, _ := o.Val(k).([]any); return v }

// Bool returns the boolean at k (false when absent or not a bool).
func (o *Object) Bool(k string) bool { b, _ := o.Val(k).(bool); return b }

// Clone is a deep copy.
func (o *Object) Clone() *Object { return Clone(o).(*Object) }

// Clone deep-copies a value in the jsonx model.
func Clone(v any) any {
	switch x := v.(type) {
	case *Object:
		if x == nil {
			return (*Object)(nil)
		}
		c := NewObject()
		for _, k := range x.keys {
			c.Set(k, Clone(x.m[k]))
		}
		return c
	case []any:
		c := make([]any, len(x))
		for i, e := range x {
			c[i] = Clone(e)
		}
		return c
	default:
		return v
	}
}

// Parse decodes one JSON value; trailing non-space data is an error.
func Parse(b []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	v, err := decode(d)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errors.New("jsonx: trailing data after value")
	}
	return v, nil
}

// ParseObject is Parse that insists on an object.
func ParseObject(b []byte) (*Object, error) {
	v, err := Parse(b)
	if err != nil {
		return nil, err
	}
	o, ok := v.(*Object)
	if !ok {
		return nil, errors.New("jsonx: not a JSON object")
	}
	return o, nil
}

func decode(d *json.Decoder) (any, error) {
	t, err := d.Token()
	if err != nil {
		return nil, err
	}
	switch x := t.(type) {
	case json.Delim:
		switch x {
		case '{':
			o := NewObject()
			for d.More() {
				kt, err := d.Token()
				if err != nil {
					return nil, err
				}
				k, ok := kt.(string)
				if !ok {
					return nil, fmt.Errorf("jsonx: bad object key %v", kt)
				}
				v, err := decode(d)
				if err != nil {
					return nil, err
				}
				o.Set(k, v)
			}
			if _, err := d.Token(); err != nil {
				return nil, err
			}
			return o, nil
		case '[':
			a := []any{}
			for d.More() {
				v, err := decode(d)
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			if _, err := d.Token(); err != nil {
				return nil, err
			}
			return a, nil
		}
		return nil, fmt.Errorf("jsonx: unexpected %v", x)
	default:
		return t, nil // nil, bool, json.Number, string
	}
}

// Marshal encodes compactly, without HTML escaping, keeping object key order.
func Marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := write(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// MustMarshal is Marshal for values built in code; it panics on an unsupported type.
func MustMarshal(v any) []byte {
	b, err := Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func str(b *bytes.Buffer, s string) error {
	enc := json.NewEncoder(b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return err
	}
	b.Truncate(b.Len() - 1) // Encode appends a newline
	return nil
}

func write(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case json.Number:
		if x == "" {
			x = "0"
		}
		b.WriteString(string(x))
	case string:
		return str(b, x)
	case int:
		b.WriteString(strconv.Itoa(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case float64:
		if a := math.Abs(x); a != 0 && (a < 1e-4 || a >= 1e16) {
			b.WriteString(strconv.FormatFloat(x, 'g', -1, 64))
		} else {
			b.WriteString(strconv.FormatFloat(x, 'f', -1, 64))
		}
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := write(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []string:
		a := make([]any, len(x))
		for i, e := range x {
			a[i] = e
		}
		return write(b, a)
	case *Object:
		if x == nil {
			b.WriteString("null")
			return nil
		}
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := str(b, k); err != nil {
				return err
			}
			b.WriteByte(':')
			if err := write(b, x.m[k]); err != nil {
				return err
			}
		}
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
		return write(b, o)
	default:
		return fmt.Errorf("jsonx: cannot encode %T", v)
	}
	return nil
}

// Num returns the numeric value of a json.Number / int / float64.
func Num(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// Int returns an integer value (json.Number "5", int, or a whole float).
func Int(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return int(i), true
		}
		f, err := x.Float64()
		if err == nil && f == float64(int(f)) {
			return int(f), true
		}
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if x == float64(int(x)) {
			return int(x), true
		}
	}
	return 0, false
}

// MarshalPy encodes like Python's json.dumps defaults: ", " and ": " separators, non-ASCII escaped as \\uXXXX.
func MarshalPy(v any) ([]byte, error) {
	var b bytes.Buffer
	if err := writePy(&b, v); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// MustMarshalPy is MarshalPy for values built in code.
func MustMarshalPy(v any) []byte {
	b, err := MarshalPy(v)
	if err != nil {
		panic(err)
	}
	return b
}

func strPy(b *bytes.Buffer, s string) {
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
		case r < 0x20 || (r >= 0x7f && r <= 0xffff):
			fmt.Fprintf(b, `\u%04x`, r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(b, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
}

func writePy(b *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case string:
		strPy(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteString(", ")
			}
			if err := writePy(b, e); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case []string:
		a := make([]any, len(x))
		for i, e := range x {
			a[i] = e
		}
		return writePy(b, a)
	case *Object:
		if x == nil {
			b.WriteString("null")
			return nil
		}
		b.WriteByte('{')
		for i, k := range x.keys {
			if i > 0 {
				b.WriteString(", ")
			}
			strPy(b, k)
			b.WriteString(": ")
			if err := writePy(b, x.m[k]); err != nil {
				return err
			}
		}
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
		return writePy(b, o)
	default:
		return write(b, v)
	}
	return nil
}
