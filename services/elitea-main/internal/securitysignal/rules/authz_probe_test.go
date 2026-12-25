package rules_test

// derived.authz_probe (ADR-0058 decision 5, E2.8 #2367) against
// PostgreSQL with the test clock: its three counts in one window.

import (
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

/* ── derived.authz_probe ─────────────────────────────────────────────────── */

func probeInput(c *clock, signalType string, project int64) securitysignal.Input {
	return securitysignal.Input{
		EventID: uuid.NewString(), Time: c.Now(), Type: signalType, ProjectID: objectids.ProjectIDFromTestNumber(uint64(project)),
		Disposition: securitysignal.DispositionRejected,
		Actor:       securitysignal.InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(777), Role: "subject"},
	}
}

func crossTenant(c *clock, entity string, project int64) securitysignal.Input {
	in := probeInput(c, securitysignal.TypeCrossTenant, project)
	in.Labels = []string{securitysignal.LabelReason + "foreign_entity"}
	if entity != "" {
		in.Labels = append(in.Labels, securitysignal.LabelEntity+"conversation:"+entity)
	}
	return in
}

func denied(c *clock, route int) securitysignal.Input {
	in := probeInput(c, securitysignal.TypeAuthzDenied, 3)
	in.API = fmt.Sprintf("/api/v2/probe%d/{project_id}", route)
	return in
}

func escalation(c *clock) securitysignal.Input {
	in := probeInput(c, securitysignal.TypeEscalationRefused, 3)
	in.AttributeValue = "escalation_forbidden"
	in.Labels = []string{securitysignal.LabelCode + "escalation_forbidden"}
	return in
}

func TestThreeForeignEntitiesInTenMinutesGiveOneProbe(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	one, two := uuid.NewString(), uuid.NewString()
	ingest(t, pool, r, crossTenant(c, one, 9))
	ingest(t, pool, r, crossTenant(c, one, 9)) // the same entity again
	ingest(t, pool, r, crossTenant(c, two, 9))
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("two entities fired %d", len(got))
	}
	c.Set(identityStart.Add(9 * time.Minute))
	ingest(t, pool, r, crossTenant(c, "", 12)) // a foreign project, no entity
	got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe)
	if len(got) != 1 || !hasLabel(got[0], "half:"+rules.HalfCrossTenant) ||
		got[0].Canonical.Actor.ID != surrogateOf(t, pool, objectids.UserIDFromTestNumber(777)) {
		t.Fatalf("probes %+v", got)
	}
}

func TestTwentyDeniedRoutesGiveOneProbeAndOneRouteRepeatedGivesNone(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for range 25 {
		ingest(t, pool, r, denied(c, 0))
	}
	for n := 1; n <= 18; n++ {
		ingest(t, pool, r, denied(c, n))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("19 routes fired %d", len(got))
	}
	ingest(t, pool, r, denied(c, 19))
	got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe)
	if len(got) != 1 || !hasLabel(got[0], "half:"+rules.HalfDenied) {
		t.Fatalf("probes %+v", got)
	}
}

func TestThreeRefusedEscalationsGiveOneProbeAndTheHalvesFireOncePerWindow(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for range 2 {
		ingest(t, pool, r, escalation(c))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("two escalations fired %d", len(got))
	}
	ingest(t, pool, r, escalation(c))
	got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe)
	if len(got) != 1 || !hasLabel(got[0], "half:"+rules.HalfEscalation) {
		t.Fatalf("probes %+v", got)
	}
	// Another half reaching its threshold in the same window adds none.
	for _, e := range []string{uuid.NewString(), uuid.NewString(), uuid.NewString()} {
		ingest(t, pool, r, crossTenant(c, e, 9))
	}
	if n := len(derivedSignals(t, pool, securitysignal.TypeAuthzProbe)); n != 1 {
		t.Fatalf("%d probes in one window, want 1", n)
	}
	// Two principals never add up.
	other := escalation(c)
	other.Actor.UserID = objectids.UserIDFromTestNumber(778)
	ingest(t, pool, r, other)
	if n := len(derivedSignals(t, pool, securitysignal.TypeAuthzProbe)); n != 1 {
		t.Fatalf("another principal's one refusal fired: %d", n)
	}
}

// One stale link to a foreign entity, followed many times, fires nothing.
func TestOneForeignEntityFiresNothing(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	stale := uuid.NewString()
	for n := range 10 {
		c.Set(identityStart.Add(time.Duration(n) * 30 * time.Second))
		ingest(t, pool, r, crossTenant(c, stale, 9))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("one entity fired %d", len(got))
	}
}

// The same 20 distinct routes spread over an hour stay under 20 in every
// 10-minute window.
func TestTwentyDeniedRoutesOverAnHourFireNothing(t *testing.T) {
	pool := newPool(t, 4)
	c := newClock(identityStart)
	r := identityReplica(t, c, nil)
	for n := range 20 {
		c.Set(identityStart.Add(time.Duration(n) * 3 * time.Minute))
		ingest(t, pool, r, denied(c, n))
	}
	if got := derivedSignals(t, pool, securitysignal.TypeAuthzProbe); len(got) != 0 {
		t.Fatalf("20 routes over an hour fired %d", len(got))
	}
}
