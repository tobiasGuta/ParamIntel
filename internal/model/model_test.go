package model

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestConfidenceScoreJSONKeepsDecimalAndLabel(t *testing.T) {
	r := ParameterResult{Name: "query", Location: "query", Confidence: ConfidenceScore(1), ConfidenceLabel: "high"}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"confidence":1.00`) {
		t.Fatalf("confidence did not retain decimal formatting: %s", s)
	}
	if !strings.Contains(s, `"confidence_label":"high"`) {
		t.Fatalf("confidence label missing: %s", s)
	}
}

func TestCandidateJSONPath(t *testing.T) {
	root := Candidate{Name: "debug", Location: LocationJSON, JSONParent: "$"}
	if root.JSONPath() != "$.debug" {
		t.Fatalf("root path=%q", root.JSONPath())
	}
	nested := Candidate{Name: "limit", Location: LocationJSON, JSONParent: "$.filters"}
	if nested.JSONPath() != "$.filters.limit" {
		t.Fatalf("nested path=%q", nested.JSONPath())
	}
}

func TestCandidateRequiresJSONScaffold(t *testing.T) {
	regular := Candidate{Name: "limit", Location: LocationJSON, JSONParent: "$.filters"}
	if regular.RequiresJSONScaffold() {
		t.Fatal("regular JSON candidate must not require scaffolding")
	}

	scaffold := Candidate{
		Name:               "beta_access",
		Location:           LocationJSON,
		JSONParent:         "$.settings",
		JSONScaffoldParent: "$.settings",
	}
	if !scaffold.RequiresJSONScaffold() {
		t.Fatal("scaffold metadata was not recognized")
	}
	if scaffold.JSONPath() != "$.settings.beta_access" {
		t.Fatalf("scaffold path=%q", scaffold.JSONPath())
	}

	nonJSON := Candidate{Name: "debug", Location: LocationQuery, JSONScaffoldParent: "$.settings"}
	if nonJSON.RequiresJSONScaffold() {
		t.Fatal("non-JSON candidate must never require JSON scaffolding")
	}
}

func TestScanReportEmptyParametersSerializesArray(t *testing.T) {
	r := ScanReport{Version: "0.2.0", Parameters: make([]ParameterResult, 0)}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	if !strings.Contains(s, `"version":"0.2.0"`) || !strings.Contains(s, `"parameters":[]`) {
		t.Fatalf("unexpected report JSON: %s", s)
	}
}

func TestJSONPathRoundTrip(t *testing.T) {
	cases := []struct {
		parent string
		key    string
		want   string
		segs   []string
	}{
		{"$", "a", "$.a", []string{"a"}},
		{"$.a", "b", "$.a.b", []string{"a", "b"}},
		{"$", "meta.data", "$['meta.data']", []string{"meta.data"}},
		{"$['meta.data']", "x", "$['meta.data'].x", []string{"meta.data", "x"}},
		{"$", `a'b\c[0]`, `$['a\'b\\c[0]']`, []string{`a'b\c[0]`}},
	}
	for _, tc := range cases {
		got := JoinJSONPath(tc.parent, tc.key)
		if got != tc.want {
			t.Fatalf("JoinJSONPath(%q, %q)=%q want=%q", tc.parent, tc.key, got, tc.want)
		}
		segs, err := ParseJSONPath(got)
		if err != nil {
			t.Fatalf("ParseJSONPath(%q) err=%v", got, err)
		}
		if !reflect.DeepEqual(segs, tc.segs) {
			t.Fatalf("ParseJSONPath(%q)=%v want=%v", got, segs, tc.segs)
		}
		p, name, ok := ParentJSONPath(got)
		if !ok || p != tc.parent || name != tc.key {
			t.Fatalf("ParentJSONPath(%q)=(%q, %q, %t) want=(%q, %q, true)", got, p, name, ok, tc.parent, tc.key)
		}
	}
	for _, bad := range []string{"foo", "$.", "$[0]", "$['unterminated", `$['a\x']`} {
		if _, err := ParseJSONPath(bad); err == nil {
			t.Fatalf("expected error for invalid path %q", bad)
		}
	}
}

func TestSafeTerminalEscapesControlRunes(t *testing.T) {
	raw := "\x1b]52;c;abcd\x07ok\r\n\u009b31mhi"
	got := SafeTerminal(raw)
	if HasControlRune(got) {
		t.Fatalf("SafeTerminal left control rune in %q", got)
	}
	if !strings.Contains(got, `\x1b`) || !strings.Contains(got, `\a`) || !strings.Contains(got, `\r\n`) || !strings.Contains(got, `\u009b`) {
		t.Fatalf("SafeTerminal(%q)=%q", raw, got)
	}
	if SafeTerminal("normal-utf8-✓") != "normal-utf8-✓" {
		t.Fatal("SafeTerminal modified printable string")
	}
}

