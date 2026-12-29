package main

import (
	"context"
	"fmt"

	"github.com/tobiasGuta/ParamIntel/internal/aiadvisor"
	"github.com/tobiasGuta/ParamIntel/internal/discovery"
	"github.com/tobiasGuta/ParamIntel/internal/model"
)

const (
	aiContextBaselineResponse = "baseline_response"
	aiContextExplicitOverride = "ai_context_response"
)

// selectAIContext reuses an already-collected baseline response by default.
// An explicit -ai-context-response file wins when present. This selection does
// not perform target I/O; callers pass in data they have already collected or
// read locally.
func selectAIContext(snapshot model.Snapshot, override []byte, hasOverride bool) ([]byte, string) {
	if hasOverride {
		return override, aiContextExplicitOverride
	}
	return snapshot.Body, aiContextBaselineResponse
}

func buildSemanticValueAdvisor(
	aiProvider aiadvisor.Provider,
	advisorInput aiadvisor.Input,
	aiContextRaw []byte,
	aiValueBudget, aiValueCandidateBudget int,
	allowWordlist, verbose bool,
	aiValueSummary *model.AIValueAdvisorSummary,
	builtinNames []string,
) discovery.SemanticValueAdvisor {
	builtinSet := make(map[string]struct{}, len(builtinNames))
	for _, name := range builtinNames {
		builtinSet[name] = struct{}{}
	}
	remainingCandidates := aiValueCandidateBudget
	return func(ctx context.Context, candidate model.Candidate, deterministic []model.ProbeValue) (discovery.SemanticValueAdvice, error) {
		if !allowWordlist && len(candidate.Sources) == 0 {
			if _, isBuiltin := builtinSet[candidate.Name]; !isBuiltin {
				return discovery.SemanticValueAdvice{}, nil
			}
		}
		if !aiadvisor.SafeForProvider(candidate.Name, candidate.JSONParent) {
			return discovery.SemanticValueAdvice{}, nil
		}
		if remainingCandidates <= 0 {
			return discovery.SemanticValueAdvice{}, nil
		}
		remainingCandidates--
		excluded := make([]aiadvisor.ValueIdentity, 0, len(deterministic))
		for _, value := range deterministic {
			excluded = append(excluded, aiadvisor.ValueIdentity{Kind: value.Kind, Raw: value.Raw})
		}
		valueCandidate := aiadvisor.ValueCandidate{
			Name:       candidate.Name,
			Location:   candidate.Location,
			JSONParent: candidate.JSONParent,
		}
		valueInput := aiadvisor.ValueInput{
			Application:    advisorInput,
			Candidate:      valueCandidate,
			SemanticHints:  aiadvisor.BuildSemanticValueHints(aiContextRaw, valueCandidate, 12),
			ExcludedValues: excluded,
		}
		result, err := aiadvisor.GenerateValues(ctx, aiProvider, valueInput, aiValueBudget)
		if err != nil {
			return discovery.SemanticValueAdvice{}, err
		}
		if aiValueSummary != nil {
			aiValueSummary.CandidateQueries++
			aiValueSummary.SuggestedValues += result.SuggestedCount
			aiValueSummary.AcceptedValues += result.AcceptedCount
		}
		if verbose {
			fmt.Printf("[*] AI Semantic Value Advisor: %s (%s)\n", model.SafeTerminal(candidate.Name), model.SafeTerminal(candidate.Location))
			fmt.Printf("    local relevance: %d\n", aiadvisor.ValueCandidateRelevance(advisorInput, valueCandidate))
			fmt.Printf("    semantic hints: %d\n", len(valueInput.SemanticHints))
			fmt.Printf("    suggested values: %d\n", result.SuggestedCount)
			fmt.Printf("    accepted value hypotheses: %d\n", result.AcceptedCount)
			for _, item := range result.Audit {
				fmt.Printf("    value hypothesis: %q kind=%s priority=%d admission=%s", item.Value, model.SafeTerminal(item.Kind), item.Priority, model.SafeTerminal(item.Admission))
				if item.RejectionReason != "" {
					fmt.Printf(" rejection=%s", model.SafeTerminal(item.RejectionReason))
				}
				fmt.Printf("\n")
			}
		}
		return discovery.SemanticValueAdvice{Values: result.Values, Queried: true}, nil
	}
}
