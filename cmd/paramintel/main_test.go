package main

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tobiasGuta/ParamIntel/internal/model"
)

func TestVersion(t *testing.T) {
	if version != "0.11.2" {
		t.Fatalf("version=%q want=0.11.2", version)
	}
}

func TestDefaultAIProviderTimeout(t *testing.T) {
	if defaultAIProviderTimeout != 2*time.Minute {
		t.Fatalf("defaultAIProviderTimeout=%v want=2m", defaultAIProviderTimeout)
	}
}

func TestParseLocations(t *testing.T) {
	got, err := parseLocations("json, query,json")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"json", "query"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("locations=%v want=%v", got, want)
	}
	if _, err := parseLocations("headers"); err == nil {
		t.Fatal("expected invalid location error")
	}
}

func TestMethodMayChangeState(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		if methodMayChangeState(method) {
			t.Fatalf("%s should be treated as non-state-changing", method)
		}
	}
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE"} {
		if !methodMayChangeState(method) {
			t.Fatalf("%s should require explicit opt-in", method)
		}
	}
}

func TestValidateDelay(t *testing.T) {
	for _, delay := range []time.Duration{0, time.Millisecond, time.Second} {
		if err := validateDelay(delay); err != nil {
			t.Fatalf("delay=%v error=%v", delay, err)
		}
	}
	if err := validateDelay(-time.Millisecond); err == nil {
		t.Fatal("expected negative delay validation error")
	}
}

func TestValidateAIOptions(t *testing.T) {
	if err := validateAIOptions(false, false, 0, 0, 0, 0); err != nil {
		t.Fatalf("disabled advisor should ignore AI-only values: %v", err)
	}
	if err := validateAIOptions(true, false, 12, 0, 0, 20*time.Second); err != nil {
		t.Fatalf("valid AI options rejected: %v", err)
	}
	for _, budget := range []int{0, -1, 51} {
		if err := validateAIOptions(true, false, budget, 0, 0, time.Second); err == nil {
			t.Fatalf("budget=%d should be rejected", budget)
		}
	}
	if err := validateAIOptions(true, false, 1, 0, 0, 0); err == nil {
		t.Fatal("zero AI timeout should be rejected")
	}
	if err := validateAIOptions(false, true, 0, 4, 8, time.Second); err != nil {
		t.Fatalf("valid semantic value advisor options rejected: %v", err)
	}
	for _, valueBudget := range []int{0, 13} {
		if err := validateAIOptions(false, true, 0, valueBudget, 8, time.Second); err == nil {
			t.Fatalf("value budget=%d should be rejected", valueBudget)
		}
	}
	for _, candidateBudget := range []int{0, 51} {
		if err := validateAIOptions(false, true, 0, 4, candidateBudget, time.Second); err == nil {
			t.Fatalf("value candidate budget=%d should be rejected", candidateBudget)
		}
	}
}

func TestValidateJSONScaffoldOptions(t *testing.T) {
	if err := validateJSONScaffoldOptions(false, ""); err != nil {
		t.Fatalf("disabled scaffolding should not require context: %v", err)
	}
	if err := validateJSONScaffoldOptions(true, "context.json"); err != nil {
		t.Fatalf("valid scaffold options rejected: %v", err)
	}
	if err := validateJSONScaffoldOptions(true, "  "); err == nil {
		t.Fatal("enabled scaffolding without -context-response must fail closed")
	}
}

func TestCLIBackoffDoesNotWriteNormalReport(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "2")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "request.txt")
	outputPath := filepath.Join(tmp, "findings.json")
	raw := "GET " + srv.URL + " HTTP/1.1\r\nHost: " + target.Host + "\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", ".", "-request", requestPath, "-baseline", "3", "-output", outputPath)
	combined, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected CLI failure, output:\n%s", combined)
	}
	text := string(combined)
	if !strings.Contains(text, "rate limit detected") || !strings.Contains(text, "response was not used as discovery evidence") {
		t.Fatalf("missing rate-limit evidence diagnostic:\n%s", text)
	}
	if _, statErr := os.Stat(outputPath); !os.IsNotExist(statErr) {
		t.Fatalf("normal findings report must not be written after backoff; stat error=%v", statErr)
	}
}

