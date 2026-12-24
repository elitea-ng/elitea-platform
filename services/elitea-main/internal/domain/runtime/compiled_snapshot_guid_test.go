package runtime

import "testing"

func TestSnapshotDescriptorPredatesGUIDs(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		want bool
	}{
		"number":        {`{"revision":1,"binding":{"project_id":31}}`, true},
		"guid":          {`{"revision":1,"binding":{"project_id":"00000000-0000-0000-0000-000000000031"}}`, false},
		"missing":       {`{"revision":1,"binding":{}}`, false},
		"null":          {`{"binding":{"project_id":null}}`, false},
		"not json":      {`nope`, false},
		"empty":         {``, false},
		"another shape": {`{"binding":{"project_id":{"a":1}}}`, false},
	} {
		if got := SnapshotDescriptorPredatesGUIDs([]byte(tc.body)); got != tc.want {
			t.Errorf("%s: got %v, want %v", name, got, tc.want)
		}
	}
}
