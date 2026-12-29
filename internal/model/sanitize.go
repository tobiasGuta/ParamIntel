package model

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var (
	redactUUIDSegment = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	redactHexSegment  = regexp.MustCompile(`^[0-9a-fA-F]+$`)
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

// RedactURL removes userinfo, query parameter values, fragments, and
// token/email-like path segments from a URL while preserving scheme, host,
// ordinary path segments, and sorted query parameter names.
func RedactURL(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "[invalid URL]"
	}
	u.User = nil
	u.Fragment = ""
	if u.Path != "" {
		segments := strings.Split(u.Path, "/")
		redacted := false
		for i, seg := range segments {
			if seg == "" {
				continue
			}
			if looksLikeSensitivePathSegment(seg) {
				segments[i] = "REDACTED"
				redacted = true
			}
		}
		if redacted {
			u.Path = strings.Join(segments, "/")
			u.RawPath = ""
		}
	}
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

func looksLikeSensitivePathSegment(seg string) bool {
	if strings.Contains(seg, "@") || redactUUIDSegment.MatchString(seg) {
		return true
	}
	n := len(seg)
	if n >= 12 && redactHexSegment.MatchString(seg) {
		return true
	}
	var upperCount, lowerCount, digitCount, transitions int
	prevClass := 0 // 1=lower, 2=upper, 3=digit, 0=other
	for i := 0; i < n; i++ {
		c := seg[i]
		cls := 0
		switch {
		case c >= 'A' && c <= 'Z':
			upperCount++
			cls = 2
		case c >= 'a' && c <= 'z':
			lowerCount++
			cls = 1
		case c >= '0' && c <= '9':
			digitCount++
			cls = 3
		}
		if cls != 0 && prevClass != 0 && cls != prevClass {
			transitions++
		}
		prevClass = cls
	}
	if n >= 16 && (upperCount > 0 || lowerCount > 0) && digitCount >= 3 {
		return true
	}
	if n >= 8 && upperCount > 0 && lowerCount > 0 && digitCount > 0 &&
		(transitions >= 5 || (upperCount >= 2 && digitCount >= 2 && transitions >= 4)) {
		return true
	}
	if n >= 12 {
		ent := pathSegmentEntropy(seg)
		if ent > 4.0 {
			return true
		}
		if ent > 3.6 && (digitCount >= 2 || (upperCount > 0 && lowerCount > 0 && transitions >= 4)) {
			return true
		}
	}
	return false
}

func pathSegmentEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	var counts [256]int
	for i := 0; i < len(s); i++ {
		counts[s[i]]++
	}
	inv := 1.0 / float64(len(s))
	var ent float64
	for _, count := range counts {
		if count == 0 {
			continue
		}
		p := float64(count) * inv
		ent -= p * math.Log2(p)
	}
	return ent
}

// RedactDifferences returns a copy of diffs with raw JSON string and number
// response values and sensitive JSON keys redacted while preserving difference
// kinds, booleans, nulls, and structural metadata.
func RedactDifferences(diffs []Difference) []Difference {
	if diffs == nil {
		return nil
	}
	out := make([]Difference, len(diffs))
	for i, d := range diffs {
		switch d.Kind {
		case "json_value_changed", "json_path_added", "json_path_removed":
			if strings.HasSuffix(d.Path, ".__keys") {
				d.Before = redactKeyList(d.Before)
				d.After = redactKeyList(d.After)
			} else {
				d.Before = redactJSONEvidenceValue(d.Before)
				d.After = redactJSONEvidenceValue(d.After)
			}
			d.Path = redactJSONPath(d.Path)
		}
		out[i] = d
	}
	return out
}

func redactKeyList(v string) string {
	if v == "" {
		return ""
	}
	keys := strings.Split(v, ",")
	for i, k := range keys {
		if looksLikeSensitivePathSegment(k) {
			keys[i] = "[redacted]"
		}
	}
	return strings.Join(keys, ",")
}

