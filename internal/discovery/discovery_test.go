package discovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tobiasGuta/ParamIntel/internal/baseline"
	"github.com/tobiasGuta/ParamIntel/internal/model"
)

func TestScanFindsSemanticHiddenQueryParameter(t *testing.T) {
	var n int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("organization_id") {
			fmt.Fprintf(w, `{"request_id":%q,"data":[],"organization":{"visible":true}}`, fmt.Sprintf("r%d", n))
			return
		}
		fmt.Fprintf(w, `{"request_id":%q,"data":[]}`, fmt.Sprintf("r%d", n))
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "GET", URL: srv.URL + "/api", Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 4, Trials: 3, MinConfidence: .60}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"debug", "organization_id", "preview", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Name != "organization_id" || results[0].Location != model.LocationQuery {
		t.Fatalf("results=%+v", results)
	}
	if results[0].CandidateChanged != 3 || results[0].RandomControlChanged != 0 {
		t.Fatalf("unexpected verification: %+v", results[0])
	}
}

func TestNegativeControlRejectsAnyUnknownQueryParameterNoise(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if len(r.URL.Query()) > 0 {
			fmt.Fprint(w, `{"data":[],"query_seen":true}`)
			return
		}
		fmt.Fprint(w, `{"data":[]}`)
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "GET", URL: srv.URL, Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 2, Trials: 3, MinConfidence: .60}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"admin", "debug"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("generic unknown-param behavior should be rejected: %+v", results)
	}
}

func TestGraphQLStyleQueryParameterStatusChange(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("query") {
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "Syntax Error")
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, "Query not present")
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "GET", URL: srv.URL + "/api", Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 5)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 4, Trials: 3, MinConfidence: .60}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"admin", "debug", "query", "format"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results=%+v", results)
	}
	r := results[0]
	if r.Name != "query" || float64(r.Confidence) != 1.0 || r.ConfidenceLabel != "high" {
		t.Fatalf("result=%+v", r)
	}
	if r.CandidateChanged != 3 || r.RandomControlChanged != 0 {
		t.Fatalf("unexpected verification: %+v", r)
	}
}

func TestScanFindsFormBodyParameter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := readForm(t, r)
		if body.Has("debug") {
			fmt.Fprint(w, `{"ok":true,"debug_seen":true}`)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "POST", URL: srv.URL + "/search", Headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded"}}, Body: []byte("q=test")}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 3, Trials: 3, MinConfidence: .60, Characterize: true}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"unused", "debug", "preview"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results=%+v", results)
	}
	r := results[0]
	if r.Name != "debug" || r.Location != model.LocationForm {
		t.Fatalf("result=%+v", r)
	}
	if r.RandomControlChanged != 0 || len(r.ValueProfile) != 4 {
		t.Fatalf("characterization=%+v", r)
	}
	if r.InferredType != "boolean" {
		t.Fatalf("inferred type=%q", r.InferredType)
	}
}

func TestScanFindsRootJSONParameterAndInfersBoolean(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		v, ok := body["include_deleted"]
		if !ok {
			fmt.Fprint(w, `{"ok":true}`)
			return
		}
		b, ok := v.(bool)
		if !ok {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"include_deleted must be boolean"}`)
			return
		}
		fmt.Fprintf(w, `{"ok":true,"include_deleted":%t}`, b)
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "POST", URL: srv.URL + "/api", Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(`{"q":"test"}`)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 3, Trials: 3, MinConfidence: .60, Characterize: true}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"unused", "include_deleted", "preview"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results=%+v", results)
	}
	r := results[0]
	if r.Location != model.LocationJSON || r.JSONPath != "$.include_deleted" {
		t.Fatalf("result=%+v", r)
	}
	if r.InferredType != "boolean" || r.TypeConfidence == nil || float64(*r.TypeConfidence) < .95 {
		t.Fatalf("type=%+v", r)
	}
	if len(r.ValueProfile) != 4 {
		t.Fatalf("profile=%+v", r.ValueProfile)
	}
	seenTyped, seenValidation := false, false
	for _, obs := range r.ValueProfile {
		if obs.ValueKind == "boolean" && obs.Classification == "behavioral_change" {
			seenTyped = true
		}
		if obs.ValueKind == "string" && obs.Classification == "validation_error" {
			seenValidation = true
		}
	}
	if !seenTyped || !seenValidation {
		t.Fatalf("profile=%+v", r.ValueProfile)
	}
}

func TestScanFindsNestedJSONParameterAndInfersInteger(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", 400)
			return
		}
		filters, _ := body["filters"].(map[string]any)
		if filters == nil {
			fmt.Fprint(w, `{"count":20}`)
			return
		}
		v, ok := filters["limit"]
		if !ok {
			fmt.Fprint(w, `{"count":20}`)
			return
		}
		n, ok := v.(float64)
		if !ok {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"limit must be an integer"}`)
			return
		}
		fmt.Fprintf(w, `{"count":%d}`, int(n))
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "POST", URL: srv.URL + "/api/search", Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(`{"filters":{"status":"active"}}`)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 2, Trials: 3, MinConfidence: .60, Characterize: true, MaxJSONDepth: 3}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"limit", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("results=%+v", results)
	}
	r := results[0]
	if r.JSONPath != "$.filters.limit" || r.Location != model.LocationJSON {
		t.Fatalf("result=%+v", r)
	}
	if r.InferredType != "integer" || r.TypeConfidence == nil || float64(*r.TypeConfidence) < .95 {
		t.Fatalf("type=%+v", r)
	}
	if len(r.ValueProfile) != 4 {
		t.Fatalf("profile=%+v", r.ValueProfile)
	}
}

