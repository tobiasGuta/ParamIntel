package schemaintel

import "testing"

func FuzzParseWithLimit(f *testing.F) {
	f.Add([]byte("openapi: 3.0.3\ninfo:\n  title: Test\n  version: 1.0.0\npaths: {}\n"))
	f.Add([]byte(`{"openapi":"3.1.0","info":{"title":"Test","version":"1.0.0"},"paths":{}}`))
	f.Add([]byte("not yaml: [::"))
	f.Add([]byte(""))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 64<<10 {
			return
		}
		_, _ = ParseWithLimit(data, 64<<10)
	})
}