func TestRedactURLAndError(t *testing.T) {
	raw := "https://user:pass@api.example.test/v1/items?filter=a;b&api_key=SECRET&q=%zz#frag"
	got := RedactURL(raw)
	for _, secret := range []string{"user", "pass", "SECRET", "a;b", "%zz", "frag"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactURL leaked %q in %q", secret, got)
		}
	}
	if !strings.HasPrefix(got, "https://api.example.test/v1/items?") {
		t.Fatalf("RedactURL=%q", got)
	}
	for _, key := range []string{"api_key", "filter", "q"} {
		if !strings.Contains(got, key) {
			t.Fatalf("RedactURL dropped key %q: %q", key, got)
		}
	}

	uerr := &url.Error{Op: "Get", URL: raw, Err: errors.New("boom")}
	redactedErr := RedactURLError(uerr)
	if strings.Contains(redactedErr.Error(), "SECRET") {
		t.Fatalf("RedactURLError leaked secret: %v", redactedErr)
	}
}

func TestRedactURLRedactsTokenPathSegments(t *testing.T) {
	got := RedactURL("https://example.test/v1/items/123/reset/a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4/users/alice@example.com")
	for _, secret := range []string{"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4", "alice@example.com"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactURL leaked %q in %q", secret, got)
		}
	}
	want := "https://example.test/v1/items/123/reset/REDACTED/users/REDACTED"
	if got != want {
		t.Fatalf("RedactURL=%q want=%q", got, want)
	}

	// Ordinary camelCase / versioned path names must remain readable.
	for _, seg := range []string{"oauth2Callback", "v2Endpoints", "sha256Hash", "base64Encode", "iso8601Date", "authentication_methods"} {
		u := "https://example.test/api/" + seg
		if got := RedactURL(u); got != u {
			t.Fatalf("RedactURL over-redacted %q -> %q", u, got)
		}
	}
	// Real high-entropy / mixed tokens and UUIDs must still be redacted.
	for _, seg := range []string{
		"a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4",
		"Xk9fQ2LmP0aZ",
		"alice@example.com",
		"550e8400-e29b-41d4-a716-446655440000",
		"eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
	} {
		u := "https://example.test/api/" + seg
		if got := RedactURL(u); got != "https://example.test/api/REDACTED" {
			t.Fatalf("RedactURL failed to redact %q -> %q", u, got)
		}
	}
}

func TestRedactParameterEvidence(t *testing.T) {
	orig := []ParameterResult{{
		Name:     "debug",
		Location: LocationQuery,
		Evidence: []Difference{
			{Kind: "json_value_changed", Path: "$.token", Before: "s:old", After: "s:tok_secret"},
			{Kind: "json_path_added", Path: "$.secret_num", After: "n:987654321012"},
			{Kind: "json_path_removed", Path: "$.removed", Before: "s:gone"},
			{Kind: "json_value_changed", Path: "$.flag", Before: "b:false", After: "b:true"},
			{Kind: "json_path_added", Path: "$.empty", After: "null"},
			{Kind: "json_value_changed", Path: "$.items.__len", Before: "1", After: "2"},
			{Kind: "status", Before: "200", After: "403"},
			{Kind: "content_type", Before: "text/plain", After: "application/json"},
		},
		ValueProfile: []ValueObservation{{
			Value:          "true",
			ValueKind:      "string",
			Status:         200,
			Classification: "behavioral_change",
			Evidence: []Difference{
				{Kind: "json_path_added", Path: "$.profile_token", After: "s:prof_secret"},
				{Kind: "json_path_added", Path: "$.profile_num", After: "n:42"},
			},
		}},
	}}

	redacted := RedactParameterEvidence(orig)
	if orig[0].Evidence[0].After != "s:tok_secret" {
		t.Fatal("RedactParameterEvidence must not mutate original slice")
	}
	ev := redacted[0].Evidence
	if ev[0].Before != "s:[redacted]" || ev[0].After != "s:[redacted]" || ev[0].Path != "$.token" {
		t.Fatalf("unexpected ev[0]=%+v", ev[0])
	}
	if ev[1].After != "n:[redacted]" || ev[1].Kind != "json_path_added" {
		t.Fatalf("unexpected ev[1]=%+v", ev[1])
	}
	if ev[2].Before != "s:[redacted]" {
		t.Fatalf("unexpected ev[2]=%+v", ev[2])
	}
	if ev[3].Before != "b:false" || ev[3].After != "b:true" {
		t.Fatalf("boolean should be preserved: %+v", ev[3])
	}
	if ev[4].After != "null" {
		t.Fatalf("null should be preserved: %+v", ev[4])
	}
	if ev[5].Before != "1" || ev[5].After != "2" {
		t.Fatalf("array length should be preserved: %+v", ev[5])
	}
	if ev[6].Before != "200" || ev[6].After != "403" || ev[7].After != "application/json" {
		t.Fatalf("non-JSON evidence should be preserved: %+v %+v", ev[6], ev[7])
	}
	vpEv := redacted[0].ValueProfile[0].Evidence
	if vpEv[0].After != "s:[redacted]" || vpEv[1].After != "n:[redacted]" {
		t.Fatalf("ValueProfile evidence not redacted: %+v", vpEv)
	}
}

