package golden

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/LuuKhoaHoc/router-mux/internal/chatbridge"
	"github.com/LuuKhoaHoc/router-mux/internal/claudemsg"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

func loadClaude(t *testing.T) *jsonx.Object {
	t.Helper()
	b, err := os.ReadFile("claude.json")
	if err != nil {
		t.Fatal(err)
	}
	o, err := jsonx.ParseObject(b)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func upstream(oauth bool, base string) *claudemsg.Upstream {
	u := claudemsg.NewUpstream(base, func() (map[string]string, error) { return map[string]string{}, nil }, oauth)
	u.SetLimit("claude-sonnet-5-5", 200000, 64000)
	u.SetLimit("claude-haiku-5-5", 200000, 32000)
	u.SetLimit("claude-opus-4-5", 200000, 8192)
	return u
}

func TestEffortFields(t *testing.T) {
	for _, r := range rowsOf(loadClaude(t), "effort_fields") {
		if got := ms(claudemsg.EffortFields(r.Str("level"), r.Str("model"))); got != ms(r.Val("out")) {
			t.Errorf("%s: got %s", ms(r), got)
		}
	}
}

func TestWire(t *testing.T) {
	for _, r := range rowsOf(loadClaude(t), "wire") {
		if got := claudemsg.Wire(r.Str("name"), r.Bool("oauth")); got != r.Str("out") {
			t.Errorf("%s: got %q", ms(r), got)
		}
	}
}

func asObj(v any) *jsonx.Object { o, _ := v.(*jsonx.Object); return o }

func TestSchemaLooseUnstring(t *testing.T) {
	g := loadClaude(t)
	for _, r := range rowsOf(g, "schema") {
		if got := ms(claudemsg.Schema(asObj(r.Val("in")))); got != ms(r.Val("out")) {
			t.Errorf("%s: got %s", ms(r), got)
		}
	}
	for _, r := range rowsOf(g, "loose") {
		got := claudemsg.Loose(asObj(r.Val("in")))
		want := map[string]bool{}
		for _, k := range strs(r.Val("out")) {
			want[k] = true
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: got %v", ms(r), got)
		}
	}
	for _, r := range rowsOf(g, "unstring") {
		loose := map[string]bool{}
		for _, k := range strs(r.Val("loose")) {
			loose[k] = true
		}
		if got := claudemsg.Unstring(r.Str("args"), loose); got != r.Str("out") {
			t.Errorf("%s: got %q", ms(r), got)
		}
	}
}

func TestToMessages(t *testing.T) {
	rows := rowsOf(loadClaude(t), "to_messages")
	for _, r := range rows {
		u := upstream(r.Bool("oauth"), "http://127.0.0.1:1")
		body, _, err := u.ToMessages(context.Background(), r.Obj("in").Clone())
		if r.Has("error") {
			if err == nil {
				t.Errorf("expected error %s for %s", r.Str("error"), ms(r.Val("in")))
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", ms(r.Val("in")), err)
			continue
		}
		if ms(body) != ms(r.Val("out")) {
			t.Errorf("oauth=%v in=%s\n got  %s\n want %s", r.Bool("oauth"), ms(r.Val("in")), ms(body), ms(r.Val("out")))
		}
	}
}

var idRe = regexp.MustCompile(`\b(resp_|msg_|rs_|fc_|ctc_)[0-9a-f]{32}\b`)
var createdRe = regexp.MustCompile(`"created_at": \d+`)

func normalise(s string) string {
	seen := map[string]string{}
	s = idRe.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := seen[m]; ok {
			return v
		}
		v := m[:strings.Index(m, "_")+1] + "<" + string(rune('0'+len(seen))) + ">"
		if len(seen) >= 10 {
			v = m[:strings.Index(m, "_")+1] + "<" + itoa(len(seen)) + ">"
		}
		seen[m] = v
		return v
	})
	return createdRe.ReplaceAllString(s, `"created_at": 0`)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var d []byte
	for ; n > 0; n /= 10 {
		d = append([]byte{byte('0' + n%10)}, d...)
	}
	return string(d)
}

