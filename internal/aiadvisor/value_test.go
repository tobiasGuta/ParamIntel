package aiadvisor

import (
	"context"
	"errors"
	"testing"

	"github.com/tobiasGuta/ParamIntel/internal/model"
)

type valueTestProvider struct{}

func (valueTestProvider) Name() string  { return "test" }
func (valueTestProvider) Model() string { return "test-model" }
func (valueTestProvider) Suggest(context.Context, Input, int) ([]Suggestion, error) {
	return nil, nil
}
func (valueTestProvider) SuggestValues(context.Context, ValueInput, int) ([]ValueSuggestion, error) {
	return []ValueSuggestion{
		{Value: "internal", Kind: "string", Reason: "visibility state", Priority: 95},
		{Value: "true", Kind: "boolean", Reason: "typed JSON flag", Priority: 90},
		{Value: "internal", Kind: "string", Reason: "duplicate", Priority: 80},
		{Value: "ignored", Kind: "object", Reason: "unsupported", Priority: 70},
	}, nil
}

func TestGenerateValuesAdmitsBoundedTypedHypotheses(t *testing.T) {
	input := ValueInput{
		Candidate:      ValueCandidate{Name: "visibility", Location: model.LocationJSON, JSONParent: "$"},
		ExcludedValues: []ValueIdentity{{Kind: "string", Raw: "public"}},
	}
	result, err := GenerateValues(context.Background(), valueTestProvider{}, input, 4)
	if err != nil {
		t.Fatal(err)
	}
	if result.SuggestedCount != 4 || result.AcceptedCount != 2 {
		t.Fatalf("result=%+v", result)
	}
	if result.Values[0] != model.StringValue("internal") {
		t.Fatalf("first=%+v", result.Values[0])
	}
	if result.Values[1] != model.BoolValue(true) {
		t.Fatalf("second=%+v", result.Values[1])
	}
}

func TestValueSuggestionsDoNotRepeatDeterministicValues(t *testing.T) {
	input := ValueInput{
		Candidate:      ValueCandidate{Name: "mode", Location: model.LocationQuery},
		ExcludedValues: []ValueIdentity{{Kind: "string", Raw: "internal"}},
	}
	values, audit := evaluateValueSuggestions(input, []ValueSuggestion{
		{Value: "internal", Kind: "string", Priority: 100},
		{Value: "preview", Kind: "boolean", Priority: 90},
	}, 4)
	if len(values) != 1 || values[0] != model.StringValue("preview") {
		t.Fatalf("values=%+v", values)
	}
	if audit[0].RejectionReason != "deterministic_value" {
		t.Fatalf("audit=%+v", audit)
	}
	if audit[1].Kind != "string" {
		t.Fatalf("query/form values must normalize to strings: %+v", audit[1])
	}
}

func TestJSONValueValidationRejectsUnsafeKindsAndInvalidTypedValues(t *testing.T) {
	input := ValueInput{Candidate: ValueCandidate{Name: "mode", Location: model.LocationJSON}}
	values, audit := evaluateValueSuggestions(input, []ValueSuggestion{
		{Value: "yes", Kind: "boolean", Priority: 100},
		{Value: "1.5", Kind: "integer", Priority: 90},
		{Value: "{}", Kind: "object", Priority: 80},
	}, 4)
	if len(values) != 0 {
		t.Fatalf("values=%+v", values)
	}
	want := []string{"invalid_boolean", "invalid_integer", "unsupported_kind"}
	for i, reason := range want {
		if audit[i].RejectionReason != reason {
			t.Fatalf("audit[%d]=%+v want=%s", i, audit[i], reason)
		}
	}
}