func redactJSONPath(path string) string {
	if !strings.HasPrefix(path, "$") {
		return path
	}
	var out strings.Builder
	out.Grow(len(path))
	out.WriteByte('$')
	i := 1
	for i < len(path) {
		switch path[i] {
		case '.':
			i++
			start := i
			for i < len(path) && path[i] != '.' && path[i] != '[' {
				i++
			}
			seg := path[start:i]
			if seg != "__keys" && seg != "__len" && looksLikeSensitivePathSegment(seg) {
				out.WriteString("['[redacted]']")
			} else {
				out.WriteByte('.')
				out.WriteString(seg)
			}
		case '[':
			if i+1 < len(path) && path[i+1] == '\'' {
				start := i
				i += 2
				var key strings.Builder
				closed := false
				for i < len(path) {
					ch := path[i]
					if ch == '\\' && i+1 < len(path) {
						i++
						key.WriteByte(path[i])
						i++
						continue
					}
					if ch == '\'' && i+1 < len(path) && path[i+1] == ']' {
						i += 2
						closed = true
						break
					}
					key.WriteByte(ch)
					i++
				}
				if closed {
					seg := key.String()
					if seg != "__keys" && seg != "__len" && looksLikeSensitivePathSegment(seg) {
						out.WriteString("['[redacted]']")
					} else {
						out.WriteString(path[start:i])
					}
				} else {
					out.WriteString(path[start:i])
				}
				continue
			}
			start := i
			for i < len(path) && path[i] != ']' {
				i++
			}
			if i < len(path) {
				i++
			}
			out.WriteString(path[start:i])
		default:
			out.WriteByte(path[i])
			i++
		}
	}
	return out.String()
}

func redactJSONEvidenceValue(v string) string {
	switch {
	case strings.HasPrefix(v, "s:"):
		return "s:[redacted]"
	case strings.HasPrefix(v, "n:"):
		return "n:[redacted]"
	default:
		return v
	}
}

// RedactParameterEvidence returns a deep copy of params with raw JSON string
// and number values redacted in both Evidence and ValueProfile[].Evidence.
func RedactParameterEvidence(params []ParameterResult) []ParameterResult {
	if params == nil {
		return nil
	}
	out := make([]ParameterResult, len(params))
	for i, p := range params {
		p.Evidence = RedactDifferences(p.Evidence)
		if p.ValueProfile != nil {
			vp := make([]ValueObservation, len(p.ValueProfile))
			for j, obs := range p.ValueProfile {
				obs.Evidence = RedactDifferences(obs.Evidence)
				vp[j] = obs
			}
			p.ValueProfile = vp
		}
		out[i] = p
	}
	return out
}

// RedactInconclusiveCandidates returns a copy of items with sensitive keys in
// each Name and JSONPath redacted.
func RedactInconclusiveCandidates(items []InconclusiveCandidate) []InconclusiveCandidate {
	if items == nil {
		return nil
	}
	out := make([]InconclusiveCandidate, len(items))
	for i, item := range items {
		if looksLikeSensitivePathSegment(item.Name) {
			item.Name = "[redacted]"
		}
		item.JSONPath = redactJSONPath(item.JSONPath)
		out[i] = item
	}
	return out
}

// MethodMayChangeState reports whether an HTTP method is treated as
// potentially state-changing.
func MethodMayChangeState(method string) bool {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	default:
		return true
	}
}

var methodOverrideHeaders = map[string]string{
	"x-http-method-override": "X-HTTP-Method-Override",
	"x-http-method":          "X-HTTP-Method",
	"x-method-override":      "X-Method-Override",
}

// RequestMayChangeState checks the request method, common method-override
// headers, and _method query/form parameters for potentially state-changing
// verbs.
func RequestMayChangeState(tmpl RequestTemplate) (bool, string) {
	if MethodMayChangeState(tmpl.Method) {
		return true, "request method " + strings.ToUpper(strings.TrimSpace(tmpl.Method))
	}
	for header, values := range tmpl.Headers {
		label, ok := methodOverrideHeaders[strings.ToLower(header)]
		if !ok {
			continue
		}
		for _, raw := range values {
			for _, part := range strings.Split(raw, ",") {
				tok := strings.TrimSpace(part)
				if tok != "" && MethodMayChangeState(tok) {
					return true, fmt.Sprintf("header %s=%s", label, strings.ToUpper(tok))
				}
			}
		}
	}
	if u, err := url.Parse(tmpl.URL); err == nil && u.RawQuery != "" {
		if m, ok := findMethodParam(u.RawQuery); ok {
			return true, fmt.Sprintf("query parameter _method=%s", m)
		}
	}
	ct := strings.ToLower(tmpl.Headers.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") && len(tmpl.Body) > 0 {
		if m, ok := findMethodParam(string(tmpl.Body)); ok {
			return true, fmt.Sprintf("form parameter _method=%s", m)
		}
	}
	return false, ""
}

func findMethodParam(raw string) (string, bool) {
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		eq := strings.IndexByte(part, '=')
		if eq < 0 {
			continue
		}
		rawKey, rawVal := part[:eq], part[eq+1:]
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			key = rawKey
		}
		if !strings.EqualFold(key, "_method") {
			continue
		}
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			val = rawVal
		}
		val = strings.TrimSpace(val)
		if val != "" && MethodMayChangeState(val) {
			return strings.ToUpper(val), true
		}
	}
	return "", false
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
