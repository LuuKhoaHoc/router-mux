// Package httpx is the one outbound HTTP client of the mux: a pooled keep-alive transport (the Go counterpart of
// upstream.py) and small helpers to send a request and relay a response.
package httpx

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Transport is shared by every provider. Idle connections are dropped after 25 s, a little under the usual
// server-side idle timeout, so a reused connection is rarely a stale one.
var Transport = &http.Transport{
	Proxy:                 nil, // routes never go through an environment proxy unless a provider asks for one
	MaxIdleConns:          64,
	MaxIdleConnsPerHost:   8,
	IdleConnTimeout:       25 * time.Second,
	TLSHandshakeTimeout:   15 * time.Second,
	ResponseHeaderTimeout: 0, // set per request through the context
	ForceAttemptHTTP2:     true,
}

// Client has no overall timeout (streams are long); every call bounds itself with a context.
var Client = &http.Client{Transport: Transport}

// ProxyClient returns a client that sends requests through proxyURL (http, https or socks5), or Client when empty.
func ProxyClient(proxyURL string) (*http.Client, error) {
	if proxyURL == "" {
		return Client, nil
	}
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, err
	}
	t := Transport.Clone()
	t.Proxy = http.ProxyURL(u)
	return &http.Client{Transport: t}, nil
}

// Do sends one request and returns the response whatever its status (a 4xx/5xx is not an error, like the
// HTTPError branches of the Python code that relayed the upstream body). The caller closes resp.Body. timeout
// bounds the whole exchange including the streamed body; 0 means only ctx bounds it.
func Do(ctx context.Context, c *http.Client, method, url string, body []byte, headers map[string]string, timeout time.Duration) (*http.Response, context.CancelFunc, error) {
	cancel := context.CancelFunc(func() {})
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if c == nil {
		c = Client
	}
	resp, err := c.Do(req)
	if err != nil {
		cancel()
		return nil, nil, err
	}
	return resp, cancel, nil
}

// Relay copies body to w, flushing after every read so SSE reaches the client event by event.
func Relay(w http.ResponseWriter, body io.Reader) error {
	fl, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return werr
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
