package llmproxy

// budget_admission_reuse_test.go — one snapshot read per budget decision
// (ADR-0075, issue 4852).
//
// A billed chat call read the budget up to six times: the admission read of the
// project and of the member, the "before" read of each for the soft-alert
// crossing, and the "after" read of each. The "before" value is what the
// admission read already found, so the bill takes it from there. The "after"
// read stays: the increment moved the counter, and the global alert switch is
// read inside it, on every bill, never from a copy.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/failmode"
)

// reuseGate counts the reads per scope. Every scope is below its threshold
// until it is billed, and near it afterwards: the bill is the crossing. The
// alert switch is read from alertsDisabled at EVERY read, like the real
// snapshot does.
type reuseGate struct {
	mu             sync.Mutex
	reads          map[string]int
	billed         map[string]bool
	claimed        map[string]bool
	alertsDisabled bool
}

func newReuseGate() *reuseGate {
	return &reuseGate{reads: map[string]int{}, billed: map[string]bool{}, claimed: map[string]bool{}}
}

func (g *reuseGate) CheckBudget(_ context.Context, _ objectids.ProjectID, scope, scopeID string, _, _ int64) (failmode.Decision, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.reads[scope]++
	return failmode.Decision{
		Verdict:            failmode.Allow,
		State:              failmode.StateNATSHealthy,
		SoftThresholdNear:  g.billed[scope+scopeID],
		SoftAlertsDisabled: g.alertsDisabled,
	}, nil
}

func (g *reuseGate) UpdateUsage(_ context.Context, _ objectids.ProjectID, scope, scopeID, _ string, _, _, _ int64, _ *failmode.UsageDimensions) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.billed[scope+scopeID] = true
	return nil
}

// TryAlertCooldown is atomic: the first claim of a (scope, id) wins, as the
// real one's create-if-absent does.
func (g *reuseGate) TryAlertCooldown(_ context.Context, scope, scopeID string, _ int64) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	key := scope + "/" + scopeID
	if g.claimed[key] {
		return false, nil
	}
	g.claimed[key] = true
	return true, nil
}

func (g *reuseGate) readCount(scope string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[scope]
}

// serveBilledChat serves one billed chat call of project 42 and member 7 and
// waits for the billing goroutine. withHolds attaches the request scope that
// the router mounts on every route (DegradedHoldsScope); without it the bill
// has no admission of its own and reads the "before" value, as a metered settle
// does.
func serveBilledChat(t *testing.T, h *Handler, withHolds bool) {
	t.Helper()
	req := memberChatRequest(t, "00000000-0000-0000-0000-000000000042", uid(7))
	rec := httptest.NewRecorder()
	if withHolds {
		holds := failmode.NewHolds()
		defer holds.End()
		req = req.WithContext(failmode.WithHolds(req.Context(), holds))
	}
	h.Chat(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body %s", rec.Code, rec.Body.String())
	}
	h.DrainBilling()
}

func newReuseHandler(gate BudgetChecker, pub *recordingAlertPublisher) *Handler {
	router := &trackingRouter{}
	router.chatResp = &schemas.BifrostChatResponse{
		ID:    "served",
		Usage: &schemas.BifrostLLMUsage{PromptTokens: 10, CompletionTokens: 20},
	}
	return newTestHandler(router, nil, nil,
		WithBudgetGate(gate, &fakeCostEstimator{totalNano: 500_000}),
		WithAlertEventPublisher(pub))
}

// The count of reads per call: six before (admission, before, after, for the
// project and for the member), four now. The control without an admission of
// its own keeps the six: its "before" value has to be read.
func TestABilledCallReadsTheBudgetFourTimesNotSix(t *testing.T) {
	gate := newReuseGate()
	pub := &recordingAlertPublisher{}
	serveBilledChat(t, newReuseHandler(gate, pub), true)
	if p, m := gate.readCount(failmode.ScopeProject), gate.readCount(failmode.ScopeUser); p != 2 || m != 2 {
		t.Fatalf("reads per call: project %d, member %d; want 2 and 2 (admission, after the increment)", p, m)
	}
	// The crossing was still found, for both scopes.
	if got := len(pub.published()); got != 2 {
		t.Fatalf("%d soft alerts, want 2 (project and member): the crossing must still be found from the admission value", got)
	}

	control := newReuseGate()
	controlPub := &recordingAlertPublisher{}
	serveBilledChat(t, newReuseHandler(control, controlPub), false)
	if p, m := control.readCount(failmode.ScopeProject), control.readCount(failmode.ScopeUser); p != 3 || m != 3 {
		t.Fatalf("control reads per call without an admission: project %d, member %d; want 3 and 3", p, m)
	}
	if got := len(controlPub.published()); got != 2 {
		t.Fatalf("control: %d soft alerts, want 2", got)
	}
}

// Two calls that cross the threshold together send ONE alert for each scope:
// the cooldown claim is one atomic step.
func TestTwoCallsCrossingTogetherSendOneAlertPerScope(t *testing.T) {
	gate := newReuseGate()
	pub := &recordingAlertPublisher{}
	h := newReuseHandler(gate, pub)

	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := memberChatRequest(t, "00000000-0000-0000-0000-000000000042", uid(7))
			holds := failmode.NewHolds()
			defer holds.End()
			h.Chat(httptest.NewRecorder(), req.WithContext(failmode.WithHolds(req.Context(), holds)))
		}()
	}
	wg.Wait()
	h.DrainBilling()

	perScope := map[string]int{}
	for _, event := range pub.published() {
		perScope[decodeSoftAlert(t, event.envelope).Scope]++
	}
	if perScope[budgetScopeProject] != 1 || perScope[budgetScopeUser] != 1 {
		t.Fatalf("alerts per scope = %v, want one project alert and one member alert", perScope)
	}
}

// Changing the alert switch takes effect on the very next call: the admission
// value is used only as the "before" value, and the switch is read inside the
// fresh read after the increment, on every call.
func TestTheAlertSwitchTakesEffectOnTheNextCall(t *testing.T) {
	gate := newReuseGate()
	pub := &recordingAlertPublisher{}
	h := newReuseHandler(gate, pub)

	gate.mu.Lock()
	gate.alertsDisabled = true
	gate.mu.Unlock()
	serveBilledChat(t, h, true)
	if got := len(pub.published()); got != 0 {
		t.Fatalf("%d alerts with the switch off, want none", got)
	}

	// A new spend period for the gate's memory: forget what was billed and
	// claimed, so the next call crosses again, and turn the switch on.
	gate.mu.Lock()
	gate.alertsDisabled = false
	gate.billed = map[string]bool{}
	gate.claimed = map[string]bool{}
	gate.mu.Unlock()
	// A handler that has drained its billing is done; the next call is a new
	// handler on the same gate, as a restart would be.
	serveBilledChat(t, newReuseHandler(gate, pub), true)
	if got := len(pub.published()); got != 2 {
		t.Fatalf("%d alerts on the call after the switch was turned on, want 2", got)
	}
}
