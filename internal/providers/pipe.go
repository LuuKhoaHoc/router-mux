package providers

import (
	"context"
	"io"
	"net/http"
	"sync"

	"github.com/LuuKhoaHoc/router-mux/internal/chatbridge"
	"github.com/LuuKhoaHoc/router-mux/internal/jsonx"
)

// pipeWriter is the http.ResponseWriter a Responses-SSE producer writes to when the chat/completions bridge reads it back.
type pipeWriter struct {
	hdr    http.Header
	status int
	pw     *io.PipeWriter
	once   sync.Once
	ready  chan struct{}
}

func (p *pipeWriter) Header() http.Header { return p.hdr }

func (p *pipeWriter) WriteHeader(code int) {
	p.once.Do(func() { p.status = code; close(p.ready) })
}

func (p *pipeWriter) Write(b []byte) (int, error) {
	p.WriteHeader(200)
	return p.pw.Write(b)
}

func (p *pipeWriter) Flush() {}

// pipeOpen adapts a producer that writes Responses SSE (or a JSON error with a status) to chatbridge.Open.
func pipeOpen(fn func(ctx context.Context, j *jsonx.Object, w http.ResponseWriter) error) chatbridge.Open {
	return func(ctx context.Context, j *jsonx.Object) (*http.Response, error) {
		pr, pw := io.Pipe()
		p := &pipeWriter{hdr: http.Header{}, pw: pw, ready: make(chan struct{})}
		ctx, cancel := context.WithCancel(ctx)
		errc := make(chan error, 1)
		go func() {
			err := fn(ctx, j, p)
			p.WriteHeader(200) // a producer that wrote nothing still ends the exchange
			pw.CloseWithError(err)
			errc <- err
		}()
		select {
		case <-p.ready:
			return &http.Response{StatusCode: p.status, Header: p.hdr, Body: &cancelBody{pr, cancel}}, nil
		case err := <-errc:
			cancel()
			if err != nil {
				return nil, err
			}
			return &http.Response{StatusCode: 200, Header: p.hdr, Body: pr}, nil
		}
	}
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelBody) Close() error { c.cancel(); return c.ReadCloser.Close() }
