package httpraw

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"

	"github.com/tobiasGuta/ParamIntel/internal/model"
)

func Parse(raw []byte, defaultScheme string) (model.RequestTemplate, error) {
	if defaultScheme == "" {
		defaultScheme = "https"
	}
	r := bufio.NewReader(bytes.NewReader(raw))
	requestLine, err := r.ReadString('\n')
	if err != nil {
		return model.RequestTemplate{}, fmt.Errorf("read request line: %w", err)
	}
	parts := strings.Fields(strings.TrimSpace(requestLine))
	if len(parts) < 2 {
		return model.RequestTemplate{}, fmt.Errorf("invalid HTTP request line")
	}
	method, target := parts[0], parts[1]
	headers := make(http.Header)
	for {
		line, err := r.ReadString('\n')
		if err != nil && len(line) == 0 {
			return model.RequestTemplate{}, fmt.Errorf("read headers: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			break
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			return model.RequestTemplate{}, fmt.Errorf("invalid header line %q", line)
		}
		headers.Add(strings.TrimSpace(line[:idx]), strings.TrimSpace(line[idx+1:]))
	}
	body := new(bytes.Buffer)
	_, _ = body.ReadFrom(r)
	bodyBytes := body.Bytes()

	if teValues := headers.Values("Transfer-Encoding"); len(teValues) > 0 {
		chunked := false
		for _, rawTE := range teValues {
			for _, part := range strings.Split(rawTE, ",") {
				te := strings.ToLower(strings.TrimSpace(part))
				if te == "" {
					continue
				}
				if te != "chunked" {
					return model.RequestTemplate{}, fmt.Errorf("unsupported Transfer-Encoding %q", te)
				}
				chunked = true
			}
		}
		if chunked {
			decoded, err := io.ReadAll(httputil.NewChunkedReader(bytes.NewReader(bodyBytes)))
			if err != nil {
				return model.RequestTemplate{}, fmt.Errorf("decode chunked request body: %w", err)
			}
			bodyBytes = decoded
			headers.Del("Transfer-Encoding")
			headers.Del("Content-Length")
		}
	} else if clRaw := strings.TrimSpace(headers.Get("Content-Length")); clRaw != "" {
		if cl, err := strconv.Atoi(clRaw); err == nil && cl >= 0 {
			if len(bodyBytes) == cl+1 && bodyBytes[cl] == '\n' {
				bodyBytes = bodyBytes[:cl]
			} else if len(bodyBytes) == cl+2 && bodyBytes[cl] == '\r' && bodyBytes[cl+1] == '\n' {
				bodyBytes = bodyBytes[:cl]
			}
		}
	}

	var finalURL string
	if u, err := url.Parse(target); err == nil && u.IsAbs() {
		finalURL = u.String()
	} else {
		host := headers.Get("Host")
		if host == "" {
			return model.RequestTemplate{}, fmt.Errorf("missing Host header for relative request target")
		}
		finalURL = defaultScheme + "://" + host + target
	}
	return model.RequestTemplate{Method: method, URL: finalURL, Headers: headers, Body: bodyBytes}, nil
}
