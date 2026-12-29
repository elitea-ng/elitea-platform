package toolkits

import "testing"

// "Keep ready" in the body of the relation route (ADR-0073, issue 4812): no
// value, or null, states nothing, so an older client never changes it; a
// boolean states it; anything else is refused.
func TestKeepReadyPayloadStatesOnlyWhatTheBodyHolds(t *testing.T) {
	for name, body := range map[string]map[string]any{"absent": {}, "null": {"keep_ready": nil}} {
		if got, err := keepReadyPayload(body); err != nil || got != nil {
			t.Errorf("%s: got %v, %v", name, got, err)
		}
	}
	for _, want := range []bool{true, false} {
		got, err := keepReadyPayload(map[string]any{"keep_ready": want})
		if err != nil || got == nil || *got != want {
			t.Errorf("%v: got %v, %v", want, got, err)
		}
	}
	for _, bad := range []any{"true", 1, []any{true}, map[string]any{}} {
		if _, err := keepReadyPayload(map[string]any{"keep_ready": bad}); err == nil {
			t.Errorf("%v was accepted", bad)
		}
	}
}
