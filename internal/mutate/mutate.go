package mutate

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/tobiasGuta/ParamIntel/internal/model"
)

// Apply returns a copy of tmpl with all mutations applied. Mutations must be
// from the same logical target group when they touch JSON: the engine groups
// JSON candidates by parent object before batching. Scaffold-marked JSON
// candidates additionally require an explicit per-mutation authorization.
func Apply(tmpl model.RequestTemplate, mutations []model.Mutation) (model.RequestTemplate, error) {
	out := model.RequestTemplate{
		Method:        tmpl.Method,
		URL:           tmpl.URL,
		Headers:       tmpl.Headers.Clone(),
		Body:          append([]byte(nil), tmpl.Body...),
		CanonicalJSON: tmpl.CanonicalJSON,
	}
	if out.Headers == nil {
		out.Headers = make(http.Header)
	}

	query := map[string]string{}
	form := map[string]string{}
	var jsonMutations []model.Mutation
	for _, m := range mutations {
		switch m.Candidate.Location {
		case model.LocationQuery:
			query[m.Candidate.Name] = m.Value.Raw
		case model.LocationForm:
			form[m.Candidate.Name] = m.Value.Raw
		case model.LocationJSON:
			jsonMutations = append(jsonMutations, m)
		default:
			return model.RequestTemplate{}, fmt.Errorf("unsupported mutation location %q", m.Candidate.Location)
		}
	}

	if len(query) > 0 {
		u, err := url.Parse(out.URL)
		if err != nil {
			return model.RequestTemplate{}, err
		}
		u.RawQuery = appendRawFormOrQuery(u.RawQuery, query)
		out.URL = u.String()
	}

	if len(form) > 0 {
		contentType := strings.ToLower(out.Headers.Get("Content-Type"))
		if !strings.HasPrefix(contentType, "application/x-www-form-urlencoded") {
			return model.RequestTemplate{}, fmt.Errorf("form mutation requires application/x-www-form-urlencoded content type")
		}
		out.Body = []byte(appendRawFormOrQuery(string(out.Body), form))
	}

	if len(jsonMutations) > 0 {
		// Some real applications send JSON syntax under generic content types
		// such as text/plain. JSON discovery therefore follows the body
		// structure rather than requiring a JSON MIME type. The original header
		// is preserved so replay semantics remain faithful to the captured
		// request.
		obj, err := decodeJSONObject(out.Body)
		if err != nil {
			return model.RequestTemplate{}, err
		}

		createdScaffolds := map[string]struct{}{}
		for _, m := range jsonMutations {
			var parent map[string]any
			var err error
			if m.Candidate.RequiresJSONScaffold() {
				if !m.AllowJSONScaffold {
					return model.RequestTemplate{}, fmt.Errorf("JSON scaffold for %q requires explicit authorization", m.Candidate.JSONPath())
				}
				if m.Candidate.JSONScaffoldParent != m.Candidate.JSONParent {
					return model.RequestTemplate{}, fmt.Errorf("JSON scaffold parent %q does not match candidate parent %q", m.Candidate.JSONScaffoldParent, m.Candidate.JSONParent)
				}
				if _, alreadyCreated := createdScaffolds[m.Candidate.JSONScaffoldParent]; alreadyCreated {
					parent, err = resolveObject(obj, m.Candidate.JSONScaffoldParent)
				} else {
					parent, err = createOneLevelObject(obj, m.Candidate.JSONScaffoldParent)
					if err == nil {
						createdScaffolds[m.Candidate.JSONScaffoldParent] = struct{}{}
					}
				}
			} else {
				parent, err = resolveObject(obj, m.Candidate.JSONParent)
			}
			if err != nil {
				return model.RequestTemplate{}, err
			}
			val, err := jsonValue(m.Value)
			if err != nil {
				return model.RequestTemplate{}, err
			}
			parent[m.Candidate.Name] = val
		}
		encoded, err := encodeJSONObject(obj)
		if err != nil {
			return model.RequestTemplate{}, err
		}
		out.Body = encoded
	} else if tmpl.CanonicalJSON && len(form) == 0 && len(bytes.TrimSpace(out.Body)) > 0 {
		contentType := strings.ToLower(out.Headers.Get("Content-Type"))
		if !strings.HasPrefix(contentType, "application/x-www-form-urlencoded") {
			if obj, err := decodeJSONObject(out.Body); err == nil {
				if encoded, encErr := encodeJSONObject(obj); encErr == nil {
					out.Body = encoded
				}
			}
		}
	}

	out.Headers.Del("Content-Length")
	return out, nil
}

