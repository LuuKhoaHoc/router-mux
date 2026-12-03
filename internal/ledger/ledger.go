// Package ledger is the append-only request ledger (JSONL): who called what, how fast. No prompts, no headers, no keys.
package ledger

import (
	"bufio"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
	"github.com/LuuKhoaHoc/router-mux/internal/paths"
)

var mu sync.Mutex

// Record appends one entry (ts first). Failures are swallowed: logging must never break a request.
func Record(entry *jsonx.Object, maxMB float64, path string) {
	if path == "" {
		path = paths.LedgerFile()
	}
	ts := math.Round(float64(time.Now().UnixNano())/1e6) / 1e3
	line := jsonx.Obj("ts", json.Number(strconv.FormatFloat(ts, 'f', -1, 64)))
	for _, k := range entry.Keys() {
		line.Set(k, entry.Val(k))
	}
	b, err := jsonx.Marshal(line)
	if err != nil {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	if st, err := os.Stat(path); err == nil && float64(st.Size()) > maxMB*1_000_000 {
		_ = os.Rename(path, path+".1")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

// Read returns the entries with ts >= since.
func Read(since float64, path string) []map[string]any {
	if path == "" {
		path = paths.LedgerFile()
	}
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var e map[string]any
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		ts, _ := e["ts"].(float64)
		if ts >= since {
			out = append(out, e)
		}
	}
	return out
}

// Row is one line of the stats table.
type Row struct {
	Key               string
	Requests, Errors  int
	AvgTTFB, AvgTotal int
	Bytes             int64
}

func num(v any) float64 { f, _ := v.(float64); return f }

// Summarize groups entries by a field (provider, client, model, ...), sorted by key like Python's sorted().
func Summarize(entries []map[string]any, by string) []Row {
	type acc struct {
		n, err         int
		total, ttfb, b float64
	}
	rows := map[string]*acc{}
	for _, e := range entries {
		k := "-"
		if v, ok := e[by]; ok && v != nil && v != "" && v != false && v != float64(0) {
			switch x := v.(type) {
			case string:
				k = x
			case bool:
				k = "True"
			default:
				k = strconv.FormatFloat(num(v), 'f', -1, 64)
			}
		}
		r := rows[k]
		if r == nil {
			r = &acc{}
			rows[k] = r
		}
		r.n++
		if num(e["status"]) >= 400 {
			r.err++
		}
		r.total += num(e["total_ms"])
		r.ttfb += num(e["ttfb_ms"])
		r.b += num(e["bytes"])
	}
	keys := make([]string, 0, len(rows))
	for k := range rows {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]Row, 0, len(keys))
	for _, k := range keys {
		r := rows[k]
		out = append(out, Row{Key: k, Requests: r.n, Errors: r.err,
			AvgTTFB: int(math.RoundToEven(r.ttfb / float64(r.n))), AvgTotal: int(math.RoundToEven(r.total / float64(r.n))), Bytes: int64(r.b)})
	}
	return out
}
