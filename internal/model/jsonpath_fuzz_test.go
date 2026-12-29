package model

import (
	"reflect"
	"testing"
)

func FuzzJSONPath(f *testing.F) {
	f.Add("$", "simple")
	f.Add("$.filters", "meta.data")
	f.Add("$['a\\'b\\\\c[0]']", "x")
	f.Add("$.users", "alice@example.com")
	f.Add("$.a.b", "__keys")

	f.Fuzz(func(t *testing.T, parent, key string) {
		if len(parent) > 256 || len(key) > 256 || key == "" {
			return
		}
		segs, err := ParseJSONPath(parent)
		if err != nil {
			return
		}
		joined := JoinJSONPath(parent, key)
		gotSegs, err := ParseJSONPath(joined)
		if err != nil {
			t.Fatalf("ParseJSONPath(JoinJSONPath(%q, %q)=%q) failed: %v", parent, key, joined, err)
		}
		wantSegs := append(append([]string(nil), segs...), key)
		if !reflect.DeepEqual(gotSegs, wantSegs) {
			t.Fatalf("round-trip mismatch: got=%v want=%v (joined=%q)", gotSegs, wantSegs, joined)
		}
	})
}
