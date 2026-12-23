package adminplans_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/plans"
)

const slotSecret = "SLOT-SECRET-SENTINEL-5e2d"

func slotted(filled bool) plans.Plan {
	state := plans.SlotState{Step: 1, Label: "API key", TakesReference: true}
	plan := plans.Plan{ID: planID, State: plans.StatePendingSlots, Summary: "the plan", Steps: []plans.StepInfo{{Summary: "one"}, {Index: 1, Summary: "two", Danger: "critical"}}}
	if filled {
		at := time.Now()
		plan.State, state.Filled, state.Fingerprint, state.ChangedAt = plans.StateReady, true, "fp_0123456789abcdef", &at
		plan.Fingerprints = map[string]string{"1": state.Fingerprint}
	}
	plan.Slots = []plans.SlotState{state}
	return plan
}

func TestASlotIsReadFilledAndEmptiedWithoutItsValueComingBack(t *testing.T) {
	user := person()
	path := "/plans/" + planID + "/slots/1"
	store := &fakeStore{plan: slotted(false)}
	w := serve(store, &user, grants{"x"}, http.MethodGet, path, "")
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %v", w.Code, err)
	}
	slot, _ := body["slot"].(map[string]any)
	if slot["filled"] != false || slot["label"] != "API key" || body["step_summary"] != "two" || body["danger"] != "critical" || len(body["open_slots"].([]any)) != 1 {
		t.Fatalf("the body is %v", body)
	}
	if !strings.Contains(w.Header().Get("Cache-Control"), "no-store") || !slices.Equal(store.calls, []string{"slot"}) {
		t.Fatalf("calls %v, Cache-Control %q", store.calls, w.Header().Get("Cache-Control"))
	}

	store = &fakeStore{plan: slotted(true)}
	for name, authenticated := range map[string]time.Duration{"recent": time.Minute, "old": 48 * time.Hour} {
		user.BrowserSessionAuthenticatedAt = time.Now().Add(-authenticated)
		w = serve(store, &user, grants{"x"}, http.MethodPut, path, `{"secret":"`+slotSecret+`"}`)
		if w.Code != http.StatusOK || store.fill.Secret != slotSecret || store.fill.Step != 1 || store.fill.SignedInRecently != (name == "recent") {
			t.Fatalf("%s: %d", name, w.Code)
		}
		if strings.Contains(w.Body.String(), slotSecret) || !strings.Contains(w.Body.String(), "fp_0123456789abcdef") {
			t.Fatalf("the answer: %s", w.Body)
		}
	}
	if w = serve(store, &user, grants{"x"}, http.MethodDelete, path, ""); w.Code != http.StatusOK || store.calls[len(store.calls)-1] != "empty" {
		t.Fatalf("empty: %d %v", w.Code, store.calls)
	}
}

func TestABadSlotRequestDoesNotReachTheStoreAndIsNotQuoted(t *testing.T) {
	user := person()
	store := &fakeStore{}
	path := "/plans/" + planID + "/slots/"
	for _, body := range []string{"", `{"secret":"` + slotSecret, `{"secret":["` + slotSecret + `"]}`, `{"` + slotSecret + `":1}`, `{"secret":"` + slotSecret + `"}{}`,
		`{"secret":"` + strings.Repeat("a", 200<<10) + `"}`} {
		w := serve(store, &user, grants{"x"}, http.MethodPut, path+"0", body)
		if w.Code != http.StatusBadRequest || codeOf(t, w) != "admin_mcp.slot_value_invalid" || strings.Contains(w.Body.String(), slotSecret) {
			t.Errorf("%.40q: %d %s", body, w.Code, w.Body)
		}
	}
	for _, step := range []string{"x", "-1", "9999"} {
		if w := serve(store, &user, grants{"x"}, http.MethodPut, path+step, `{"secret":"x"}`); w.Code != http.StatusNotFound {
			t.Errorf("step %s: %d", step, w.Code)
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("the store was reached: %v", store.calls)
	}
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{plans.ErrNotFound, 404, "admin_mcp.plan_not_found"},
		{plans.ErrSlotValue, 400, "admin_mcp.slot_value_invalid"},
		{plans.ErrSlotReference, 403, "admin_mcp.slot_reference_refused"},
		{plans.ErrSlotsUnavailable, 503, "admin_mcp.slots_unavailable"},
		{errors.New("sealing " + slotSecret), 500, "admin_mcp.plan_page_unavailable"},
	} {
		w := serve(&fakeStore{err: c.err}, &user, grants{"x"}, http.MethodPut, path+"0", `{"secret":"`+slotSecret+`"}`)
		if w.Code != c.status || codeOf(t, w) != c.code || strings.Contains(w.Body.String(), slotSecret) {
			t.Errorf("%v: %d %s", c.err, w.Code, w.Body)
		}
	}
}