func TestRedactParameterEvidenceRedactsSensitiveJSONKeys(t *testing.T) {
	const tok = "a1b2c3d4e5f6a1b2c3d4e5f6a1b2c3d4"
	orig := []ParameterResult{{
		Name:     "debug",
		Location: LocationQuery,
		Evidence: []Difference{
			{Kind: "json_path_added", Path: "$.sessions." + tok, After: "s:active"},
			{Kind: "json_value_changed", Path: "$.users['alice@example.com'].role", Before: "s:user", After: "s:admin"},
			{Kind: "json_path_added", Path: "$.items[0].sessions." + tok + ".oauth2Callback", After: "b:true"},
			{Kind: "json_value_changed", Path: "$.sessions.__keys", Before: "ok", After: "ok," + tok + ",oauth2Callback"},
		},
	}}

	redacted := RedactParameterEvidence(orig)
	ev := redacted[0].Evidence
	if ev[0].Path != "$.sessions['[redacted]']" || ev[0].After != "s:[redacted]" {
		t.Fatalf("ev[0]=%+v", ev[0])
	}
	if ev[1].Path != "$.users['[redacted]'].role" || ev[1].Before != "s:[redacted]" || ev[1].After != "s:[redacted]" {
		t.Fatalf("ev[1]=%+v", ev[1])
	}
	if ev[2].Path != "$.items[0].sessions['[redacted]'].oauth2Callback" || ev[2].After != "b:true" {
		t.Fatalf("ev[2]=%+v", ev[2])
	}
	if ev[3].Path != "$.sessions.__keys" || ev[3].Before != "ok" || ev[3].After != "ok,[redacted],oauth2Callback" {
		t.Fatalf("ev[3]=%+v", ev[3])
	}
}

func TestRedactInconclusiveCandidates(t *testing.T) {
	orig := []InconclusiveCandidate{
		{Name: "alice@example.com", Location: LocationJSON, JSONPath: "$.users['alice@example.com']", Stage: "discovery", Reason: "json_flatten_budget_exceeded"},
		{Name: "limit", Location: LocationJSON, JSONPath: "$.filters.limit", Stage: "value_aware", Reason: "json_flatten_budget_exceeded"},
	}
	got := RedactInconclusiveCandidates(orig)
	if orig[0].Name != "alice@example.com" {
		t.Fatal("RedactInconclusiveCandidates must not mutate original slice")
	}
	if got[0].Name != "[redacted]" || got[0].JSONPath != "$.users['[redacted]']" {
		t.Fatalf("sensitive item not redacted: %+v", got[0])
	}
	if got[1].Name != "limit" || got[1].JSONPath != "$.filters.limit" {
		t.Fatalf("ordinary item over-redacted: %+v", got[1])
	}
}

func TestRequestMayChangeState(t *testing.T) {
	safe := []RequestTemplate{
		{Method: http.MethodGet, URL: "https://example.test/x", Headers: http.Header{}},
		{Method: http.MethodGet, URL: "https://example.test/x", Headers: http.Header{"X-HTTP-Method-Override": []string{"GET"}}},
		{Method: http.MethodHead, URL: "https://example.test/x", Headers: http.Header{}},
		{Method: http.MethodOptions, URL: "https://example.test/x", Headers: http.Header{}},
	}
	for _, tmpl := range safe {
		if unsafe, reason := RequestMayChangeState(tmpl); unsafe {
			t.Fatalf("expected safe for %+v, got unsafe (%s)", tmpl, reason)
		}
	}

	unsafeCases := []RequestTemplate{
		{Method: http.MethodPost, URL: "https://example.test/x", Headers: http.Header{}},
		{Method: http.MethodGet, URL: "https://example.test/x", Headers: http.Header{"X-HTTP-Method-Override": []string{"DELETE"}}},
		{Method: http.MethodGet, URL: "https://example.test/x", Headers: http.Header{"X-HTTP-Method": []string{"POST"}}},
		{Method: http.MethodGet, URL: "https://example.test/x", Headers: http.Header{"X-Method-Override": []string{"PATCH"}}},
		{Method: http.MethodGet, URL: "https://example.test/x?_method=DELETE", Headers: http.Header{}},
		{Method: http.MethodGet, URL: "https://example.test/x?bad=%zz&_method=DELETE", Headers: http.Header{}},
		{
			Method:  http.MethodGet,
			URL:     "https://example.test/x",
			Headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded"}},
			Body:    []byte("_method=PUT&a=1"),
		},
	}
	for _, tmpl := range unsafeCases {
		if unsafe, _ := RequestMayChangeState(tmpl); !unsafe {
			t.Fatalf("expected unsafe for %+v", tmpl)
		}
	}
}
