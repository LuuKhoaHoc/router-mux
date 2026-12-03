// Package chatbridge translates OpenAI chat completions to and from Responses.
package chatbridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

const EmptyReply = "Done."

var gemini = map[int]string{1: "string", 2: "number", 3: "integer", 4: "boolean", 5: "array", 6: "object"}

// FixToolSchemas normalizes Gemini schema type enums in-place and returns the fix count.
func FixToolSchemas(j *jsonx.Object) int {
	n := 0
	var walk func(any)
	walk = func(v any) {
		switch x := v.(type) {
		case *jsonx.Object:
			if t, ok := x.Get("type"); ok {
				if i, ok := jsonx.Int(t); ok {
					if s, yes := gemini[i]; yes {
						x.Set("type", s)
						n++
					}
				} else if s, ok := t.(string); ok && s != strings.ToLower(s) {
					x.Set("type", strings.ToLower(s))
					n++
				}
			}
			for _, k := range x.Keys() {
				walk(x.Val(k))
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	if j != nil {
		walk(j.Val("tools"))
	}
	return n
}
func text(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	a, _ := v.([]any)
	var out []string
	for _, p := range a {
		if o, ok := p.(*jsonx.Object); ok {
			s, _ := o.Get("text")
			if s == nil {
				s = ""
			}
			if z, ok := s.(string); ok {
				out = append(out, z)
			}
		}
	}
	return strings.Join(out, "\n")
}
func parts(v any, assistant bool) []any {
	typ := "input_text"
	if assistant {
		typ = "output_text"
	}
	if s, ok := v.(string); ok {
		return []any{jsonx.Obj("type", typ, "text", s)}
	}
	a, _ := v.([]any)
	out := []any{}
	for _, p := range a {
		o, ok := p.(*jsonx.Object)
		if !ok {
			continue
		}
		t := o.Str("type")
		if t == "text" || t == "input_text" || t == "output_text" {
			val := o.Val("text")
			if val == nil {
				val = ""
			}
			out = append(out, jsonx.Obj("type", typ, "text", val))
		} else if t == "image_url" && !assistant {
			u := o.Val("image_url")
			if z, ok := u.(*jsonx.Object); ok {
				u = z.Val("url")
			}
			out = append(out, jsonx.Obj("type", "input_image", "image_url", u))
		}
	}
	return out
}

// ToResponses converts a chat request; upstream requests always stream.
func ToResponses(j *jsonx.Object, defaultEffort string) *jsonx.Object {
	ins := []string{}
	items := []any{}
	for _, v := range j.Arr("messages") {
		m, _ := v.(*jsonx.Object)
		if m == nil {
			continue
		}
		role := m.Str("role")
		c := m.Val("content")
		switch role {
		case "system", "developer":
			ins = append(ins, text(c))
		case "user":
			items = append(items, jsonx.Obj("type", "message", "role", "user", "content", parts(c, false)))
		case "assistant":
			if c != nil && c != false && c != "" {
				items = append(items, jsonx.Obj("type", "message", "role", "assistant", "content", parts(c, true)))
			}
			for _, v := range m.Arr("tool_calls") {
				tc, _ := v.(*jsonx.Object)
				f := tc.Obj("function")
				a := f.Val("arguments")
				if a == nil || a == "" || a == false {
					a = "{}"
				}
				items = append(items, jsonx.Obj("type", "function_call", "call_id", tc.Val("id"), "name", f.Val("name"), "arguments", a))
			}
		case "tool":
			items = append(items, jsonx.Obj("type", "function_call_output", "call_id", m.Val("tool_call_id"), "output", text(c)))
		}
	}
	r := jsonx.Obj("model", j.Val("model"), "input", items, "stream", true, "store", false)
	if len(ins) > 0 {
		r.Set("instructions", strings.Join(ins, "\n\n"))
	}
	ts := []any{}
	for _, v := range j.Arr("tools") {
		t, _ := v.(*jsonx.Object)
		if t == nil || t.Str("type") != "function" {
			continue
		}
		f := t.Obj("function")
		p := f.Val("parameters")
		if p == nil || p == false {
			p = jsonx.Obj("type", "object", "properties", jsonx.NewObject())
		}
		d := f.Val("description")
		if d == nil {
			d = ""
		}
		ts = append(ts, jsonx.Obj("type", "function", "name", f.Val("name"), "description", d, "parameters", p))
	}
	if len(ts) > 0 {
		r.Set("tools", ts)
		tc := j.Val("tool_choice")
		if o, ok := tc.(*jsonx.Object); ok && o.Obj("function") != nil {
			r.Set("tool_choice", jsonx.Obj("type", "function", "name", o.Obj("function").Val("name")))
		} else if tc != nil && tc != false && tc != "" {
			r.Set("tool_choice", tc)
		}
		if j.Has("parallel_tool_calls") {
			r.Set("parallel_tool_calls", j.Val("parallel_tool_calls"))
		}
	}
	eff := j.Val("reasoning_effort")
	if eff == nil || eff == "" || eff == false {
		eff = defaultEffort
	}
	reason := jsonx.Obj("summary", "auto")
	if eff != nil && eff != "" {
		reason.Set("effort", eff)
	}
	r.Set("reasoning", reason)
	if v := j.Val("service_tier"); v != nil && v != "" {
		r.Set("service_tier", v)
	}
	cap := j.Val("max_completion_tokens")
	if cap == nil || cap == false || cap == 0 {
		cap = j.Val("max_tokens")
	}
	if cap != nil && cap != false && cap != 0 {
		r.Set("max_output_tokens", cap)
	}
	return r
}
func usage(resp *jsonx.Object) *jsonx.Object {
	u := resp.Obj("usage")
	if u == nil {
		u = jsonx.NewObject()
	}
	in := u.Val("input_tokens")
	if in == nil {
		in = 0
	}
	out := u.Val("output_tokens")
	if out == nil {
		out = 0
	}
	total := u.Val("total_tokens")
	if total == nil {
		a, _ := jsonx.Int(in)
		b, _ := jsonx.Int(out)
		total = a + b
	}
	return jsonx.Obj("prompt_tokens", in, "completion_tokens", out, "total_tokens", total)
}

// ToChat converts a completed Responses object. ID/time are inherently generated per call.
func ToChat(resp *jsonx.Object, model string) *jsonx.Object {
	txt, thought := "", ""
	calls := []any{}
	for _, v := range resp.Arr("output") {
		o, _ := v.(*jsonx.Object)
		if o == nil {
			continue
		}
		switch o.Str("type") {
		case "reasoning":
			ss := []string{}
			for _, x := range o.Arr("summary") {
				if q, ok := x.(*jsonx.Object); ok {
					if s, ok := q.Val("text").(string); ok {
						ss = append(ss, s)
					}
				}
			}
			thought += strings.Join(ss, "\n\n")
		case "message":
			for _, x := range o.Arr("content") {
				if q, ok := x.(*jsonx.Object); ok {
					if s, ok := q.Val("text").(string); ok {
						txt += s
					}
				}
			}
		case "function_call":
			calls = append(calls, jsonx.Obj("id", o.Val("call_id"), "type", "function", "function", jsonx.Obj("name", o.Val("name"), "arguments", or(o.Val("arguments"), ""))))
		}
	}
	m := jsonx.Obj("role", "assistant", "content", any(nil))
	if txt != "" {
		m.Set("content", txt)
	}
	if len(calls) > 0 {
		m.Set("tool_calls", calls)
	}
	if thought != "" {
		m.Set("reasoning_content", thought)
	}
	fin := "stop"
	if len(calls) > 0 {
		fin = "tool_calls"
	}
	return jsonx.Obj("id", "chatcmpl-"+hexID(24), "object", "chat.completion", "created", int(time.Now().Unix()), "model", model, "choices", []any{jsonx.Obj("index", 0, "message", m, "finish_reason", fin)}, "usage", usage(resp))
}
func or(a, b any) any {
	if a == nil || a == "" {
		return b
	}
	return a
}

// Open is the upstream seam. The lead supplies endpoint/auth and transport.
type Open func(context.Context, *jsonx.Object) (*http.Response, error)

// Serve bridges one request, streaming downstream events as they arrive.
func Serve(ctx context.Context, j *jsonx.Object, w http.ResponseWriter, open Open, defaultEffort string) error {
	req := ToResponses(j, defaultEffort)
	resp, err := open(ctx, req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if j.Bool("stream") && resp.StatusCode == 200 {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		fl, _ := w.(http.Flusher)
		s := NewChatSSE(w, j.Str("model"))
		buf := make([]byte, 4096)
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			n, e := resp.Body.Read(buf)
			if n > 0 {
				_, _ = s.Write(buf[:n])
				if fl != nil {
					fl.Flush()
				}
			}
			if e == io.EOF {
				break
			}
			if e != nil {
				return e
			}
		}
		return nil
	}
	data, e := io.ReadAll(resp.Body)
	if e != nil {
		return e
	}
	if resp.StatusCode != 200 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, e = w.Write(data)
		return e
	}
	final, err := Final(data)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[mux] chat_bridge 502: %s\n", err.Error())
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(502)
		_, e = w.Write(jsonx.MustMarshal(jsonx.Obj("error", jsonx.Obj("message", "[chat_bridge] "+err.Error(), "type", "upstream_error"))))
		return e
	}
	w.Header().Set("Content-Type", "application/json")
	_, e = w.Write(jsonx.MustMarshal(ToChat(final, j.Str("model"))))
	return e
}

// Final extracts response.completed from a plain JSON body or SSE transcript.
func Final(body []byte) (*jsonx.Object, error) {
	if bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) {
		o, e := jsonx.ParseObject(body)
		return o, e
	}
	sc := bufio.NewScanner(bytes.NewReader(body))
	for sc.Scan() {
		l := sc.Text()
		if strings.HasPrefix(l, "data:") {
			v, e := jsonx.ParseObject([]byte(strings.TrimSpace(l[5:])))
			if e != nil {
				continue
			}
			if v.Str("type") == "response.completed" {
				return v.Obj("response"), nil
			}
			if v.Str("type") == "response.failed" || v.Str("type") == "response.incomplete" {
				er := v.Obj("response")
				if er != nil && er.Obj("error") != nil {
					return nil, fmt.Errorf("%s", er.Obj("error").Str("message"))
				}
				return nil, fmt.Errorf("%s", v.Str("type"))
			}
		}
	}
	return nil, fmt.Errorf("stream ended without response.completed")
}

