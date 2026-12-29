package discovery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/tobiasGuta/ParamIntel/internal/baseline"
	"github.com/tobiasGuta/ParamIntel/internal/compare"
	"github.com/tobiasGuta/ParamIntel/internal/model"
	"github.com/tobiasGuta/ParamIntel/internal/semantics"
)

type SemanticValueAdvice struct {
	Values  []model.ProbeValue
	Queried bool
}

type SemanticValueAdvisor func(ctx context.Context, candidate model.Candidate, deterministic []model.ProbeValue) (SemanticValueAdvice, error)
type SemanticValuePriority func(candidate model.Candidate) int
type RescuePlanObserver func(eligibleCandidates, budget int)
type RescueAuditObserver func(model.RescueCandidateAudit)
type InconclusiveObserver func(model.InconclusiveCandidate)

type Config struct {
	// ExpectedBaselineStatus is the operator-declared initial HTTP status.
	// A stable expected 2xx enables bounded authentication-like status
	// rechecks during discovery; zero leaves legacy behavior unchanged.
	ExpectedBaselineStatus int
	ChunkSize              int
	Trials                 int
	MinConfidence          float64
	Verbose                bool
	Logf                   func(format string, args ...any)
	Warnf                  func(format string, args ...any)
	PreflightControl       bool
	Locations              []string
	MaxJSONDepth           int
	Characterize           bool
	ValueAware             bool
	ValueAwareBudget       int
	EvidenceGuidedRescue   bool
	SemanticValueAdvisor   SemanticValueAdvisor
	SemanticValuePriority  SemanticValuePriority
	RescuePlanObserver     RescuePlanObserver
	RescueAuditObserver    RescueAuditObserver
	InconclusiveObserver   InconclusiveObserver
	JSONScaffold           bool
}

type Engine struct {
	Client      *http.Client
	Config      Config
	driftBudget *driftRecheckBudget
}

func (e Engine) Scan(ctx context.Context, tmpl model.RequestTemplate, profile model.BaselineProfile, words []string) ([]model.ParameterResult, error) {
	return e.ScanWithCandidates(ctx, tmpl, profile, words, nil)
}

