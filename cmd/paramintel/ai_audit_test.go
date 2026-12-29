package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tobiasGuta/ParamIntel/internal/aiadvisor"
	"github.com/tobiasGuta/ParamIntel/internal/model"
)

func TestAIAdvisorSummaryTracksAdmissionAndVerification(t *testing.T) {
	result := aiadvisor.Result{
		Provider:       "gemini",
		Model:          "gemini-test",
		SuggestedCount: 2,
		AcceptedCount:  1,
		Audit: []aiadvisor.SuggestionAudit{
			{Name: "include_archived", Location: "query", Priority: 90, Reason: "archive state", Admission: aiadvisor.AdmissionAdmitted},
			{Name: "bad name!", Location: "query", Priority: 80, Admission: aiadvisor.AdmissionRejected, RejectionReason: "invalid_name"},
		},
	}
	summary := buildAIAdvisorSummary(result)
	if summary.TestedCandidates != 1 || summary.RejectedCandidates != 1 || summary.VerifiedCandidates != 0 {
		t.Fatalf("initial summary=%+v", summary)
	}

	params := []model.ParameterResult{{
		Name:                 "include_archived",
		Location:             model.LocationQuery,
		CandidateSources:     []model.CandidateSource{{Source: aiadvisor.SourceAISemanticHypothesis}},
		Confidence:           model.ConfidenceScore(1),
		CandidateChanged:     3,
		CandidateTrials:      3,
		RandomControlChanged: 0,
		RandomControlTrials:  3,
	}}
	finalizeAIAdvisorSummary(summary, params)
	if summary.VerifiedCandidates != 1 {
		t.Fatalf("verified=%d", summary.VerifiedCandidates)
	}
	audit := summary.CandidateAudit[0]
	if !audit.Verified || audit.DiscoveryOutcome != "verified" {
		t.Fatalf("audit=%+v", audit)
	}
	if audit.Confidence == nil || float64(*audit.Confidence) != 1 {
		t.Fatalf("confidence=%v", audit.Confidence)
	}
	if audit.CandidateChanged == nil || *audit.CandidateChanged != 3 || audit.RandomControlChanged == nil || *audit.RandomControlChanged != 0 {
		t.Fatalf("verification counts=%+v", audit)
	}
	if summary.CandidateAudit[1].Tested || summary.CandidateAudit[1].DiscoveryOutcome != "locally_rejected" {
		t.Fatalf("rejected audit=%+v", summary.CandidateAudit[1])
	}

	encoded, err := json.Marshal(summary)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"random_control_changed":0`) {
		t.Fatalf("zero control count must remain explicit: %s", encoded)
	}
}

func TestAIAdvisorSummaryDoesNotClaimGenericFindingAsAI(t *testing.T) {
	result := aiadvisor.Result{
		Provider:       "gemini",
		Model:          "gemini-test",
		SuggestedCount: 1,
		AcceptedCount:  1,
		Audit: []aiadvisor.SuggestionAudit{{
			Name: "debug", Location: "query", Priority: 70, Admission: aiadvisor.AdmissionAdmitted,
		}},
	}
	summary := buildAIAdvisorSummary(result)
	finalizeAIAdvisorSummary(summary, []model.ParameterResult{{
		Name:       "debug",
		Location:   model.LocationQuery,
		Confidence: model.ConfidenceScore(1),
	}})
	if summary.VerifiedCandidates != 0 || summary.CandidateAudit[0].Verified {
		t.Fatalf("generic result was incorrectly attributed to AI: %+v", summary)
	}
}

func TestAIAdvisorSummaryMatchesJSONParent(t *testing.T) {
	result := aiadvisor.Result{
		Provider:       "gemini",
		Model:          "gemini-test",
		SuggestedCount: 1,
		AcceptedCount:  1,
		Audit: []aiadvisor.SuggestionAudit{{
			Name: "include_deleted", Location: "json", JSONParent: "$.options", Priority: 90, Admission: aiadvisor.AdmissionAdmitted,
		}},
	}
	summary := buildAIAdvisorSummary(result)
	finalizeAIAdvisorSummary(summary, []model.ParameterResult{{
		Name:             "include_deleted",
		Location:         model.LocationJSON,
		JSONPath:         "$.other.include_deleted",
		CandidateSources: []model.CandidateSource{{Source: aiadvisor.SourceAISemanticHypothesis}},
		Confidence:       model.ConfidenceScore(1),
	}})
	if summary.VerifiedCandidates != 0 {
		t.Fatalf("wrong JSON placement matched: %+v", summary)
	}
}

type recordingValueProvider struct {
	called []aiadvisor.ValueCandidate
}

func (r *recordingValueProvider) Name() string  { return "recording" }
func (r *recordingValueProvider) Model() string { return "fake" }
func (r *recordingValueProvider) Suggest(context.Context, aiadvisor.Input, int) ([]aiadvisor.Suggestion, error) {
	return nil, nil
}
func (r *recordingValueProvider) SuggestValues(_ context.Context, input aiadvisor.ValueInput, _ int) ([]aiadvisor.ValueSuggestion, error) {
	r.called = append(r.called, input.Candidate)
	return []aiadvisor.ValueSuggestion{{Value: "internal", Kind: "string", Reason: "test", Priority: 90}}, nil
}

func TestSemanticValueAdvisorSkipsUnsafeAndPrivateWordlistCandidates(t *testing.T) {
	provider := &recordingValueProvider{}
	summary := &model.AIValueAdvisorSummary{}
	builtins := []string{"status"}
	advisor := buildSemanticValueAdvisor(provider, aiadvisor.Input{}, nil, 4, 2, false, false, summary, builtins)

	cases := []model.Candidate{
		{Name: "alice@example.com", Location: model.LocationQuery, Sources: []model.CandidateSource{{Source: "context"}}},
		{Name: "role", Location: model.LocationJSON, JSONParent: "$.users['alice@example.com']", Sources: []model.CandidateSource{{Source: "context"}}},
		{Name: "custom_secret_param", Location: model.LocationQuery}, // private wordlist-only
		{Name: "status", Location: model.LocationQuery},              // built-in
		{Name: "visibility", Location: model.LocationQuery, Sources: []model.CandidateSource{{Source: "context"}}},
	}
	for _, c := range cases {
		if _, err := advisor(context.Background(), c, nil); err != nil {
			t.Fatalf("advisor(%+v) err=%v", c, err)
		}
	}
	if len(provider.called) != 2 || provider.called[0].Name != "status" || provider.called[1].Name != "visibility" {
		t.Fatalf("unexpected provider calls: %+v", provider.called)
	}
	if summary.CandidateQueries != 2 {
		t.Fatalf("summary.CandidateQueries=%d want=2", summary.CandidateQueries)
	}

	// With allowWordlist=true, safe wordlist-only names are queried, but unsafe names remain blocked.
	allowProvider := &recordingValueProvider{}
	allowAdvisor := buildSemanticValueAdvisor(allowProvider, aiadvisor.Input{}, nil, 4, 4, true, false, nil, builtins)
	for _, c := range []model.Candidate{
		{Name: "alice@example.com", Location: model.LocationQuery},
		{Name: "custom_secret_param", Location: model.LocationQuery},
	} {
		if _, err := allowAdvisor(context.Background(), c, nil); err != nil {
			t.Fatalf("allowAdvisor(%+v) err=%v", c, err)
		}
	}
	if len(allowProvider.called) != 1 || allowProvider.called[0].Name != "custom_secret_param" {
		t.Fatalf("unexpected allowWordlist calls: %+v", allowProvider.called)
	}
}