// ChatSSE is a sink: it receives Responses SSE bytes and writes chat/completions SSE to the wrapped writer.
type ChatSSE struct {
	w            io.Writer
	model        string
	buf          []byte
	id           string
	created      int64
	calls        int
	cur          map[string]int
	done, seen   bool
	thoughtParts int
}

func hexID(n int) string {
	b := make([]byte, (n+1)/2)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)[:n]
}

func NewChatSSE(w io.Writer, model string) *ChatSSE {
	return &ChatSSE{w: w, model: model, id: "chatcmpl-" + hexID(24), created: time.Now().Unix(), cur: map[string]int{}}
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case json.Number:
		f, err := x.Float64()
		return err != nil || f != 0
	case []any:
		return len(x) > 0
	case *jsonx.Object:
		return x.Len() > 0
	}
	return true
}

// lines splits like Python's str.splitlines for the separators an SSE block can contain.
func lines(block string) []string {
	block = strings.ReplaceAll(strings.ReplaceAll(block, "\r\n", "\n"), "\r", "\n")
	return strings.Split(block, "\n")
}

func (s *ChatSSE) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	for {
		idx := bytes.Index(s.buf, []byte("\n\n"))
		if idx < 0 {
			break
		}
		block := strings.ToValidUTF8(string(s.buf[:idx]), "\uFFFD")
		s.buf = s.buf[idx+2:]
		for _, l := range lines(block) {
			if strings.HasPrefix(l, "data:") {
				d := strings.TrimSpace(l[5:])
				if d != "" && d != "[DONE]" {
					if o, e := jsonx.ParseObject([]byte(d)); e == nil {
						s.event(o)
					}
				}
			}
		}
	}
	return len(p), nil
}