func TestValidateScanOptions(t *testing.T) {
	if err := validateScanOptions("https", 3, 64, 3, 3, 0.60, 15*time.Second); err != nil {
		t.Fatalf("valid options rejected: %v", err)
	}
	if err := validateScanOptions("ftp", 3, 64, 3, 3, 0.60, time.Second); err == nil {
		t.Fatal("expected scheme error")
	}
	if err := validateScanOptions("http", 1, 64, 3, 3, 0.60, time.Second); err == nil {
		t.Fatal("expected baseline error")
	}
	if err := validateScanOptions("http", 3, 0, 3, 3, 0.60, time.Second); err == nil {
		t.Fatal("expected chunk error")
	}
	if err := validateScanOptions("http", 3, 64, 1, 3, 0.60, time.Second); err == nil {
		t.Fatal("expected trials error")
	}
	if err := validateScanOptions("http", 3, 64, 3, 0, 0.60, time.Second); err == nil {
		t.Fatal("expected json-depth error")
	}
	for _, mc := range []float64{0, -0.5, 1.01, math.NaN(), math.Inf(1)} {
		if err := validateScanOptions("http", 3, 64, 3, 3, mc, time.Second); err == nil {
			t.Fatalf("expected min-confidence error for %v", mc)
		}
	}
	if err := validateScanOptions("http", 3, 64, 3, 3, 0.60, 0); err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestBuildAITransportIgnoresAmbientProxy(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:8080")
	rt, err := buildAITransport("")
	if err != nil {
		t.Fatal(err)
	}
	tr, ok := rt.(*http.Transport)
	if !ok {
		t.Fatalf("unexpected transport type %T", rt)
	}
	if tr.Proxy != nil {
		t.Fatal("AI transport must not inherit ambient proxy by default")
	}
	if _, err := buildAITransport("http://127.0.0.1:8081"); err != nil {
		t.Fatalf("valid -ai-proxy rejected: %v", err)
	}
	if _, err := buildAITransport("ftp://127.0.0.1:8081"); err == nil {
		t.Fatal("invalid -ai-proxy scheme accepted")
	}
	if _, err := buildTargetTransport("http://127.0.0.1:8080", 0); err != nil {
		t.Fatalf("valid -proxy rejected: %v", err)
	}
	if _, err := buildTargetTransport("not-a-proxy", 0); err == nil {
		t.Fatal("invalid -proxy accepted")
	}
}

func TestCLIReportRedactsTargetQueryAndCountsRequests(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "request.txt")
	outputPath := filepath.Join(tmp, "report.json")
	raw := "GET /api/items?api_key=TOPSECRET&page=2 HTTP/1.1\r\nHost: " + target.Host + "\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", ".",
		"-request", requestPath,
		"-scheme", "http",
		"-locations", "query",
		"-baseline", "3",
		"-trials", "2",
		"-characterize=false",
		"-value-aware=false",
		"-output", outputPath,
	)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("CLI failed: %v\n%s", err, combined)
	}
	rawReport, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	var report model.ScanReport
	if err := json.Unmarshal(rawReport, &report); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(report.Target, "TOPSECRET") {
		t.Fatalf("report target leaked query secret: %q", report.Target)
	}
	if report.RequestsTotal < 4 {
		t.Fatalf("expected RequestsTotal >= 4, got %d", report.RequestsTotal)
	}
}

