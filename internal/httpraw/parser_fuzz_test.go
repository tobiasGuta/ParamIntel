package httpraw

import (
	"net/url"
	"strings"
	"testing"
)

func FuzzParse(f *testing.F) {
	f.Add([]byte("GET /api/users?existing=1 HTTP/1.1\r\nHost: example.test\r\nAuthorization: Bearer abc\r\n\r\n"), "https")
	f.Add([]byte("POST https://example.test/search HTTP/1.1\r\nHost: example.test\r\nContent-Type: application/json\r\n\r\n{\"q\":\"x\"}"), "http")
	f.Add([]byte("POST /api HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n0\r\n\r\n"), "https")
	f.Add([]byte("GET @other.example/x HTTP/1.1\r\nHost: example.test\r\n\r\n"), "https")
	f.Add([]byte("GET /api HTTP/1.1\r\nHost: example.test\r\nbadheaderline\r\n\r\n"), "https")

	f.Fuzz(func(t *testing.T, raw []byte, scheme string) {
		if len(raw) > 1<<16 {
			return
		}
		tmpl, err := Parse(raw, scheme)
		if err != nil {
			return
		}
		u, err := url.Parse(tmpl.URL)
		if err != nil {
			t.Fatalf("Parse returned invalid URL %q: %v", tmpl.URL, err)
		}
		if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
			t.Fatalf("Parse returned unexpected scheme %q in %q", u.Scheme, tmpl.URL)
		}
	})
}
