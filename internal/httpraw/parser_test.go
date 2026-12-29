package httpraw

import (
	"strings"
	"testing"
)

func TestParseRelativeRawRequest(t *testing.T) {
	raw := []byte("GET /api/users?existing=1 HTTP/1.1\r\nHost: example.test\r\nAuthorization: Bearer abc\r\n\r\n")
	r, err := Parse(raw, "https")
	if err != nil {
		t.Fatal(err)
	}
	if r.URL != "https://example.test/api/users?existing=1" {
		t.Fatalf("url=%q", r.URL)
	}
	if got := r.Headers.Get("Authorization"); got != "Bearer abc" {
		t.Fatalf("authorization=%q", got)
	}
}

func TestParseChunkedRequestBody(t *testing.T) {
	raw := []byte("POST /api HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\nContent-Type: application/json\r\n\r\n5\r\n{\"a\":\r\n2\r\n1}\r\n0\r\n\r\n")
	r, err := Parse(raw, "https")
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Body) != `{"a":1}` {
		t.Fatalf("body=%q", r.Body)
	}
	if r.Headers.Get("Transfer-Encoding") != "" {
		t.Fatalf("Transfer-Encoding should be removed: %q", r.Headers.Get("Transfer-Encoding"))
	}

	corrupt := []byte("POST /api HTTP/1.1\r\nHost: example.test\r\nTransfer-Encoding: chunked\r\n\r\nZZ\r\nbad\r\n0\r\n\r\n")
	if _, err := Parse(corrupt, "https"); err == nil {
		t.Fatal("expected error for corrupt chunked body")
	}
}

func TestParseTrimsEditorTrailingNewlineOnlyWhenOutsideContentLength(t *testing.T) {
	rawLF := []byte("POST /api HTTP/1.1\r\nHost: example.test\r\nContent-Length: 3\r\n\r\na=1\n")
	r, err := Parse(rawLF, "https")
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Body) != "a=1" {
		t.Fatalf("body=%q want=a=1", r.Body)
	}

	rawCRLF := []byte("POST /api HTTP/1.1\r\nHost: example.test\r\nContent-Length: 3\r\n\r\na=1\r\n")
	r, err = Parse(rawCRLF, "https")
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Body) != "a=1" {
		t.Fatalf("body=%q want=a=1", r.Body)
	}

	rawIncluded := []byte("POST /api HTTP/1.1\r\nHost: example.test\r\nContent-Length: 4\r\n\r\na=1\n")
	r, err = Parse(rawIncluded, "https")
	if err != nil {
		t.Fatal(err)
	}
	if string(r.Body) != "a=1\n" {
		t.Fatalf("body=%q want=a=1\\n", r.Body)
	}
}

func TestParseRejectsRelativeTargetHostHijack(t *testing.T) {
	cases := []string{
		"GET @other.example/x HTTP/1.1\r\nHost: good.example\r\n\r\n",
		"GET .other.example/x HTTP/1.1\r\nHost: good.example\r\n\r\n",
		"GET :8080/x HTTP/1.1\r\nHost: good.example\r\n\r\n",
		"GET foo/bar HTTP/1.1\r\nHost: good.example\r\n\r\n",
		"GET /x HTTP/1.1\r\nHost: good.example@evil.example\r\n\r\n",
		"GET file:///etc/passwd HTTP/1.1\r\nHost: good.example\r\n\r\n",
	}
	for _, raw := range cases {
		if r, err := Parse([]byte(raw), "https"); err == nil {
			t.Fatalf("expected rejection for %q, got URL=%q", raw, r.URL)
		}
	}
	if _, err := Parse([]byte("GET /x HTTP/1.1\r\nHost: good.example\r\n\r\n"), "file"); err == nil {
		t.Fatal("expected rejection for unsupported defaultScheme")
	}
}

func TestParseMalformedHeaderErrorOmitsHeaderContent(t *testing.T) {
	raw := "GET /api HTTP/1.1\r\nHost: example.test\r\nsession=SUPERSECRETCOOKIE\r\n\r\n"
	_, err := Parse([]byte(raw), "https")
	if err == nil {
		t.Fatal("expected malformed header error")
	}
	if !strings.Contains(err.Error(), "line 3") {
		t.Fatalf("expected line number in error, got: %v", err)
	}
	if strings.Contains(err.Error(), "SUPERSECRETCOOKIE") {
		t.Fatalf("malformed header error leaked header content: %v", err)
	}
}