// ScanWithCandidates preserves the v0.2/v0.3 discovery/verifier pipeline while
// allowing high-signal, exact candidate placements to be tested first and an
// optional bounded value-aware rescue pass to recover clean semantic misses.
func (e Engine) ScanWithCandidates(ctx context.Context, tmpl model.RequestTemplate, profile model.BaselineProfile, words []string, seeded []model.Candidate) ([]model.ParameterResult, error) {
	cfg := e.Config
	if cfg.ChunkSize <= 0 {
		cfg.ChunkSize = 64
	}
	if cfg.Trials <= 0 {
		cfg.Trials = 3
	}
	if cfg.MinConfidence <= 0 {
		cfg.MinConfidence = .60
	}
	if cfg.MaxJSONDepth <= 0 {
		cfg.MaxJSONDepth = 3
	}
	if cfg.ValueAwareBudget < 0 {
		cfg.ValueAwareBudget = 0
	}

	admittedSeeds := make([]model.Candidate, 0, len(seeded))
	for _, seed := range seeded {
		if seed.RequiresJSONScaffold() && !cfg.JSONScaffold {
			continue
		}
		admittedSeeds = append(admittedSeeds, seed)
	}

	targets, err := buildTargetsWithSeeds(tmpl, words, cfg.Locations, cfg.MaxJSONDepth, admittedSeeds)
	if err != nil {
		return nil, err
	}
	groups := groupTargets(targets, cfg.ChunkSize)
	if cfg.ExpectedBaselineStatus >= 200 && cfg.ExpectedBaselineStatus <= 299 &&
		profile.StatusStable && profile.StatusCode == cfg.ExpectedBaselineStatus {
		e.driftBudget = &driftRecheckBudget{remaining: driftMaxRecheckRequests}
	}
	rescueExcluded := map[string]struct{}{}
	if cfg.PreflightControl && len(targets) > 0 {
		noisy := map[string]bool{}
		for _, loc := range targetLocations(targets) {
			ctrlTok, err := token()
			if err != nil {
				return nil, err
			}
			valTok, err := token()
			if err != nil {
				return nil, err
			}
			control := model.Candidate{Name: "zz_pi_" + ctrlTok, Location: loc}
			if loc == model.LocationJSON {
				control.JSONParent = "$"
			}
			s, err := e.sendProbe(ctx, tmpl, profile, []model.Mutation{e.mutation(control, model.StringValue(valTok))})
			if err != nil {
				if reason, ok := inconclusiveProbeReason(err); ok {
					noisy[loc] = true
					msg := "[!] Pre-flight control for location %s returned %s; skipping %s\n"
					desc := inconclusiveReasonDescription(reason)
					e.warnf(msg, model.SafeTerminal(loc), desc, model.SafeTerminal(loc))
					e.verbosef(msg, model.SafeTerminal(loc), desc, model.SafeTerminal(loc))
					if e.Config.InconclusiveObserver != nil {
						e.Config.InconclusiveObserver(model.InconclusiveCandidate{
							Location: loc,
							Stage:    "preflight",
							Reason:   reason,
						})
					}
					continue
				}
				return nil, err
			}
			if compare.AgainstBaseline(profile, s).Meaningful {
				noisy[loc] = true
				msg := "[!] Pre-flight control for location %s changed the baseline response (random negative control reproduced candidate behavior); skipping %s to avoid request amplification (rerun with -force to override)\n"
				e.warnf(msg, model.SafeTerminal(loc), model.SafeTerminal(loc))
				e.verbosef(msg, model.SafeTerminal(loc), model.SafeTerminal(loc))
			}
		}
		if len(noisy) > 0 {
			filtered := make([]model.Candidate, 0, len(targets))
			for _, candidate := range targets {
				if noisy[candidate.Location] {
					continue
				}
				filtered = append(filtered, candidate)
			}
			targets = filtered
			groups = groupTargets(targets, cfg.ChunkSize)
		}
	}
	e.verbosef("[*] Active locations: %s\n", strings.Join(targetLocations(targets), ","))
	if len(admittedSeeds) > 0 {
		e.verbosef("[*] Prioritized %d contextual candidate placements\n", len(admittedSeeds))
	}
	if cfg.JSONScaffold {
		scaffoldCount := 0
		for _, seed := range admittedSeeds {
			if seed.RequiresJSONScaffold() {
				scaffoldCount++
			}
		}
		e.verbosef("[*] Controlled JSON scaffolding enabled: %d admitted candidates\n", scaffoldCount)
	}
	e.verbosef("[*] Testing %d candidate placements in %d initial groups\n", len(targets), len(groups))

	var survivors []model.Candidate
	for _, group := range groups {
		interesting, reason, err := e.groupInteresting(ctx, tmpl, profile, group)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			if len(group) == 1 {
				e.warnInconclusiveProbe(group[0], "discovery", reason)
				rescueExcluded[candidateKey(group[0])] = struct{}{}
				continue
			}
			found, excluded, err := e.narrow(ctx, tmpl, profile, group)
			if err != nil {
				return nil, err
			}
			for _, key := range excluded {
				rescueExcluded[key] = struct{}{}
			}
			survivors = append(survivors, found...)
			continue
		}
		if !interesting {
			continue
		}
		found, excluded, err := e.narrow(ctx, tmpl, profile, group)
		if err != nil {
			return nil, err
		}
		for _, key := range excluded {
			rescueExcluded[key] = struct{}{}
		}
		survivors = append(survivors, found...)
	}

	genericAttempted := map[string]struct{}{}
	accepted := map[string]struct{}{}
	results := make([]model.ParameterResult, 0)
	for _, candidate := range survivors {
		key := candidateKey(candidate)
		if _, ok := genericAttempted[key]; ok {
			continue
		}
		genericAttempted[key] = struct{}{}
		r, err := e.verify(ctx, tmpl, profile, candidate, cfg.Trials)
		if err != nil {
			if reason, ok := inconclusiveProbeReason(err); ok {
				e.warnInconclusiveProbe(candidate, "verification", reason)
				rescueExcluded[key] = struct{}{}
				continue
			}
			return partialResults(results, err)
		}
		if float64(r.Confidence) < cfg.MinConfidence {
			e.logVerification(r, false, cfg.MinConfidence)
			// Semantic rescue is deliberately conservative. If generic probing
			// produced any candidate or control activity, do not reinterpret it
			// using additional values. Only clean 0/0 misses can be rescued.
			if r.CandidateChanged > 0 || r.RandomControlChanged > 0 {
				rescueExcluded[key] = struct{}{}
			}
			continue
		}
		if cfg.Characterize {
			if err := e.characterize(ctx, tmpl, profile, candidate, &r); err != nil {
				return partialResults(append(results, r), err)
			}
		}
		e.logVerification(r, true, cfg.MinConfidence)
		results = append(results, r)
		accepted[key] = struct{}{}
	}

	if cfg.ValueAware && cfg.ValueAwareBudget > 0 {
		eligible := 0
		for _, candidate := range targets {
			key := candidateKey(candidate)
			if _, ok := accepted[key]; ok {
				continue
			}
			if _, ok := rescueExcluded[key]; ok {
				continue
			}
			if len(semantics.ProfileValues(candidate.Name, candidate.Location)) == 0 && cfg.SemanticValueAdvisor == nil {
				continue
			}
			eligible++
		}

		if cfg.RescuePlanObserver != nil {
			cfg.RescuePlanObserver(eligible, cfg.ValueAwareBudget)
		}
		budget := newSemanticBudget(cfg.ValueAwareBudget)
		if cfg.EvidenceGuidedRescue {
			budget.requireVerifiableAttempt(cfg.Trials)
		}
		e.verbosef("[*] Value-aware rescue\n")
		e.verbosef("    eligible candidates: %d\n", eligible)
		e.verbosef("    semantic probe budget: %d requests\n", cfg.ValueAwareBudget)

		rescueTargets := append([]model.Candidate(nil), targets...)
		if cfg.EvidenceGuidedRescue {
			sort.SliceStable(rescueTargets, func(i, j int) bool {
				left := rankRescueCandidate(rescueTargets[i], cfg.SemanticValuePriority)
				right := rankRescueCandidate(rescueTargets[j], cfg.SemanticValuePriority)
				return rescueRankLess(left, right)
			})
		}
		if cfg.Verbose && cfg.EvidenceGuidedRescue {
			e.verbosef("[*] Evidence-guided rescue order\n")
			position := 0
			for _, candidate := range rescueTargets {
				key := candidateKey(candidate)
				if _, ok := accepted[key]; ok {
					continue
				}
				if _, ok := rescueExcluded[key]; ok {
					continue
				}
				deterministicValues := semantics.ProfileValues(candidate.Name, candidate.Location)
				if len(deterministicValues) == 0 && cfg.SemanticValueAdvisor == nil {
					continue
				}
				position++
				rank := rankRescueCandidate(candidate, cfg.SemanticValuePriority)
				e.verbosef("    [%d] %s tier=%s source_priority=%d relevance=%d screen_cost=%d reason=%s\n",
					position,
					fmtCandidate(candidate),
					rank.tierLabel(),
					rank.SourcePriority,
					rank.ContextRelevance,
					rank.EstimatedScreenCost,
					model.SafeTerminal(rank.auditReason()),
				)
			}
		}

		for _, candidate := range rescueTargets {
			if budget.exhausted {
				break
			}
			key := candidateKey(candidate)
			if _, ok := accepted[key]; ok {
				continue
			}
			if _, ok := rescueExcluded[key]; ok {
				continue
			}
			deterministicValues := semantics.ProfileValues(candidate.Name, candidate.Location)
			if len(deterministicValues) == 0 && cfg.SemanticValueAdvisor == nil {
				continue
			}

			rank := rankRescueCandidate(candidate, cfg.SemanticValuePriority)
			budgetBefore := budget.remaining
			usedBefore := budget.used
			aiQueried := false
			aiValueCount := 0

			inconclusive := false
			r, value, ok, err := e.semanticRescueValuesBudgeted(ctx, tmpl, profile, candidate, deterministicValues, cfg.Trials, cfg.MinConfidence, budget)
			if err != nil {
				if reason, match := inconclusiveProbeReason(err); match {
					e.warnInconclusiveProbe(candidate, "value_aware", reason)
					inconclusive = true
				} else {
					return partialResults(results, err)
				}
			}
			discoveryMode := "value_aware"
			if !ok && !inconclusive && cfg.SemanticValueAdvisor != nil && !budget.exhausted {
				advice, err := cfg.SemanticValueAdvisor(ctx, candidate, deterministicValues)
				if err != nil {
					return partialResults(results, err)
				}
				aiQueried = advice.Queried
				aiValueCount = len(advice.Values)
				if len(advice.Values) > 0 {
					r, value, ok, err = e.semanticRescueValuesBudgeted(ctx, tmpl, profile, candidate, advice.Values, cfg.Trials, cfg.MinConfidence, budget)
					if err != nil {
						if reason, match := inconclusiveProbeReason(err); match {
							e.warnInconclusiveProbe(candidate, "value_aware", reason)
							inconclusive = true
						} else {
							return partialResults(results, err)
						}
					}
					discoveryMode = "ai_value_aware"
				}
			}

			outcome := "miss"
			if inconclusive {
				outcome = "inconclusive"
			} else if ok {
				outcome = "verified"
			} else if budget.verificationFloorHit {
				outcome = "verification_budget_insufficient"
			} else if budget.exhausted {
				outcome = "budget_exhausted"
			}
			audit := model.RescueCandidateAudit{
				Name:                candidate.Name,
				Location:            candidate.Location,
				JSONPath:            candidate.JSONPath(),
				EvidenceTier:        rank.tierLabel(),
				SourcePriority:      rank.SourcePriority,
				ContextRelevance:    rank.ContextRelevance,
				Reason:              rank.auditReason(),
				DeterministicValues: len(deterministicValues),
				AIQueried:           aiQueried,
				AIValues:            aiValueCount,
				BudgetBefore:        budgetBefore,
				BudgetAfter:         budget.remaining,
				RequestsUsed:        budget.used - usedBefore,
				Outcome:             outcome,
			}
			if ok {
				audit.DiscoveryMode = discoveryMode
			}
			if cfg.RescueAuditObserver != nil {
				cfg.RescueAuditObserver(audit)
			}
			e.verbosef("    rescue audit: %s tier=%s requests=%d budget=%d->%d outcome=%s ai_queried=%t\n",
				fmtCandidate(candidate),
				audit.EvidenceTier,
				audit.RequestsUsed,
				audit.BudgetBefore,
				audit.BudgetAfter,
				audit.Outcome,
				audit.AIQueried,
			)

			if !ok {
				continue
			}
			r.DiscoveryMode = discoveryMode
			r.DiscoveryValue = value.Raw
			r.DiscoveryValueKind = value.Kind
			if cfg.Characterize {
				if err := e.characterize(ctx, tmpl, profile, candidate, &r); err != nil {
					return partialResults(append(results, r), err)
				}
			}
			e.logVerification(r, true, cfg.MinConfidence)
			results = append(results, r)
			accepted[key] = struct{}{}
		}

		if budget.verificationFloorHit {
			e.verbosef("    semantic verification floor reached: %d/%d requests used; %d remain but cannot verify a new finding\n", budget.used, cfg.ValueAwareBudget, budget.remaining)
		} else if budget.exhausted {
			e.verbosef("    semantic probe budget exhausted: %d/%d requests used\n", budget.used, cfg.ValueAwareBudget)
		} else {
			e.verbosef("    semantic requests used: %d/%d\n", budget.used, cfg.ValueAwareBudget)
		}
	}

	sortParameterResults(results)
	return results, nil
}

