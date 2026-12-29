package model

import (
	"encoding/json"
	"errors"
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
