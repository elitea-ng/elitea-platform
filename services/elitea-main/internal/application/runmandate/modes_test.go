package runmandate_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runmandate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/mandate"
)

type fixedMode profile.Mode

func (m fixedMode) Resolve(context.Context) profile.Resolution {
	return profile.Resolution{Mode: profile.Mode(m), RevisionID: "r1"}
}

// In Enforce AdmitUnattended is Admit: "no mandate, no run" and every refusal
// stand, and the authority is the mandate's.
func TestAdmitUnattendedInEnforceIsAdmit(t *testing.T) {
	for _, modes := range []runmandate.Modes{nil, fixedMode(profile.ModeEnforce), fixedMode("garbage")} {
		service := fixture().ServiceWithModes(modes)
		admitted, err := service.AdmitUnattended(context.Background(), "background", scheduleTarget("0 * * * *", "x"))
		if err != nil || !admitted.Enforced() || admitted.Authority.MandateID != "background" || admitted.Authority.SubjectUserID != objectids.UserIDFromTestNumber(42) {
			t.Fatalf("%v: admitted = %+v err=%v", modes, admitted, err)
		}
		if _, err := service.AdmitUnattended(context.Background(), "", scheduleTarget("0 * * * *", "x")); !errors.Is(err, runmandate.ErrMandateRequired) {
			t.Fatalf("%v: no mandate in Enforce: %v", modes, err)
		}
	}
}

// In Off and Audit only a mandate is a stop check and nothing else.
func TestAdmitUnattendedInOffAndAuditOnlyIsAStopCheck(t *testing.T) {
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit} {
		t.Run(string(mode), func(t *testing.T) {
			store := fixture()
			store.PutMandate("proposed", tenant, mandate.KindAutonomous, "binding-1", objectids.UserID{})
			store.Update("proposed", func(m *mandate.Mandate) { m.State = mandate.StateProposed })
			service := store.ServiceWithModes(fixedMode(mode))
			target := scheduleTarget("0 * * * *", "x")

			// A valid mandate is checked and its authority DISCARDED.
			for _, id := range []string{"auto", "background", "proposed"} {
				admitted, err := service.AdmitUnattended(context.Background(), id, target)
				if err != nil || admitted.Enforced() || admitted.Resolution.Mode != mode || admitted.Authority.MandateID != "" || !admitted.Authority.SubjectUserID.IsZero() {
					t.Fatalf("%s: admitted = %+v err=%v", id, admitted, err)
				}
			}
			// No mandate runs the legacy path, as does one that is gone.
			for _, id := range []string{"", "  ", "missing"} {
				admitted, err := service.AdmitUnattended(context.Background(), id, target)
				if err != nil || admitted.Enforced() || admitted.Authority.MandateID != "" {
					t.Fatalf("%q: admitted = %+v err=%v", id, admitted, err)
				}
			}
			// A mandate that does not cover the schedule grants nothing and
			// stops nothing here.
			if _, err := service.AdmitUnattended(context.Background(), "auto", scheduleTarget("5 5 * * *", "other")); err != nil {
				t.Fatalf("a scope mismatch stopped a mandate that grants nothing: %v", err)
			}
		})
	}
}

// A revoked, suspended or expired mandate refuses the run in every mode.
func TestAdmitUnattendedRefusesAStoppedMandateInEveryMode(t *testing.T) {
	stops := map[string]func(*mandate.Mandate){
		"revoked":   func(m *mandate.Mandate) { m.State = mandate.StateRevoked },
		"suspended": func(m *mandate.Mandate) { m.State = mandate.StateSuspended },
		"expired":   func(m *mandate.Mandate) { m.ExpiresAt = time.Now().Add(-time.Minute) },
	}
	for _, mode := range []profile.Mode{profile.ModeOff, profile.ModeAudit, profile.ModeEnforce} {
		for name, stop := range stops {
			t.Run(string(mode)+"/"+name, func(t *testing.T) {
				store := fixture()
				store.Update("auto", stop)
				service := store.ServiceWithModes(fixedMode(mode))
				_, err := service.AdmitUnattended(context.Background(), "auto", scheduleTarget("0 * * * *", "x"))
				if !errors.Is(err, runmandate.ErrMandateNotUsable) || runmandate.Code(err) != runmandate.CodeMandateNotUsable {
					t.Fatalf("err = %v, want ErrMandateNotUsable", err)
				}
				// The refusal is auditable like an Enforce one.
				if err := service.Refuse(context.Background(), scheduleTarget("0 * * * *", "x"), "auto", err); err != nil {
					t.Fatal(err)
				}
				if len(store.Refusals()) != 1 {
					t.Fatalf("refusals = %d", len(store.Refusals()))
				}
			})
		}
	}
}
