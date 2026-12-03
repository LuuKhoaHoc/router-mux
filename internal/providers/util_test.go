package providers

import (
	"testing"

	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

func TestDropForeignReasoning(t *testing.T) {
	j, err := jsonx.ParseObject([]byte(`{"input":[{"type":"message","role":"user"},{"type":"reasoning","encrypted_content":"claude:abc"},{"type":"reasoning","encrypted_content":"gAAAA"},{"type":"function_call","name":"x"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if n := dropForeignReasoning(j); n != 1 {
		t.Fatalf("dropped %d, want 1", n)
	}
	want := `{"input":[{"type":"message","role":"user"},{"type":"reasoning","encrypted_content":"gAAAA"},{"type":"function_call","name":"x"}]}`
	if got := string(jsonx.MustMarshal(j)); got != want {
		t.Fatalf("got %s", got)
	}
	if dropForeignReasoning(j) != 0 {
		t.Fatal("second pass must be a no-op")
	}
}