func TestStream(t *testing.T) {
	for _, r := range rowsOf(loadClaude(t), "stream") {
		status := 200
		if r.Has("http_status") {
			status = int(mustInt(r.Val("http_status")))
		}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			if status != 200 {
				w.WriteHeader(status)
				w.Write([]byte("{\"type\":\"error\",\"error\":{\"message\":\"slow down \xc3\xa9\"}}"))
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.Write([]byte(r.Str("upstream")))
		}))
		u := upstream(r.Bool("oauth"), srv.URL)
		rec := httptest.NewRecorder()
		err := u.Stream(context.Background(), r.Obj("in").Clone(), rec)
		srv.Close()
		if err != nil {
			t.Errorf("%s: %v", r.Str("name"), err)
			continue
		}
		got := normalise(rec.Body.String())
		if rec.Code != int(mustInt(r.Val("code"))) || got != r.Str("out") {
			t.Errorf("%s oauth=%v: code %d\n got  %q\n want %q", r.Str("name"), r.Bool("oauth"), rec.Code, got, r.Str("out"))
		}
	}
}

func mustInt(v any) int64 { n, _ := jsonx.Int(v); return int64(n) }

var chatIDRe = regexp.MustCompile(`chatcmpl-[0-9a-f]{24}`)
var createdJSON = regexp.MustCompile(`"created":\d+`)

func TestChatBridgePure(t *testing.T) {
	g := loadClaude(t)
	for _, r := range rowsOf(g, "to_responses") {
		var de string
		if s, ok := r.Val("default_effort").(string); ok {
			de = s
		}
		got := ms(chatbridge.ToResponses(r.Obj("in").Clone(), de))
		if r.Has("error") {
			continue
		}
		if got != ms(r.Val("out")) {
			t.Errorf("in=%s de=%q\n got  %s\n want %s", ms(r.Val("in")), de, got, ms(r.Val("out")))
		}
	}
	for _, r := range rowsOf(g, "to_chat") {
		if r.Has("error") {
			continue
		}
		got := ms(chatbridge.ToChat(r.Obj("in").Clone(), "mm"))
		got = createdJSON.ReplaceAllString(chatIDRe.ReplaceAllString(got, "chatcmpl-X"), `"created":0`)
		want := createdJSON.ReplaceAllString(chatIDRe.ReplaceAllString(ms(r.Val("out")), "chatcmpl-X"), `"created":0`)
		if got != want {
			t.Errorf("in=%s\n got  %s\n want %s", ms(r.Val("in")), got, want)
		}
	}
	for _, r := range rowsOf(g, "fix_tool_schemas") {
		if r.Has("error") {
			continue
		}
		j := r.Obj("in").Clone()
		n := chatbridge.FixToolSchemas(j)
		if n != int(mustInt(r.Val("n"))) || ms(j) != ms(r.Val("out")) {
			t.Errorf("in=%s: n=%d got %s", ms(r.Val("in")), n, ms(j))
		}
	}
}

var sseCreated = regexp.MustCompile(`"created": \d+`)

func TestChatSSE(t *testing.T) {
	rows := rowsOf(loadClaude(t), "chat_sse")
	if len(rows) < 25 {
		t.Fatalf("only %d vectors", len(rows))
	}
	for _, r := range rows {
		var sb strings.Builder
		s := chatbridge.NewChatSSE(&sb, "mm")
		data := []byte(r.Str("in"))
		if n := int(mustInt(r.Val("chunk"))); n > 0 {
			for i := 0; i < len(data); i += n {
				end := i + n
				if end > len(data) {
					end = len(data)
				}
				s.Write(data[i:end])
			}
		} else {
			s.Write(data)
		}
		got := sseCreated.ReplaceAllString(chatIDRe.ReplaceAllString(sb.String(), "chatcmpl-X"), `"created": 0`)
		if got != r.Str("out") {
			t.Errorf("%s chunk=%d\n got  %q\n want %q", r.Str("name"), mustInt(r.Val("chunk")), got, r.Str("out"))
		}
	}
}