func decodeJSONObject(body []byte) (map[string]any, error) {
	var root any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&root); err != nil {
		return nil, fmt.Errorf("json mutation requires a parseable JSON body: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("json mutation requires a single JSON object body")
	}
	obj, ok := root.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("json discovery currently requires an object root")
	}
	return obj, nil
}

func encodeJSONObject(obj map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(obj); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}

func appendRawFormOrQuery(raw string, additions map[string]string) string {
	keys := make([]string, 0, len(additions))
	for k := range additions {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var parts []string
	if raw != "" {
		for _, part := range strings.Split(raw, "&") {
			if part == "" {
				continue
			}
			rawKey := part
			if eq := strings.IndexByte(part, '='); eq >= 0 {
				rawKey = part[:eq]
			}
			key, err := url.QueryUnescape(rawKey)
			if err != nil {
				key = rawKey
			}
			if _, replaced := additions[key]; replaced {
				continue
			}
			parts = append(parts, part)
		}
	}
	for _, k := range keys {
		parts = append(parts, url.QueryEscape(k)+"="+url.QueryEscape(additions[k]))
	}
	return strings.Join(parts, "&")
}

func resolveObject(root map[string]any, path string) (map[string]any, error) {
	if path == "" || path == "$" {
		return root, nil
	}
	segs, err := model.ParseJSONPath(path)
	if err != nil {
		return nil, err
	}
	cur := root
	for _, part := range segs {
		next, ok := cur[part].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("JSON parent %q is not an object", path)
		}
		cur = next
	}
	return cur, nil
}

// createOneLevelObject creates exactly the final object component of path. Its
// direct parent must already exist as an object and the final component must be
// completely absent. Existing objects, nulls, scalars, and arrays are never
// replaced. This independently enforces the same boundary used by context
// classification rather than trusting candidate metadata alone.
func createOneLevelObject(root map[string]any, path string) (map[string]any, error) {
	directParent, name, err := splitParentPath(path)
	if err != nil {
		return nil, err
	}
	parent, err := resolveObject(root, directParent)
	if err != nil {
		return nil, fmt.Errorf("cannot scaffold JSON parent %q: %w", path, err)
	}
	if _, exists := parent[name]; exists {
		return nil, fmt.Errorf("cannot scaffold JSON parent %q because it already exists", path)
	}
	child := map[string]any{}
	parent[name] = child
	return child, nil
}

func splitParentPath(path string) (string, string, error) {
	parent, name, ok := model.ParentJSONPath(path)
	if !ok {
		return "", "", fmt.Errorf("invalid JSON scaffold path %q", path)
	}
	return parent, name, nil
}

func jsonValue(v model.ProbeValue) (any, error) {
	switch v.Kind {
	case "boolean":
		b, err := strconv.ParseBool(v.Raw)
		if err != nil {
			return nil, fmt.Errorf("invalid boolean probe value %q: %w", v.Raw, err)
		}
		return b, nil
	case "integer":
		i, err := strconv.ParseInt(v.Raw, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid integer probe value %q: %w", v.Raw, err)
		}
		return i, nil
	case "null":
		return nil, nil
	case "string", "":
		return v.Raw, nil
	default:
		return nil, fmt.Errorf("unsupported JSON probe value kind %q", v.Kind)
	}
}

// JSONObjectParents returns object paths suitable for safe nested insertion.
// Arrays are intentionally not traversed in v0.2 to avoid ambiguous mutation
// semantics and combinatorial expansion.
func JSONObjectParents(body []byte, maxDepth int) []string {
	if maxDepth <= 0 {
		maxDepth = 3
	}
	obj, err := decodeJSONObject(body)
	if err != nil {
		return nil
	}
	out := []string{"$"}
	walkParents(obj, "$", 0, maxDepth, &out)
	return out
}

func walkParents(obj map[string]any, path string, depth, maxDepth int, out *[]string) {
	if depth >= maxDepth {
		return
	}
	for k, v := range obj {
		child, ok := v.(map[string]any)
		if !ok {
			continue
		}
		childPath := model.JoinJSONPath(path, k)
		*out = append(*out, childPath)
		walkParents(child, childPath, depth+1, maxDepth, out)
	}
}