func (s *ChatSSE) flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *ChatSSE) send(delta *jsonx.Object, finish any, u *jsonx.Object) {
	if truthy(delta.Val("content")) || truthy(delta.Val("tool_calls")) {
		s.seen = true
	}
	choice := jsonx.Obj("index", 0, "delta", delta, "finish_reason", finish)
	c := jsonx.Obj("id", s.id, "object", "chat.completion.chunk", "created", s.created, "model", s.model, "choices", []any{choice})
	if u != nil && u.Len() > 0 {
		c.Set("usage", u)
	}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", jsonx.MustMarshalPy(c))
	s.flush()
}

// getOr is dict.get(k, def): the stored value (even null) when the key exists.
func getOr(o *jsonx.Object, k string, def any) any {
	if v, ok := o.Get(k); ok {
		return v
	}
	return def
}

func (s *ChatSSE) event(e *jsonx.Object) {
	t := e.Str("type")
	item := e.Obj("item")
	itemKey := func() string {
		if id := item.Str("id"); id != "" {
			return id
		}
		return fmt.Sprint(e.Val("output_index"))
	}
	switch {
	case t == "response.output_item.added" && item != nil && item.Str("type") == "function_call":
		idx := s.calls
		s.calls++
		s.cur[itemKey()] = idx
		s.send(jsonx.Obj("role", "assistant", "tool_calls", []any{jsonx.Obj("index", idx, "id", item.Val("call_id"), "type", "function",
			"function", jsonx.Obj("name", item.Val("name"), "arguments", ""))}), nil, nil)
	case t == "response.output_item.done" && item != nil && item.Str("type") == "function_call" && !has(s.cur, itemKey()):
		// upstreams that send a tool call only once, complete (claude/)
		idx := s.calls
		s.calls++
		args := item.Val("arguments")
		if !truthy(args) {
			args = "{}"
		}
		s.send(jsonx.Obj("role", "assistant", "tool_calls", []any{jsonx.Obj("index", idx, "id", item.Val("call_id"), "type", "function",
			"function", jsonx.Obj("name", item.Val("name"), "arguments", args))}), nil, nil)
	case t == "response.output_item.done" && item != nil && item.Str("type") == "reasoning" && s.thoughtParts == 0:
		// upstreams that send the summary only once, at block end (claude/)
		var texts []string
		for _, x := range item.Arr("summary") {
			if xo, ok := x.(*jsonx.Object); ok {
				texts = append(texts, xo.Str("text"))
			}
		}
		if text := strings.Join(texts, "\n\n"); text != "" {
			s.send(jsonx.Obj("reasoning_content", text), nil, nil)
		}
	case t == "response.output_text.delta":
		s.send(jsonx.Obj("content", getOr(e, "delta", "")), nil, nil)
	case t == "response.reasoning_summary_text.delta":
		s.send(jsonx.Obj("reasoning_content", getOr(e, "delta", "")), nil, nil)
	case t == "response.reasoning_summary_part.added" && s.thoughtParts > 0:
		s.send(jsonx.Obj("reasoning_content", "\n\n"), nil, nil)
		s.thoughtParts++
	case t == "response.reasoning_summary_part.added":
		s.thoughtParts++
	case t == "response.function_call_arguments.delta":
		i := s.calls - 1
		if v, ok := s.cur[e.Str("item_id")]; ok && e.Str("item_id") != "" {
			i = v
		}
		s.send(jsonx.Obj("tool_calls", []any{jsonx.Obj("index", i, "function", jsonx.Obj("arguments", getOr(e, "delta", "")))}), nil, nil)
	case t == "response.completed" && !s.done:
		s.done = true
		if !s.seen { // Antigravity treats an empty stream as a 502 and kills the subagent
			s.send(jsonx.Obj("content", EmptyReply), nil, nil)
		}
		fin := "stop"
		if s.calls > 0 {
			fin = "tool_calls"
		}
		s.send(jsonx.NewObject(), fin, usage(e.Obj("response")))
		_, _ = io.WriteString(s.w, "data: [DONE]\n\n")
		s.flush()
	case (t == "response.failed" || t == "response.incomplete") && !s.done:
		s.done = true
		var msg any = t
		if r := e.Obj("response"); r != nil {
			if er := r.Obj("error"); er != nil && truthy(er.Val("message")) {
				msg = er.Val("message")
			}
		}
		ms := fmt.Sprint(msg)
		if r := []rune(ms); len(r) > 400 {
			ms = string(r[:400])
		}
		fmt.Fprintf(os.Stderr, "[mux] upstream stream %s: %s\n", t, ms)
		_, _ = fmt.Fprintf(s.w, "data: %s\n\ndata: [DONE]\n\n", jsonx.MustMarshalPy(jsonx.Obj("error", jsonx.Obj("message", msg, "type", "upstream_error"))))
		s.flush()
	}
}

func has(m map[string]int, k string) bool { _, ok := m[k]; return ok }
