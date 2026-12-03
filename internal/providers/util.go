package providers

import (
	"fmt"
	"io"
	"strings"

	"github.com/LuuKhoaHoc/router-mux/internal/claudemsg"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

func readAll(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("response too large")
	}
	return b, nil
}

// dropForeignReasoning removes reasoning items that router-mux itself produced for a Claude model (encrypted_content "claude:...").
// Switching a thread from a claude/ model to any other upstream would otherwise fail there with invalid_encrypted_content.
// It returns the number of items dropped; j is edited in place.
func dropForeignReasoning(j *jsonx.Object) int {
	in := j.Arr("input")
	if in == nil {
		return 0
	}
	keep := make([]any, 0, len(in))
	for _, it := range in {
		if o, ok := it.(*jsonx.Object); ok && o.Str("type") == "reasoning" && strings.HasPrefix(o.Str("encrypted_content"), claudemsg.Tag) {
			continue
		}
		keep = append(keep, it)
	}
	if n := len(in) - len(keep); n > 0 {
		j.Set("input", keep)
		return n
	}
	return 0
}