func TestCLIReportRedactsResponseValuesByDefaultAndAllowsOptIn(t *testing.T) {
	const fakeToken = "tok_live_9f8e7d6c5b4a3210"
	const fakeNum = "987654"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("debug") {
			_, _ = w.Write([]byte(`{"ok":true,"token":"` + fakeToken + `","secret_num":` + fakeNum + `}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "request.txt")
	raw := "GET /api/items HTTP/1.1\r\nHost: " + target.Host + "\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	// Default run: values must be redacted.
	defaultOut := filepath.Join(tmp, "default.json")
	cmd := exec.Command("go", "run", ".",
		"-request", requestPath,
		"-scheme", "http",
		"-locations", "query",
		"-baseline", "3",
		"-trials", "2",
		"-characterize=true",
		"-value-aware=false",
		"-output", defaultOut,
	)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("default CLI failed: %v\n%s", err, combined)
	}
	defaultBytes, err := os.ReadFile(defaultOut)
	if err != nil {
		t.Fatal(err)
	}
	defaultText := string(defaultBytes)
	if strings.Contains(defaultText, fakeToken) || strings.Contains(defaultText, fakeNum) {
		t.Fatalf("default report leaked raw response values:\n%s", defaultText)
	}
	if !strings.Contains(defaultText, "s:[redacted]") || !strings.Contains(defaultText, "n:[redacted]") {
		t.Fatalf("expected redacted markers in default report:\n%s", defaultText)
	}

	// Opt-in run with -include-values: raw values included.
	optInOut := filepath.Join(tmp, "optin.json")
	cmd = exec.Command("go", "run", ".",
		"-request", requestPath,
		"-scheme", "http",
		"-locations", "query",
		"-baseline", "3",
		"-trials", "2",
		"-characterize=true",
		"-value-aware=false",
		"-include-values",
		"-output", optInOut,
	)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("opt-in CLI failed: %v\n%s", err, combined)
	}
	optInBytes, err := os.ReadFile(optInOut)
	if err != nil {
		t.Fatal(err)
	}
	optInText := string(optInBytes)
	if !strings.Contains(optInText, fakeToken) || !strings.Contains(optInText, fakeNum) {
		t.Fatalf("expected raw response values with -include-values:\n%s", optInText)
	}
}

func TestCLIRejectsMethodOverrideHeaderWithoutOptIn(t *testing.T) {
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "override.txt")
	raw := "GET /api/items HTTP/1.1\r\nHost: 127.0.0.1:1\r\nX-HTTP-Method-Override: DELETE\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", ".", "-request", requestPath, "-scheme", "http")
	combined, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected CLI to reject method override header, output:\n%s", combined)
	}
	if !strings.Contains(string(combined), "X-HTTP-Method-Override=DELETE") || !strings.Contains(string(combined), "-allow-state-changing") {
		t.Fatalf("unexpected error output:\n%s", combined)
	}
}

func TestCLIReportRecordsInconclusiveCandidatesAndRequests(t *testing.T) {
	bigKey := strings.Repeat("k", 64<<10)
	oversizedJSON := `{"` + bigKey + `":[` + strings.Repeat("1,", 499) + `1]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("page") || r.URL.Query().Get("limit") == "10" {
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

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "request.txt")
	outputPath := filepath.Join(tmp, "report.json")
	raw := "GET /api/items HTTP/1.1\r\nHost: " + target.Host + "\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", ".",
		"-request", requestPath,
		"-scheme", "http",
		"-locations", "query",
		"-baseline", "3",
		"-trials", "2",
		"-chunk", "16",
		"-characterize=false",
		"-value-aware=true",
		"-value-aware-budget", "64",
		"-output", outputPath,
	)
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("CLI failed: %v\n%s", err, combined)
	}
	rawReport, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	var report model.ScanReport
	if err := json.Unmarshal(rawReport, &report); err != nil {
		t.Fatalf("decode report: %v\n%s", err, rawReport)
	}
	if len(report.Parameters) != 1 || report.Parameters[0].Name != "debug" {
		t.Fatalf("expected debug parameter, got: %+v", report.Parameters)
	}
	var sawPageDiscovery, sawLimitValueAware bool
	for _, item := range report.InconclusiveCandidates {
		if item.Name == "page" && item.Stage == "discovery" {
			sawPageDiscovery = true
		}
		if item.Name == "limit" && item.Stage == "value_aware" {
			sawLimitValueAware = true
		}
	}
	if !sawPageDiscovery || !sawLimitValueAware {
		t.Fatalf("missing expected inconclusive candidates: %+v", report.InconclusiveCandidates)
	}
	if report.ValueAware == nil {
		t.Fatal("missing value_aware summary")
	}
	if report.ValueAware.InconclusiveRequests <= 0 {
		t.Fatalf("expected inconclusive_requests > 0, got: %+v", report.ValueAware)
	}
	sum := report.ValueAware.VerifiedRequests +
		report.ValueAware.MissRequests +
		report.ValueAware.InconclusiveRequests +
		report.ValueAware.BudgetExhaustedRequests
	if sum != report.ValueAware.RequestsUsed {
		t.Fatalf("request accounting mismatch: sum=%d requests_used=%d summary=%+v", sum, report.ValueAware.RequestsUsed, report.ValueAware)
	}
}

func TestCLIWritesIncompletePartialReportOnLateRateLimit(t *testing.T) {
	var previewCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("preview") {
			// Let initial group screening and narrowing succeed so debug finishes
			// verifying first, then rate-limit during preview's verification phase.
			if previewCalls.Add(1) >= 3 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate limited"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"preview_enabled":true}`))
			return
		}
		if r.URL.Query().Has("debug") {
			_, _ = w.Write([]byte(`{"ok":true,"debug_enabled":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "request.txt")
	wordlistPath := filepath.Join(tmp, "words.txt")
	outputPath := filepath.Join(tmp, "partial.json")
	raw := "GET /api/items HTTP/1.1\r\nHost: " + target.Host + "\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wordlistPath, []byte("debug\npreview\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", ".",
		"-request", requestPath,
		"-wordlist", wordlistPath,
		"-scheme", "http",
		"-locations", "query",
		"-baseline", "3",
		"-trials", "2",
		"-chunk", "2",
		"-characterize=false",
		"-value-aware=false",
		"-output", outputPath,
	)
	combined, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit on late 429, output:\n%s", combined)
	}
	rawReport, readErr := os.ReadFile(outputPath)
	if readErr != nil {
		t.Fatalf("expected partial report at %s: %v\noutput:\n%s", outputPath, readErr, combined)
	}
	var report model.ScanReport
	if err := json.Unmarshal(rawReport, &report); err != nil {
		t.Fatalf("decode partial report: %v\n%s", err, rawReport)
	}
	if !report.Incomplete || !strings.Contains(report.Error, "rate limit detected") {
		t.Fatalf("expected incomplete=true with rate-limit error: %+v", report)
	}
	if len(report.Parameters) != 1 || report.Parameters[0].Name != "debug" {
		t.Fatalf("expected partial verified parameter [debug], got: %+v", report.Parameters)
	}
}

func TestCLIWritesIncompletePartialReportWhenCharacterizationRateLimited(t *testing.T) {
	var debugCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Has("debug") {
			// group (1) + verify trials=2 (2,3) succeed; characterization probe (4) hits 429.
			if debugCalls.Add(1) >= 4 {
				w.Header().Set("Retry-After", "2")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":"rate limited"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"debug_enabled":true}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	requestPath := filepath.Join(tmp, "request.txt")
	wordlistPath := filepath.Join(tmp, "words.txt")
	outputPath := filepath.Join(tmp, "partial-char.json")
	raw := "GET /api/items HTTP/1.1\r\nHost: " + target.Host + "\r\n\r\n"
	if err := os.WriteFile(requestPath, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wordlistPath, []byte("debug\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "run", ".",
		"-request", requestPath,
		"-wordlist", wordlistPath,
		"-scheme", "http",
		"-locations", "query",
		"-baseline", "3",
		"-trials", "2",
		"-chunk", "1",
		"-characterize=true",
		"-value-aware=false",
		"-output", outputPath,
	)
	combined, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("expected non-zero exit on characterization 429, output:\n%s", combined)
	}
	rawReport, readErr := os.ReadFile(outputPath)
	if readErr != nil {
		t.Fatalf("expected partial report at %s: %v\noutput:\n%s", outputPath, readErr, combined)
	}
	var report model.ScanReport
	if err := json.Unmarshal(rawReport, &report); err != nil {
		t.Fatalf("decode partial report: %v\n%s", err, rawReport)
	}
	if !report.Incomplete || !strings.Contains(report.Error, "rate limit detected") {
		t.Fatalf("expected incomplete=true with rate-limit error: %+v", report)
	}
	if len(report.Parameters) != 1 || report.Parameters[0].Name != "debug" {
		t.Fatalf("expected partial verified parameter [debug], got: %+v", report.Parameters)
	}
}
