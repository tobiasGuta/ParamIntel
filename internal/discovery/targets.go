package discovery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"

	cmp "github.com/tobiasGuta/ParamIntel/internal/compare"
	"github.com/tobiasGuta/ParamIntel/internal/model"
	"github.com/tobiasGuta/ParamIntel/internal/mutate"
)

func buildTargetsWithSeeds(tmpl model.RequestTemplate, words, locations []string, maxJSONDepth int, seeds []model.Candidate) ([]model.Candidate, error) {
	active := activeLocations(tmpl, locations, maxJSONDepth)
	activeSet := make(map[string]struct{}, len(active))
	for _, location := range active {
		activeSet[location] = struct{}{}
	}

	existing := existingTargetKeys(tmpl, maxJSONDepth)
	var out []model.Candidate
	seen := map[string]struct{}{}

	// Context-derived candidates are intentionally inserted before generic
	// wordlist candidates. This makes high-signal application-specific fields
	// run first while preserving the exact same verifier and controls.
	for _, seed := range seeds {
		if _, ok := activeSet[seed.Location]; !ok {
			continue
		}
		if _, ok := existing[candidateKey(seed)]; ok {
			continue
		}
		appendCandidate(&out, seen, seed)
	}

	for _, location := range active {
		switch location {
		case model.LocationQuery, model.LocationForm:
			for _, word := range words {
				candidate := model.Candidate{Name: word, Location: location}
				if _, ok := existing[candidateKey(candidate)]; ok {
					continue
				}
				appendCandidate(&out, seen, candidate)
			}
		case model.LocationJSON:
			parents := mutate.JSONObjectParents(tmpl.Body, maxJSONDepth)
			if len(parents) == 0 {
				return nil, fmt.Errorf("JSON discovery requested but request body is not a JSON object")
			}
			for _, parent := range parents {
				for _, word := range words {
					candidate := model.Candidate{Name: word, Location: model.LocationJSON, JSONParent: parent}
					if _, ok := existing[candidateKey(candidate)]; ok {
						continue
					}
					appendCandidate(&out, seen, candidate)
				}
			}
		default:
			return nil, fmt.Errorf("unknown discovery location %q", location)
		}
	}
	return out, nil
}

func existingTargetKeys(tmpl model.RequestTemplate, maxJSONDepth int) map[string]struct{} {
	existing := map[string]struct{}{}
	if u, err := url.Parse(tmpl.URL); err == nil {
		for _, k := range model.ExtractRawQueryKeys(u.RawQuery) {
			existing[candidateKey(model.Candidate{Name: k, Location: model.LocationQuery})] = struct{}{}
		}
	}
	ct := strings.ToLower(tmpl.Headers.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		for _, k := range model.ExtractRawQueryKeys(string(tmpl.Body)) {
			existing[candidateKey(model.Candidate{Name: k, Location: model.LocationForm})] = struct{}{}
		}
	}
	if len(bytes.TrimSpace(tmpl.Body)) > 0 {
		if maxJSONDepth <= 0 {
			maxJSONDepth = 3
		}
		var root any
		dec := json.NewDecoder(bytes.NewReader(tmpl.Body))
		dec.UseNumber()
		if err := dec.Decode(&root); err == nil {
			if obj, ok := root.(map[string]any); ok {
				collectExistingJSONTargets(obj, "$", 0, maxJSONDepth, existing)
			}
		}
	}
	return existing
}

func collectExistingJSONTargets(obj map[string]any, parent string, depth, maxDepth int, out map[string]struct{}) {
	for k, v := range obj {
		out[candidateKey(model.Candidate{Name: k, Location: model.LocationJSON, JSONParent: parent})] = struct{}{}
		if child, ok := v.(map[string]any); ok && depth < maxDepth {
			collectExistingJSONTargets(child, model.JoinJSONPath(parent, k), depth+1, maxDepth, out)
		}
	}
}

// TestsJSON reports whether the effective discovery locations include JSON.
func TestsJSON(tmpl model.RequestTemplate, locations []string, maxJSONDepth int) bool {
	return slices.Contains(activeLocations(tmpl, locations, maxJSONDepth), model.LocationJSON)
}

func activeLocations(tmpl model.RequestTemplate, locations []string, maxJSONDepth int) []string {
	active := locations
	if len(active) != 0 && !(len(active) == 1 && active[0] == "auto") {
		return active
	}
	active = []string{model.LocationQuery}
	ct := strings.ToLower(tmpl.Headers.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/x-www-form-urlencoded") {
		active = append(active, model.LocationForm)
	}
	// JSON-shaped bodies are discovered from structure, not MIME type.
	// This covers real applications that submit JSON with text/plain while
	// preserving the captured Content-Type during replay.
	if len(mutate.JSONObjectParents(tmpl.Body, maxJSONDepth)) > 0 {
		active = append(active, model.LocationJSON)
	}
	return active
}

