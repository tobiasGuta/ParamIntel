package compare

import "testing"

func FuzzSnapshotWithBudget(f *testing.F) {
	f.Add([]byte(`{"user":{"role":"member"},"items":[1,2,3],"ok":true}`))
	f.Add([]byte(`{"a.b":1,"__keys":"literal"}`))
	f.Add([]byte(`{"n":9007199254740993,"d":0.123456789012345678901234567890}`))
	f.Add([]byte(`not json at all`))
	f.Add([]byte(`{"a":1}{"b":2}`))

	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 64<<10 {
			return
		}
		_, _ = SnapshotWithBudget(200, nil, body, 64<<10)
	})
}
