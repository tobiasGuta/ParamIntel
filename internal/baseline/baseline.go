package baseline

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	cmp "github.com/tobiasGuta/ParamIntel/internal/compare"
	"github.com/tobiasGuta/ParamIntel/internal/model"
	"github.com/tobiasGuta/ParamIntel/internal/mutate"
)

const (
	BackoffKindRateLimit     = "rate_limit"
	BackoffKindServerBackoff = "server_backoff"
	MaxResponseBodyBytes     = 4 << 20
	maxRetryAfterSeconds     = int64(365 * 24 * time.Hour / time.Second)
)

var ErrResponseBodyTooLarge = errors.New("response body exceeded 4 MiB limit and was truncated")

// BackoffError marks a response that must not be used as discovery evidence.
// Callers can use errors.As to distinguish this condition from transport or
// parsing failures without string matching.
type BackoffError struct {
	StatusCode      int
	Kind            string
	RetryAfterRaw   string
	RetryAfter      time.Duration
	RetryAt         time.Time
	RetryAfterValid bool
}

func (e *BackoffError) Error() string {
	prefix := "rate limit detected"
	if e.Kind == BackoffKindServerBackoff {
		prefix = "server requested backoff"
	}
	if e.RetryAfterValid {
		if e.RetryAfterRaw != "" {
			return fmt.Sprintf("%s: HTTP %d (Retry-After: %s); response was not used as discovery evidence", prefix, e.StatusCode, e.RetryAfterRaw)
		}
		return fmt.Sprintf("%s: HTTP %d; response was not used as discovery evidence", prefix, e.StatusCode)
	}
	if e.RetryAfterRaw != "" {
		return fmt.Sprintf("%s: HTTP %d (unparsed Retry-After: %q); response was not used as discovery evidence", prefix, e.StatusCode, e.RetryAfterRaw)
	}
	return fmt.Sprintf("%s: HTTP %d; response was not used as discovery evidence", prefix, e.StatusCode)
}

func Build(ctx context.Context, client *http.Client, tmpl model.RequestTemplate, samples int) (model.BaselineProfile, error) {
	profile, _, err := BuildWithSnapshot(ctx, client, tmpl, samples)
	return profile, err
}

// BuildWithSnapshot performs the same baseline sampling as Build and also
// returns one already-collected baseline snapshot. The snapshot is intended for
// callers that need response context without issuing another target request.
// It does not alter baseline evidence or sampling behavior.
func BuildWithSnapshot(ctx context.Context, client *http.Client, tmpl model.RequestTemplate, samples int) (model.BaselineProfile, model.Snapshot, error) {
	if samples < 2 {
		samples = 3
	}
	shots := make([]model.Snapshot, 0, samples)
	for i := 0; i < samples; i++ {
		s, err := SendMutations(ctx, client, tmpl, nil)
		if err != nil {
			return model.BaselineProfile{}, model.Snapshot{}, fmt.Errorf("baseline request %d: %w", i+1, err)
		}
		if s.Truncated {
			return model.BaselineProfile{}, model.Snapshot{}, fmt.Errorf("baseline request %d: %w", i+1, ErrResponseBodyTooLarge)
		}
		shots = append(shots, s)
	}
	return cmp.BuildBaseline(shots), shots[0], nil
}

// Send preserves the v0.1 query-only helper for callers and tests.
func Send(ctx context.Context, client *http.Client, tmpl model.RequestTemplate, query map[string]string) (model.Snapshot, error) {
	mutations := make([]model.Mutation, 0, len(query))
	for k, v := range query {
		mutations = append(mutations, model.Mutation{Candidate: model.Candidate{Name: k, Location: model.LocationQuery}, Value: model.StringValue(v)})
	}
	return SendMutations(ctx, client, tmpl, mutations)
}

func SendMutations(ctx context.Context, client *http.Client, tmpl model.RequestTemplate, mutations []model.Mutation) (model.Snapshot, error) {
	mutated, err := mutate.Apply(tmpl, mutations)
	if err != nil {
		return model.Snapshot{}, err
	}
	req, err := http.NewRequestWithContext(ctx, mutated.Method, mutated.URL, strings.NewReader(string(mutated.Body)))
	if err != nil {
		return model.Snapshot{}, model.RedactURLError(err)
	}
	req.Header = mutated.Headers.Clone()
	// A raw Burp/mobile capture may contain an explicit Accept-Encoding value
	// such as "gzip, deflate, br". Replaying that header verbatim disables Go's
	// transparent gzip negotiation/decompression and can leave ParamIntel
	// comparing encoded bytes instead of the decoded response body. Response
	// compression is transport metadata rather than parameter-test semantics, so
	// remove the captured value and let the configured HTTP transport negotiate
	// a representation it can decode safely.
	req.Header.Del("Accept-Encoding")
	resp, err := client.Do(req)
	if err != nil {
		return model.Snapshot{}, model.RedactURLError(err)
	}
	defer resp.Body.Close()
	if err := classifyBackoff(resp, time.Now()); err != nil {
		return model.Snapshot{}, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBodyBytes+1))
	if err != nil {
		return model.Snapshot{}, err
	}
	if len(body) > MaxResponseBodyBytes {
		return model.Snapshot{
			StatusCode: resp.StatusCode,
			Headers:    resp.Header.Clone(),
			Body:       body[:MaxResponseBodyBytes],
			Truncated:  true,
		}, nil
	}
	snap, err := cmp.SnapshotChecked(resp.StatusCode, resp.Header.Clone(), body)
	if err != nil {
		return model.Snapshot{}, err
	}
	return snap, nil
}

func classifyBackoff(resp *http.Response, now time.Time) error {
	raw := strings.TrimSpace(resp.Header.Get("Retry-After"))
	delay, retryAt, valid := parseRetryAfter(raw, now)

	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		return &BackoffError{
			StatusCode:      resp.StatusCode,
			Kind:            BackoffKindRateLimit,
			RetryAfterRaw:   raw,
			RetryAfter:      delay,
			RetryAt:         retryAt,
			RetryAfterValid: valid,
		}
	case http.StatusServiceUnavailable:
		if raw == "" || !valid {
			return nil
		}
		return &BackoffError{
			StatusCode:      resp.StatusCode,
			Kind:            BackoffKindServerBackoff,
			RetryAfterRaw:   raw,
			RetryAfter:      delay,
			RetryAt:         retryAt,
			RetryAfterValid: true,
		}
	default:
		return nil
	}
}

func parseRetryAfter(raw string, now time.Time) (time.Duration, time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, time.Time{}, false
	}
	if seconds, err := strconv.ParseInt(raw, 10, 64); err == nil {
		if seconds < 0 {
			return 0, time.Time{}, false
		}
		if seconds > maxRetryAfterSeconds {
			seconds = maxRetryAfterSeconds
		}
		delay := time.Duration(seconds) * time.Second
		return delay, now.Add(delay), true
	}
	retryAt, err := http.ParseTime(raw)
	if err != nil {
		return 0, time.Time{}, false
	}
	delay := retryAt.Sub(now)
	if delay < 0 {
		delay = 0
	}
	return delay, retryAt, true
}