func TestNegativeControlRejectsAnyUnknownJSONFieldNoise(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if len(body) > 1 {
			fmt.Fprint(w, `{"extra":true}`)
			return
		}
		fmt.Fprint(w, `{"extra":false}`)
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "POST", URL: srv.URL, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: []byte(`{"q":"x"}`)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{Locations: []string{model.LocationJSON}, ChunkSize: 2, Trials: 3, MinConfidence: .60}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"admin", "debug"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("generic JSON-key behavior should be rejected: %+v", results)
	}
}

func TestVerboseRejectionExplainsNegativeControl(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()) > 0 {
			fmt.Fprint(w, "query-present")
			return
		}
		fmt.Fprint(w, "baseline")
	}))
	defer srv.Close()
	tmpl := model.RequestTemplate{Method: "GET", URL: srv.URL, Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	var log string
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 2, Trials: 3, MinConfidence: .60, Verbose: true, Logf: func(format string, args ...any) { log += fmt.Sprintf(format, args...) }}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"admin", "debug"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("expected no results: %+v", results)
	}
	if !strings.Contains(log, "rejected: random negative control reproduced candidate behavior") {
		t.Fatalf("missing rejection diagnostic:\n%s", log)
	}
	if !strings.Contains(log, "confidence:") || !strings.Contains(log, "LOW") {
		t.Fatalf("missing confidence diagnostic:\n%s", log)
	}
}

func readForm(t *testing.T, r *http.Request) url.Values {
	t.Helper()
	if err := r.ParseForm(); err != nil {
		t.Fatal(err)
	}
	return r.PostForm
}

func TestScanSkipsExistingQueryAndJSONParameters(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/items" {
			if r.URL.Query().Get("page") != "2" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":"page altered"}`)
				return
			}
			fmt.Fprint(w, `{"items":[]}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["admin"] != false {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"admin altered"}`)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	qtmpl := model.RequestTemplate{Method: "GET", URL: srv.URL + "/items?page=2", Headers: make(http.Header)}
	qp, err := baseline.Build(context.Background(), srv.Client(), qtmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 4, Trials: 3, MinConfidence: .60}}
	qres, err := e.Scan(context.Background(), qtmpl, qp, []string{"page", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(qres) != 0 {
		t.Fatalf("existing query parameter should not be reported: %+v", qres)
	}

	jtmpl := model.RequestTemplate{
		Method:  "POST",
		URL:     srv.URL + "/profile",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"name":"x","admin":false}`),
	}
	jp, err := baseline.Build(context.Background(), srv.Client(), jtmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	jres, err := e.Scan(context.Background(), jtmpl, jp, []string{"admin", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(jres) != 0 {
		t.Fatalf("existing JSON parameter should not be reported: %+v", jres)
	}
}

func TestScanHandlesDottedJSONParentKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		meta, _ := body["meta.data"].(map[string]any)
		if meta != nil {
			if _, ok := meta["debug"]; ok {
				fmt.Fprint(w, `{"debug_seen":true}`)
				return
			}
		}
		fmt.Fprint(w, `{"debug_seen":false}`)
	}))
	defer srv.Close()

	tmpl := model.RequestTemplate{
		Method:  "POST",
		URL:     srv.URL + "/api",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"meta.data":{"x":1}}`),
	}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{Locations: []string{model.LocationJSON}, ChunkSize: 4, Trials: 2, MinConfidence: .60}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"debug", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].JSONPath != "$['meta.data'].debug" {
		t.Fatalf("results=%+v", results)
	}
}

