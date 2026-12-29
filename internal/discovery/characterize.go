package discovery

import (
	"context"

	cmp "github.com/tobiasGuta/ParamIntel/internal/compare"
	"github.com/tobiasGuta/ParamIntel/internal/model"
	"github.com/tobiasGuta/ParamIntel/internal/semantics"
)

func (e Engine) characterize(ctx context.Context, tmpl model.RequestTemplate, p model.BaselineProfile, candidate model.Candidate, result *model.ParameterResult) error {
	probeToken, err := token()
	if err != nil {
		return err
	}
	generic, err := e.sendProbe(ctx, tmpl, p, []model.Mutation{e.mutation(candidate, model.StringValue(probeToken))})
	var guess semantics.TypeGuess
	if err != nil {
		if reason, ok := inconclusiveProbeReason(err); ok {
			e.warnInconclusiveProbe(candidate, "characterization", reason)
		} else {
			return err
		}
	} else {
		guess = semantics.InferFromResponse(generic.Body)
	}
	if guess.Name == "" {
		guess = semantics.GuessFromName(candidate.Name)
	}
	if guess.Name != "" {
		setType(result, guess)
	}

	for _, value := range semantics.ProfileValues(candidate.Name, candidate.Location) {
		s, err := e.sendProbe(ctx, tmpl, p, []model.Mutation{e.mutation(candidate, value)})
		if err != nil {
			if reason, ok := inconclusiveProbeReason(err); ok {
				e.warnInconclusiveProbe(candidate, "characterization", reason)
				result.ValueProfile = append(result.ValueProfile, model.ValueObservation{
					Value: value.Raw, ValueKind: value.Kind,
					Classification: "inconclusive",
				})
				continue
			}
			return err
		}
		comparison := cmp.AgainstBaseline(p, s)
		classification := "baseline_like"
		if hint := semantics.InferFromResponse(s.Body); hint.Name != "" {
			classification = "validation_error"
			if result.TypeConfidence == nil || float64(*result.TypeConfidence) < hint.Confidence {
				setType(result, hint)
			}
		} else if comparison.Meaningful {
			classification = "behavioral_change"
		}
		result.ValueProfile = append(result.ValueProfile, model.ValueObservation{
			Value: value.Raw, ValueKind: value.Kind, Status: s.StatusCode,
			Classification: classification, Evidence: comparison.Differences,
		})
	}
	return nil
}

func setType(result *model.ParameterResult, guess semantics.TypeGuess) {
	result.InferredType = guess.Name
	score := model.ConfidenceScore(guess.Confidence)
	result.TypeConfidence = &score
	result.TypeEvidence = guess.Evidence
}
