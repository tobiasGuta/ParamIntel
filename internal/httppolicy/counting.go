package httppolicy

import (
	"net/http"
	"sync/atomic"
)

// CountingTransport wraps an http.RoundTripper and records the total number of
// outbound HTTP requests initiated through it.
type CountingTransport struct {
	base  http.RoundTripper
	count atomic.Int64
}

// NewCountingTransport returns a CountingTransport wrapping base (or
// http.DefaultTransport when base is nil).
func NewCountingTransport(base http.RoundTripper) *CountingTransport {
	if base == nil {
		base = http.DefaultTransport
	}
	return &CountingTransport{base: base}
}

func (t *CountingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	t.count.Add(1)
	return t.base.RoundTrip(req)
}

// Count returns the number of requests initiated through this transport.
func (t *CountingTransport) Count() int64 {
	return t.count.Load()
}