func TestPreflightControlPreventsRequestAmplification(t *testing.T) {
	probes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.Query()) > 0 {
			probes++
			fmt.Fprint(w, "changed")
			return
		}
		fmt.Fprint(w, "baseline")
	}))
	defer srv.Close()

	tmpl := model.RequestTemplate{Method: "GET", URL: srv.URL, Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	words := make([]string, 50)
	for i := range words {
		words[i] = fmt.Sprintf("p%d", i)
	}
	e := Engine{Client: srv.Client(), Config: Config{ChunkSize: 8, Trials: 3, MinConfidence: .60, PreflightControl: true}}
	results, err := e.Scan(context.Background(), tmpl, p, words)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 0 {
		t.Fatalf("expected 0 results: %+v", results)
	}
	if probes != 1 {
		t.Fatalf("expected 1 pre-flight probe, got %d", probes)
	}
}

func TestOversizedProbeJSONSplitsGroupAndPreservesOtherFindings(t *testing.T) {
	bigKey := strings.Repeat("k", 64<<10)
	oversizedJSON := `{"` + bigKey + `":[` + strings.Repeat("1,", 499) + `1]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("limit") {
			_, _ = w.Write([]byte(oversizedJSON))
			return
		}
		if r.URL.Query().Has("debug") {
			_, _ = w.Write([]byte(`{"ok":true,"debug_enabled":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tmpl := model.RequestTemplate{Method: http.MethodGet, URL: srv.URL + "/api", Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}

	var warnings string
	var inconclusive []model.InconclusiveCandidate
	e := Engine{Client: srv.Client(), Config: Config{
		Locations:            []string{model.LocationQuery},
		ChunkSize:            8,
		Trials:               3,
		MinConfidence:        0.60,
		Characterize:         false,
		ValueAware:           false,
		Warnf:                func(format string, args ...any) { warnings += fmt.Sprintf(format, args...) },
		InconclusiveObserver: func(item model.InconclusiveCandidate) { inconclusive = append(inconclusive, item) },
	}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"unused1", "limit", "unused2", "debug", "unused3"})
	if err != nil {
		t.Fatalf("oversized probe response must not abort scan: %v", err)
	}
	if len(results) != 1 || results[0].Name != "debug" || float64(results[0].Confidence) != 1.0 {
		t.Fatalf("expected debug verified with 1.00 confidence, got: %+v", results)
	}
	if !strings.Contains(warnings, "limit") || !strings.Contains(warnings, "inconclusive") {
		t.Fatalf("expected warning marking limit inconclusive, got: %q", warnings)
	}
	if len(inconclusive) != 1 || inconclusive[0].Name != "limit" || inconclusive[0].Stage != "discovery" || inconclusive[0].Reason != "json_flatten_budget_exceeded" {
		t.Fatalf("unexpected inconclusive observer items: %+v", inconclusive)
	}
}