func sortParameterResults(results []model.ParameterResult) {
	sort.Slice(results, func(i, j int) bool {
		if results[i].Confidence != results[j].Confidence {
			return results[i].Confidence > results[j].Confidence
		}
		if results[i].Location != results[j].Location {
			return results[i].Location < results[j].Location
		}
		if results[i].JSONPath != results[j].JSONPath {
			return results[i].JSONPath < results[j].JSONPath
		}
		return results[i].Name < results[j].Name
	})
}

func partialResults(results []model.ParameterResult, err error) ([]model.ParameterResult, error) {
	if len(results) == 0 {
		return nil, err
	}
	var drift *BaselineStatusDriftError
	if errors.As(err, &drift) {
		return nil, err
	}
	sortParameterResults(results)
	return results, err
}

func (e Engine) logVerification(r model.ParameterResult, accepted bool, minConfidence float64) {
	if !e.Config.Verbose {
		return
	}
	prefix := "[-]"
	if accepted {
		prefix = "[+]"
	}
	label := r.Name
	if r.JSONPath != "" {
		label = r.JSONPath
	}
	e.verbosef("%s %s (%s)\n", prefix, model.SafeTerminal(label), model.SafeTerminal(r.Location))
	for _, source := range r.CandidateSources {
		e.verbosef("    source: %s %s", model.SafeTerminal(source.Source), model.SafeTerminal(source.Path))
		if source.ObservedType != "" {
			e.verbosef(" (observed %s)", model.SafeTerminal(source.ObservedType))
		}
		e.verbosef("\n")
	}
	switch r.DiscoveryMode {
	case "value_aware":
		e.verbosef("    discovery: value-aware using %q (%s)\n", r.DiscoveryValue, r.DiscoveryValueKind)
	case "ai_value_aware":
		e.verbosef("    discovery: AI semantic value using %q (%s)\n", r.DiscoveryValue, r.DiscoveryValueKind)
	case "schema_typed":
		e.verbosef("    discovery: schema-typed using %q (%s)\n", r.DiscoveryValue, r.DiscoveryValueKind)
	}
	e.verbosef("    candidate: changed %d/%d\n", r.CandidateChanged, r.CandidateTrials)
	e.verbosef("    control:   changed %d/%d\n", r.RandomControlChanged, r.RandomControlTrials)
	e.verbosef("    confidence: %.0f%% %s\n", float64(r.Confidence)*100, upperLabel(r.ConfidenceLabel))
	if accepted {
		e.verbosef("    accepted: confidence meets %.0f%% threshold\n", minConfidence*100)
		if r.InferredType != "" && r.TypeConfidence != nil {
			e.verbosef("    inferred type: %s (%.0f%%; %s)\n", model.SafeTerminal(r.InferredType), float64(*r.TypeConfidence)*100, model.SafeTerminal(r.TypeEvidence))
		}
		return
	}
	if r.RandomControlChanged >= r.CandidateChanged && r.RandomControlChanged > 0 {
		e.verbosef("    rejected: random negative control reproduced candidate behavior\n")
		return
	}
	e.verbosef("    rejected: confidence below %.0f%% threshold\n", minConfidence*100)
}