func TestSemanticStringAllowlistRejectsPayloadSyntax(t *testing.T) {
	input := ValueInput{Candidate: ValueCandidate{Name: "mode", Location: model.LocationQuery}}
	values, audit := evaluateValueSuggestions(input, []ValueSuggestion{
		{Value: "../admin", Kind: "string", Priority: 100},
		{Value: "<script>", Kind: "string", Priority: 90},
		{Value: "internal", Kind: "string", Priority: 80},
	}, 4)
	if len(values) != 1 || values[0] != model.StringValue("internal") {
		t.Fatalf("values=%+v", values)
	}
	if audit[0].RejectionReason != "unsafe_string" || audit[1].RejectionReason != "unsafe_string" {
		t.Fatalf("audit=%+v", audit)
	}
}

type failIfCalledValueProvider struct{ t *testing.T }

func (failIfCalledValueProvider) Name() string  { return "fail-if-called" }
func (failIfCalledValueProvider) Model() string { return "fake" }
func (failIfCalledValueProvider) Suggest(context.Context, Input, int) ([]Suggestion, error) {
	return nil, nil
}
func (p failIfCalledValueProvider) SuggestValues(_ context.Context, input ValueInput, _ int) ([]ValueSuggestion, error) {
	p.t.Fatalf("SuggestValues must not be called for unsafe candidate: %+v", input.Candidate)
	return nil, nil
}

func TestSafeForProvider(t *testing.T) {
	if !SafeForProvider("visibility", "$") {
		t.Fatal("expected safe root candidate")
	}
	if !SafeForProvider("include_deleted", "$.filters.options") {
		t.Fatal("expected safe nested candidate")
	}
	for _, tc := range []struct {
		name, parent string
	}{
		{"alice@example.com", "$"},
		{"role", "$.users['alice@example.com']"},
		{"ab12cd34ef56ab12cd34ef56ab12cd34", "$"},
		{"role", "invalid-path"},
	} {
		if SafeForProvider(tc.name, tc.parent) {
			t.Fatalf("expected SafeForProvider(%q, %q)=false", tc.name, tc.parent)
		}
	}
}

func TestGenerateValuesRejectsUnsafeCandidateBeforeProviderCall(t *testing.T) {
	provider := failIfCalledValueProvider{t: t}
	for _, cand := range []ValueCandidate{
		{Name: "alice@example.com", Location: model.LocationQuery},
		{Name: "role", Location: model.LocationJSON, JSONParent: "$.users['alice@example.com']"},
	} {
		_, err := GenerateValues(context.Background(), provider, ValueInput{Candidate: cand}, 4)
		if !errors.Is(err, ErrUnsafeProviderCandidate) {
			t.Fatalf("candidate=%+v err=%v want ErrUnsafeProviderCandidate", cand, err)
		}
	}
}

func TestSemanticStringRejectsDestructiveVerbs(t *testing.T) {
	input := ValueInput{Candidate: ValueCandidate{Name: "action", Location: model.LocationQuery}}
	bad := []string{"delete_all", "deleteAll", "purge", "wipe", "destroy", "truncate", "drop_table", "revoke", "reset_all", "DELETEAll", "forceDELETE", "deleteall", "clearall", "cancel", "disable"}
	good := []string{"internal", "deleted", "disabled", "canceled", "cancelled", "archived", "public", "format"}

	var suggestions []ValueSuggestion
	for _, v := range bad {
		suggestions = append(suggestions, ValueSuggestion{Value: v, Kind: "string", Priority: 100})
	}
	for _, v := range good {
		suggestions = append(suggestions, ValueSuggestion{Value: v, Kind: "string", Priority: 50})
	}
	values, audit := evaluateValueSuggestions(input, suggestions, 20)
	if len(values) != len(good) {
		t.Fatalf("admitted=%v want=%v (audit=%+v)", values, good, audit)
	}
	badSet := map[string]bool{}
	for _, v := range bad {
		badSet[v] = true
	}
	for _, rec := range audit {
		if badSet[rec.Value] && rec.RejectionReason != "destructive_value" {
			t.Fatalf("expected destructive_value rejection for %q, got %+v", rec.Value, rec)
		}
	}
}
