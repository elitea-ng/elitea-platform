package securitysignal

// The authentication refusals of Main's request path (ADR-0058 E2.1 #2357,
// E2.2 #2358) through the access refusal sink.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

func TestAuthnRefusalsBecomeRegisteredSignals(t *testing.T) {
	failed, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: "bad_credentials", Plane: "form",
		AccountIdentifier: "admin@example.test", ClientKey: "203.0.113.7", Route: "/auth/login",
	})
	if !ok || failed.Type != "access.authn_failed" || failed.Disposition != DispositionRejected ||
		!slices.Equal(failed.Labels, []string{LabelReason + "bad_credentials", LabelPlane + "form"}) ||
		failed.Actor.Type != "unknown" || failed.AccountIdentifier != "admin@example.test" || !failed.AccountIsTarget ||
		failed.ClientKey != "203.0.113.7" {
		t.Fatalf("failed sign-in = %+v (ok %v)", failed, ok)
	}
	if err := checkInputShape(failed); err != nil {
		t.Fatalf("the failed sign-in input is refused: %v", err)
	}

	suspended, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{
		Kind: accesssignal.KindAuthnFailed, Reason: "account_suspended", UserGUID: objectids.UserIDFromTestNumber(42), AccountIdentifier: "ignored@example.test",
	})
	if !ok || suspended.Actor != (InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(42), Role: "subject"}) ||
		suspended.AccountIdentifier != "" || suspended.AccountIsTarget {
		t.Fatalf("an account that acted = %+v", suspended)
	}

	throttled, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{
		Kind: accesssignal.KindAuthnThrottled, Stage: "oidc_callback", Plane: "oidc", ClientKey: "198.51.100.0/24",
	})
	if !ok || throttled.Type != "access.authn_throttled" || throttled.Disposition != DispositionThrottled ||
		!slices.Equal(throttled.Labels, []string{LabelStage + "oidc_callback", LabelPlane + "oidc"}) {
		t.Fatalf("throttled = %+v", throttled)
	}
	if err := checkInputShape(throttled); err != nil {
		t.Fatalf("the throttled input is refused: %v", err)
	}

	// The registry admits each disposition and severity.
	for _, in := range []Input{failed, throttled} {
		if _, err := Builtin().DefaultSeverity(in.Type, in.Disposition, in.AttributeValue); err != nil {
			t.Fatalf("%s with %s is not registered: %v", in.Type, in.Disposition, err)
		}
	}

	for name, refusal := range map[string]accesssignal.Refusal{
		"a failure without a reason":   {Kind: accesssignal.KindAuthnFailed},
		"a throttle without its stage": {Kind: accesssignal.KindAuthnThrottled},
	} {
		if _, ok := DeriveAccessRefusalSignal(refusal); ok {
			t.Errorf("%s became a signal", name)
		}
	}
}

func TestAuthnRefusalsTakeThePreAuthenticationBudget(t *testing.T) {
	for _, testCase := range []struct {
		refusal accesssignal.Refusal
		want    Budget
	}{
		{accesssignal.Refusal{Kind: accesssignal.KindAuthnFailed}, BudgetPreAuth},
		{accesssignal.Refusal{Kind: accesssignal.KindAuthnFailed, UserGUID: objectids.UserIDFromTestNumber(9)}, BudgetPreAuth},
		{accesssignal.Refusal{Kind: accesssignal.KindAuthnThrottled}, BudgetPreAuth},
		{accesssignal.Refusal{Kind: accesssignal.KindAuthnFailed, UserGUID: objectids.UserIDFromTestNumber(9), Authenticated: true}, BudgetAuthenticated},
		{accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied}, BudgetAuthenticated},
	} {
		if got := BudgetOfRefusal(testCase.refusal); got != testCase.want {
			t.Errorf("BudgetOfRefusal(%+v) = %v, want %v", testCase.refusal, got, testCase.want)
		}
	}
}

// A flood of failed sign-ins naming one person, from one client, takes one
// pre-authentication entry per second: the person is the affected account
// of each (never the actor), the authenticated budget the person's own
// signals use is untouched, and no signal reads as the person acting.
func TestAFloodNamingOnePersonIsAggregatedAndNeverNamesThemTheActor(t *testing.T) {
	ing := &fakeBatchIngester{}
	ticker := newManualTicker()
	clock := preAuthEpoch
	b, reader := newTestBuffer(t, ing, BufferConfig{Ticker: ticker.seam, Now: func() time.Time { return clock }})
	b.preauth = newPreAuthTable(PreAuthAggregation{}, nil, nil)
	sink := AccessRefusalSignals{Buffer: b}
	for n := range 1000 {
		clock = preAuthEpoch.Add(time.Duration(n) * 2 * time.Millisecond) // 2 seconds
		sink.AccessRefused(accesssignal.Refusal{
			Kind: accesssignal.KindAuthnFailed, Reason: "bad_credentials", Plane: "form",
			AccountIdentifier: "victim@example.test", ClientKey: "203.0.113.7", Time: clock,
		})
	}
	// The person's own authenticated signal still finds room.
	if !b.Offer(BudgetAuthenticated, bufferedInput(TypeAuthzDenied)) {
		t.Fatal("the authenticated budget refused a signal during the flood")
	}
	if got := droppedCounts(t, reader); len(got) != 0 {
		t.Fatalf("dropped %v", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)
	if err := b.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var failures []Input
	for _, in := range ing.snapshot() {
		if in.Type == "access.authn_failed" {
			failures = append(failures, in)
		}
	}
	if len(failures) != 2 || weightOf(failures) != 1000 {
		t.Fatalf("stored %d entries for %d signals, want 2 for 1000", len(failures), weightOf(failures))
	}
	for _, in := range failures {
		if in.Actor.Type != "unknown" || !in.Actor.UserID.IsZero() || !in.AccountIsTarget ||
			in.AccountIdentifier != "victim@example.test" || in.ClientKey != "203.0.113.7" {
			t.Fatalf("entry = %+v, want an unknown actor, the person as affected account and the client key", in)
		}
	}
}

func TestAccountIsTargetIsRefusedBesideAnotherTarget(t *testing.T) {
	in := validInput()
	in.Type, in.Disposition, in.ProjectID = "access.authn_failed", DispositionRejected, objectids.ProjectIDFromTestNumber(uint64(0))
	in.Actor = InputActor{Type: "unknown", Role: "subject"}
	in.AccountIdentifier, in.AccountIsTarget = "person@example.test", true
	if err := checkInputShape(in); err != nil {
		t.Fatalf("an account target is refused: %v", err)
	}
	in.TargetUserID = objectids.UserIDFromTestNumber(5)
	if err := checkInputShape(in); err == nil {
		t.Fatal("an account target beside a target user id was accepted")
	}
}