func (e Engine) verbosef(format string, args ...any) {
	if !e.Config.Verbose || e.Config.Logf == nil {
		return
	}
	e.Config.Logf(format, args...)
}

func inconclusiveProbeReason(err error) (string, bool) {
	switch {
	case errors.Is(err, compare.ErrJSONFlattenBudgetExceeded):
		return "json_flatten_budget_exceeded", true
	case errors.Is(err, baseline.ErrResponseBodyTooLarge):
		return "response_body_truncated", true
	default:
		return "", false
	}
}

func inconclusiveReasonDescription(reason string) string {
	switch reason {
	case "response_body_truncated":
		return "a response exceeding the 4 MiB body limit"
	default:
		return "a JSON response exceeding the path flattening memory budget"
	}
}

func (e Engine) warnInconclusiveProbe(candidate model.Candidate, stage, reason string) {
	msg := "[!] Probe for %s returned %s; marking candidate inconclusive\n"
	e.warnf(msg, fmtCandidate(candidate), inconclusiveReasonDescription(reason))
	e.verbosef(msg, fmtCandidate(candidate), inconclusiveReasonDescription(reason))
	if e.Config.InconclusiveObserver != nil {
		e.Config.InconclusiveObserver(model.InconclusiveCandidate{
			Name:     candidate.Name,
			Location: candidate.Location,
			JSONPath: candidate.JSONPath(),
			Stage:    stage,
			Reason:   reason,
		})
	}
}

func (e Engine) warnf(format string, args ...any) {
	if e.Config.Warnf == nil {
		return
	}
	e.Config.Warnf(format, args...)
}

func upperLabel(label string) string {
	switch label {
	case "high":
		return "HIGH"
	case "medium":
		return "MEDIUM"
	default:
		return "LOW"
	}
}

func fmtCandidate(c model.Candidate) string {
	if c.JSONPath() != "" {
		return model.SafeTerminal(c.JSONPath())
	}
	return fmt.Sprintf("%s:%s", model.SafeTerminal(c.Location), model.SafeTerminal(c.Name))
}