func appendCandidate(out *[]model.Candidate, seen map[string]struct{}, c model.Candidate) {
	key := candidateKey(c)
	if _, ok := seen[key]; ok {
		return
	}
	seen[key] = struct{}{}
	*out = append(*out, c)
}

func groupTargets(targets []model.Candidate, chunkSize int) [][]model.Candidate {
	byPlacement := map[string][]model.Candidate{}
	var order []string
	for _, c := range targets {
		tier := "generic"
		if len(c.Sources) > 0 {
			tier = "context"
		}
		placement := tier + "|" + c.Location + "|" + c.JSONParent
		if c.RequiresJSONScaffold() {
			// v0.8 intentionally probes scaffold candidates one at a time. A
			// candidate-specific object creation should never be hidden inside a
			// large contextual batch during the first implementation.
			placement = "scaffold|" + candidateKey(c)
		} else if _, ok := schemaTypedProbeKind(c); ok {
			// Schema-typed probes must survive the first-pass filter using their
			// declared scalar kind. Isolate them so a boolean/integer value is
			// never mixed into a group of generic string probes.
			placement = "schema-typed|" + candidateKey(c)
		}
		if _, ok := byPlacement[placement]; !ok {
			order = append(order, placement)
		}
		byPlacement[placement] = append(byPlacement[placement], c)
	}
	var out [][]model.Candidate
	for _, placement := range order {
		items := byPlacement[placement]
		for len(items) > 0 {
			n := chunkSize
			if strings.HasPrefix(placement, "scaffold|") || strings.HasPrefix(placement, "schema-typed|") {
				n = 1
			} else if n <= 0 {
				n = 64
			}
			if len(items) < n {
				n = len(items)
			}
			out = append(out, items[:n])
			items = items[n:]
		}
	}
	return out
}

func (e Engine) narrow(ctx context.Context, tmpl model.RequestTemplate, p model.BaselineProfile, group []model.Candidate) ([]model.Candidate, []string, error) {
	if len(group) == 1 {
		return group, nil, nil
	}
	mid := len(group) / 2
	var out []model.Candidate
	var excluded []string
	for _, half := range [][]model.Candidate{group[:mid], group[mid:]} {
		ok, reason, err := e.groupInteresting(ctx, tmpl, p, half)
		if err != nil {
			return nil, nil, err
		}
		if reason != "" {
			if len(half) == 1 {
				e.warnInconclusiveProbe(half[0], "discovery", reason)
				excluded = append(excluded, candidateKey(half[0]))
				continue
			}
			found, subExcluded, err := e.narrow(ctx, tmpl, p, half)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, found...)
			excluded = append(excluded, subExcluded...)
			continue
		}
		if !ok {
			continue
		}
		found, subExcluded, err := e.narrow(ctx, tmpl, p, half)
		if err != nil {
			return nil, nil, err
		}
		out = append(out, found...)
		excluded = append(excluded, subExcluded...)
	}
	return out, excluded, nil
}

func (e Engine) groupInteresting(ctx context.Context, tmpl model.RequestTemplate, p model.BaselineProfile, group []model.Candidate) (bool, string, error) {
	probeToken, err := token()
	if err != nil {
		return false, "", err
	}
	value := model.StringValue(probeToken)
	if len(group) == 1 {
		if typed, ok := schemaTypedProbeValue(group[0]); ok {
			value = typed
		}
	}
	mutations := make([]model.Mutation, 0, len(group))
	for _, candidate := range group {
		mutations = append(mutations, e.mutation(candidate, value))
	}
	s, err := e.sendProbe(ctx, tmpl, p, mutations)
	if err != nil {
		if reason, ok := inconclusiveProbeReason(err); ok {
			return false, reason, nil
		}
		return false, "", fmt.Errorf("probe group %s: %w", fmtCandidate(group[0]), err)
	}
	return cmp.AgainstBaseline(p, s).Meaningful, "", nil
}

func targetLocations(targets []model.Candidate) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, c := range targets {
		if _, ok := seen[c.Location]; ok {
			continue
		}
		seen[c.Location] = struct{}{}
		out = append(out, c.Location)
	}
	sort.Strings(out)
	return out
}

func candidateKey(c model.Candidate) string {
	return c.Location + "|" + c.JSONParent + "|" + c.Name
}