func TestOversizedJSONInCharacterizeAndValueAwareMarksInconclusive(t *testing.T) {
	bigKey := strings.Repeat("k", 64<<10)
	oversizedJSON := `{"` + bigKey + `":[` + strings.Repeat("1,", 499) + `1]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("limit") == "10" {
			_, _ = w.Write([]byte(oversizedJSON))
			return
		}
		if r.URL.Query().Has("debug") {
			if r.URL.Query().Get("debug") == "false" {
				_, _ = w.Write([]byte(oversizedJSON))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"debug_enabled":true}`))
			return
		}
		if r.URL.Query().Get("format") == "json" {
			_, _ = w.Write([]byte(`{"ok":true,"format":"json"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	tmpl := model.RequestTemplate{Method: http.MethodGet, URL: srv.URL + "/api", Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}

	var audits []model.RescueCandidateAudit
	var inconclusive []model.InconclusiveCandidate
	var warnings string
	e := Engine{Client: srv.Client(), Config: Config{
		Locations:            []string{model.LocationQuery},
		ChunkSize:            8,
		Trials:               3,
		MinConfidence:        0.60,
		Characterize:         true,
		ValueAware:           true,
		ValueAwareBudget:     32,
		Warnf:                func(format string, args ...any) { warnings += fmt.Sprintf(format, args...) },
		RescueAuditObserver:  func(a model.RescueCandidateAudit) { audits = append(audits, a) },
		InconclusiveObserver: func(item model.InconclusiveCandidate) { inconclusive = append(inconclusive, item) },
	}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"debug", "limit", "format"})
	if err != nil {
		t.Fatalf("oversized characterize/rescue response must not abort scan: %v", err)
	}

	found := map[string]model.ParameterResult{}
	for _, r := range results {
		found[r.Name] = r
	}
	debugRes, ok := found["debug"]
	if !ok {
		t.Fatalf("expected debug finding, got: %+v", results)
	}
	sawInconclusiveObs := false
	for _, obs := range debugRes.ValueProfile {
		if obs.Value == "false" && obs.Classification == "inconclusive" {
			sawInconclusiveObs = true
		}
	}
	if !sawInconclusiveObs {
		t.Fatalf("expected inconclusive observation for debug=false, got: %+v", debugRes.ValueProfile)
	}
	if _, ok := found["format"]; !ok {
		t.Fatalf("expected format finding after limit hit budget in value-aware rescue, got: %+v", results)
	}
	sawInconclusiveAudit := false
	for _, a := range audits {
		if a.Name == "limit" && a.Outcome == "inconclusive" {
			sawInconclusiveAudit = true
		}
	}
	if !sawInconclusiveAudit {
		t.Fatalf("expected inconclusive rescue audit for limit, got: %+v", audits)
	}
	sawCharInconclusive, sawRescueInconclusive := false, false
	for _, item := range inconclusive {
		if item.Name == "debug" && item.Stage == "characterization" && item.Reason == "json_flatten_budget_exceeded" {
			sawCharInconclusive = true
		}
		if item.Name == "limit" && item.Stage == "value_aware" && item.Reason == "json_flatten_budget_exceeded" {
			sawRescueInconclusive = true
		}
	}
	if !sawCharInconclusive || !sawRescueInconclusive {
		t.Fatalf("expected characterization and value_aware inconclusive entries, got: %+v", inconclusive)
	}
	if !strings.Contains(warnings, "inconclusive") {
		t.Fatalf("expected inconclusive warning, got: %q", warnings)
	}
}

func TestScanReturnsPartialVerifiedResultsOnLateRateLimit(t *testing.T) {
	var previewCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("preview") {
			// Let initial group screening and narrowing succeed so debug finishes
			// verifying first, then rate-limit during preview's verification phase.
			if previewCalls.Add(1) >= 3 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = fmt.Fprint(w, `{"error":"rate limited"}`)
				return
			}
			_, _ = fmt.Fprint(w, `{"ok":true,"preview_enabled":true}`)
			return
		}
		if r.URL.Query().Has("debug") {
			_, _ = fmt.Fprint(w, `{"ok":true,"debug_enabled":true}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	tmpl := model.RequestTemplate{Method: http.MethodGet, URL: srv.URL + "/api", Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{
		Locations:     []string{model.LocationQuery},
		ChunkSize:     2,
		Trials:        2,
		MinConfidence: 0.60,
		Characterize:  false,
		ValueAware:    false,
	}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"debug", "preview"})
	var backoff *baseline.BackoffError
	if !errors.As(err, &backoff) {
		t.Fatalf("expected BackoffError, got %T %v", err, err)
	}
	if len(results) != 1 || results[0].Name != "debug" {
		t.Fatalf("expected partial verified result [debug], got: %+v", results)
	}
}

func TestBaselineAndJSONProbesUseSameJSONEncoding(t *testing.T) {
	var baselineBodies []string
	var callNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		if callNum.Add(1) <= 3 {
			baselineBodies = append(baselineBodies, string(body))
		}
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		if _, ok := parsed["debug"]; ok {
			_, _ = fmt.Fprint(w, `{"encoding":"canonical","debug_enabled":true}`)
			return
		}
		if string(body) == `{"a":3,"z":1}` || (parsed["a"] == float64(3) && parsed["z"] == float64(1)) {
			_, _ = fmt.Fprint(w, `{"encoding":"canonical"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"encoding":"raw_diff"}`)
	}))
	defer srv.Close()

	locations := []string{model.LocationJSON}
	tmpl := model.RequestTemplate{
		Method:  http.MethodPost,
		URL:     srv.URL + "/api",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte("{\n  \"z\": 1,\n  \"a\": 2,\n  \"a\": 3\n}"),
	}
	tmpl.CanonicalJSON = TestsJSON(tmpl, locations, 3)
	if !tmpl.CanonicalJSON {
		t.Fatal("expected TestsJSON to return true for json location")
	}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(baselineBodies) != 3 {
		t.Fatalf("expected 3 baseline bodies, got %d", len(baselineBodies))
	}
	for i, got := range baselineBodies {
		if got != `{"a":3,"z":1}` {
			t.Fatalf("baseline body[%d]=%q want canonical %q", i, got, `{"a":3,"z":1}`)
		}
	}
	e := Engine{Client: srv.Client(), Config: Config{
		Locations:        locations,
		ChunkSize:        2,
		Trials:           2,
		MinConfidence:    0.60,
		PreflightControl: true,
		Characterize:     false,
		ValueAware:       false,
	}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"debug", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Name != "debug" {
		t.Fatalf("expected debug finding, got: %+v", results)
	}
}

