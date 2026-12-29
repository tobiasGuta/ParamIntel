package model

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// HasControlRune reports whether s contains ASCII C0, DEL, or C1 control
// characters that can manipulate terminals or confuse diagnostics.
func HasControlRune(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return true
		}
	}
	return false
}

// SafeTerminal escapes control characters in s while preserving printable
// ASCII and Unicode characters unchanged.
func SafeTerminal(s string) string {
	if !HasControlRune(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			quoted := strconv.QuoteRuneToASCII(r)
			if len(quoted) >= 2 && quoted[0] == '\'' && quoted[len(quoted)-1] == '\'' {
				b.WriteString(quoted[1 : len(quoted)-1])
			} else {
				b.WriteString(quoted)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ExtractRawQueryKeys splits rawQuery on '&' (preserving ';' inside values and
// malformed percent sequences), decodes each parameter name when possible,
// deduplicates, and returns the sorted list of non-empty keys.
func ExtractRawQueryKeys(rawQuery string) []string {
	if rawQuery == "" {
		return nil
	}
	seen := map[string]struct{}{}
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		rawKey := part
		if eq := strings.IndexByte(part, '='); eq >= 0 {
			rawKey = part[:eq]
		}
		if rawKey == "" {
			continue
		}
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			key = rawKey
		}
		if key == "" {
			continue
		}
		seen[key] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RedactURL removes userinfo, query parameter values, and fragments from a URL
// while preserving scheme, host, path, and sorted query parameter names.
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "[invalid URL]"
	}
	u.User = nil
	u.Fragment = ""
	if u.RawQuery != "" {
		keys := ExtractRawQueryKeys(u.RawQuery)
		encoded := make([]string, 0, len(keys))
		for _, k := range keys {
			encoded = append(encoded, url.QueryEscape(k))
		}
		u.RawQuery = strings.Join(encoded, "&")
	}
	return u.String()
}

// RedactURLError redacts any URL embedded in a *url.Error so query secrets do
// not leak in terminal errors or logs.
func RedactURLError(err error) error {
	if err == nil {
		return nil
	}
	var uerr *url.Error
	if !errors.As(err, &uerr) {
		return err
	}
	redacted := RedactURL(uerr.URL)
	if err == uerr {
		return &url.Error{Op: uerr.Op, URL: redacted, Err: uerr.Err}
	}
	if uerr.URL == "" || uerr.URL == redacted {
		return err
	}
	return fmt.Errorf("%s", strings.ReplaceAll(err.Error(), uerr.URL, redacted))
}
