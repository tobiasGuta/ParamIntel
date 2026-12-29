package model

import (
	"fmt"
	"strings"
)

// IsSimpleJSONKey reports whether key can be represented safely with dot
// notation ($.key) without colliding with JSONPath syntax characters or
// control characters.
func IsSimpleJSONKey(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if r == '.' || r == '[' || r == ']' || r == '\'' || r == '"' || r == '\\' || r == ' ' {
			return false
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

// FormatJSONSegment formats one JSON object key as either ".key" for simple
// keys or "['escaped']" bracket notation when the key contains special
// characters.
func FormatJSONSegment(key string) string {
	if IsSimpleJSONKey(key) {
		return "." + key
	}
	replacer := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	return "['" + replacer.Replace(key) + "']"
}

// JoinJSONPath appends key to parent using dot notation for simple keys and
// bracket notation otherwise. An empty parent is treated as "$".
func JoinJSONPath(parent, key string) string {
	if parent == "" || parent == "$" {
		parent = "$"
	}
	return parent + FormatJSONSegment(key)
}

// ParseJSONPath parses a JSON object path produced by JoinJSONPath into its
// unescaped segment keys. Both "" and "$" represent the root object.
func ParseJSONPath(path string) ([]string, error) {
	if path == "" || path == "$" {
		return nil, nil
	}
	if !strings.HasPrefix(path, "$") {
		return nil, fmt.Errorf("invalid JSON path %q", path)
	}
	var segs []string
	i := 1
	for i < len(path) {
		switch path[i] {
		case '.':
			i++
			start := i
			for i < len(path) && path[i] != '.' && path[i] != '[' {
				i++
			}
			if i == start {
				return nil, fmt.Errorf("invalid JSON path %q", path)
			}
			segs = append(segs, path[start:i])
		case '[':
			i++
			if i >= len(path) || path[i] != '\'' {
				return nil, fmt.Errorf("invalid JSON path %q", path)
			}
			i++
			var b strings.Builder
			closed := false
			for i < len(path) {
				ch := path[i]
				if ch == '\\' {
					i++
					if i >= len(path) {
						return nil, fmt.Errorf("invalid JSON path %q", path)
					}
					switch path[i] {
					case '\\', '\'':
						b.WriteByte(path[i])
					default:
						return nil, fmt.Errorf("invalid JSON path escape in %q", path)
					}
					i++
					continue
				}
				if ch == '\'' {
					i++
					if i >= len(path) || path[i] != ']' {
						return nil, fmt.Errorf("invalid JSON path %q", path)
					}
					i++
					closed = true
					break
				}
				b.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("invalid JSON path %q", path)
			}
			segs = append(segs, b.String())
		default:
			return nil, fmt.Errorf("invalid JSON path %q", path)
		}
	}
	return segs, nil
}

// ParentJSONPath splits a JSON object path into its parent path and final key
// segment. Root ("$" or "") and invalid paths return ok=false.
func ParentJSONPath(path string) (parent string, name string, ok bool) {
	segs, err := ParseJSONPath(path)
	if err != nil || len(segs) == 0 {
		return "", "", false
	}
	parent = "$"
	for _, seg := range segs[:len(segs)-1] {
		parent = JoinJSONPath(parent, seg)
	}
	return parent, segs[len(segs)-1], true
}