func TestQueryOnlyScanPreservesOriginalJSONBodyBytes(t *testing.T) {
	rawBody := "{\n  \"z\": 1,\n  \"a\": 2\n}"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, _ := io.ReadAll(r.Body)
		if string(body) != rawBody {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = fmt.Fprintf(w, `{"error":"body signature mismatch","got":%q}`, string(body))
			return
		}
		if r.URL.Query().Has("debug") {
			_, _ = fmt.Fprint(w, `{"ok":true,"debug_enabled":true}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	locations := []string{model.LocationQuery}
	tmpl := model.RequestTemplate{
		Method:  http.MethodPost,
		URL:     srv.URL + "/api",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(rawBody),
	}
	tmpl.CanonicalJSON = TestsJSON(tmpl, locations, 3)
	if tmpl.CanonicalJSON {
		t.Fatal("expected TestsJSON to return false for query-only scan")
	}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	e := Engine{Client: srv.Client(), Config: Config{
		Locations:     locations,
		ChunkSize:     2,
		Trials:        2,
		MinConfidence: 0.60,
		Characterize:  false,
		ValueAware:    false,
	}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"debug", "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Name != "debug" {
		t.Fatalf("expected debug finding with untouched raw JSON body, got: %+v", results)
	}
}

func TestTruncatedProbeResponseSplitsGroupAndMarksInconclusive(t *testing.T) {
	truncatedBody := strings.Repeat("x", baseline.MaxResponseBodyBytes+16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("limit") {
			_, _ = io.WriteString(w, truncatedBody)
			return
		}
		if r.URL.Query().Has("debug") {
			_, _ = fmt.Fprint(w, `{"ok":true,"debug_enabled":true}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer srv.Close()

	tmpl := model.RequestTemplate{Method: http.MethodGet, URL: srv.URL + "/api", Headers: make(http.Header)}
	p, err := baseline.Build(context.Background(), srv.Client(), tmpl, 3)
	if err != nil {
		t.Fatal(err)
	}
	var inconclusive []model.InconclusiveCandidate
	e := Engine{Client: srv.Client(), Config: Config{
		Locations:            []string{model.LocationQuery},
		ChunkSize:            8,
		Trials:               2,
		MinConfidence:        0.60,
		Characterize:         false,
		ValueAware:           false,
		InconclusiveObserver: func(item model.InconclusiveCandidate) { inconclusive = append(inconclusive, item) },
	}}
	results, err := e.Scan(context.Background(), tmpl, p, []string{"unused1", "limit", "debug", "unused2"})
	if err != nil {
		t.Fatalf("truncated probe response must not abort scan: %v", err)
	}
	if len(results) != 1 || results[0].Name != "debug" {
		t.Fatalf("expected debug verified, got: %+v", results)
	}
	if len(inconclusive) != 1 || inconclusive[0].Name != "limit" || inconclusive[0].Stage != "discovery" || inconclusive[0].Reason != "response_body_truncated" {
		t.Fatalf("unexpected inconclusive entries: %+v", inconclusive)
	}
}
