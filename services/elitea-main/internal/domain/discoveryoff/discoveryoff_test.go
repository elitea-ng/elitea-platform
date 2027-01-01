package discoveryoff

import "testing"

func TestOffReadsAbsentAndFalseAsOnAndAnythingElseAsOff(t *testing.T) {
	for name, tc := range map[string]struct {
		meta map[string]any
		want bool
	}{
		"nil meta":   {nil, false},
		"absent":     {map[string]any{"x": 1}, false},
		"null":       {map[string]any{MetaKey: nil}, false},
		"false":      {map[string]any{MetaKey: false}, false},
		"true":       {map[string]any{MetaKey: true}, true},
		"text":       {map[string]any{MetaKey: "no"}, true},
		"number":     {map[string]any{MetaKey: 0}, true},
		"empty list": {map[string]any{MetaKey: []any{}}, true},
	} {
		if got := Off(tc.meta); got != tc.want {
			t.Errorf("%s: Off = %v, want %v", name, got, tc.want)
		}
	}
}

func TestSetWritesTrueOrNoKey(t *testing.T) {
	meta := Set(nil, true)
	if meta[MetaKey] != true {
		t.Fatalf("off must write true, got %v", meta)
	}
	meta = Set(meta, false)
	if _, present := meta[MetaKey]; present {
		t.Fatalf("on must remove the key, got %v", meta)
	}
	if Set(nil, false) != nil {
		t.Fatal("on without a meta must stay nil")
	}
}

func TestKeepAndDropLeaveTheStoredValueAlone(t *testing.T) {
	sent := map[string]any{MetaKey: false, "a": 1}
	Keep(sent, map[string]any{MetaKey: true})
	if sent[MetaKey] != true || sent["a"] != 1 {
		t.Fatalf("a stored off must win over what a client sent: %v", sent)
	}
	sent = map[string]any{MetaKey: true}
	Keep(sent, map[string]any{"b": 2})
	if _, present := sent[MetaKey]; present {
		t.Fatalf("a stored absent must win over what a client sent: %v", sent)
	}
	sent = map[string]any{MetaKey: true, "a": 1}
	Drop(sent)
	if _, present := sent[MetaKey]; present || sent["a"] != 1 {
		t.Fatalf("Drop must remove only the key: %v", sent)
	}
}
