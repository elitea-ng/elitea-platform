package projectskills

import "testing"

func TestEnabledIsTrueOnlyForTrue(t *testing.T) {
	for name, tc := range map[string]struct {
		meta map[string]any
		want bool
	}{
		"absent (a version from before the amendment)": {map[string]any{}, false},
		"nil meta": {nil, false},
		"false":    {map[string]any{MetaKey: false}, false},
		"a string": {map[string]any{MetaKey: "true"}, false},
		"true":     {map[string]any{MetaKey: true}, true},
	} {
		if got := Enabled(tc.meta); got != tc.want {
			t.Errorf("%s: Enabled = %v, want %v", name, got, tc.want)
		}
	}
}

func TestCheckRefusesANonBoolean(t *testing.T) {
	if err := Check(map[string]any{}); err != nil {
		t.Fatalf("absent: %v", err)
	}
	if err := Check(map[string]any{MetaKey: false}); err != nil {
		t.Fatalf("false: %v", err)
	}
	for _, bad := range []any{"on", 1, nil, map[string]any{}} {
		if err := Check(map[string]any{MetaKey: bad}); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
}

func TestDefaultNewTurnsItOnUnlessStated(t *testing.T) {
	fresh := map[string]any{}
	DefaultNew(fresh)
	if fresh[MetaKey] != true {
		t.Fatalf("a new agent's draft: %v", fresh)
	}
	stated := map[string]any{MetaKey: false}
	DefaultNew(stated)
	if stated[MetaKey] != false {
		t.Fatalf("a stated off was overwritten: %v", stated)
	}
	DefaultNew(nil)
}
