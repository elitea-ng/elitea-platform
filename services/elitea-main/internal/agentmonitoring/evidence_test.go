package agentmonitoring

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/retention"
)

type fakeEvidence struct {
	projects []objectids.ProjectID
	erased   []objectids.ProjectID
	kept     []objectids.ObjectID
	deleted  map[objectids.ProjectID]time.Time
}

func (e *fakeEvidence) Projects(context.Context) ([]objectids.ProjectID, error) {
	return e.projects, nil
}
func (e *fakeEvidence) EraseText(_ context.Context, p objectids.ProjectID, keep objectids.ObjectID) (int, error) {
	e.erased = append(e.erased, p)
	e.kept = append(e.kept, keep)
	return 2, nil
}
func (e *fakeEvidence) DeleteOlderThan(_ context.Context, p objectids.ProjectID, cutoff time.Time) (int, error) {
	if e.deleted == nil {
		e.deleted = map[objectids.ProjectID]time.Time{}
	}
	e.deleted[p] = cutoff
	return 1, nil
}

type fakePolicies struct {
	platform  retention.Policy
	overrides map[objectids.ProjectID]retention.Policy
}

func (p fakePolicies) PlatformPolicy(context.Context, retention.DataClass) (retention.Policy, error) {
	return p.platform, nil
}
func (p fakePolicies) ProjectOverrides(context.Context, retention.DataClass) (map[objectids.ProjectID]retention.Policy, error) {
	return p.overrides, nil
}

func days(n int) *int { return &n }

func sweeperOver(t *testing.T, settings *stubSettings, consents *stubConsents, store *fakeEvidence, policies fakePolicies) *EvidenceSweeper {
	t.Helper()
	gate, err := NewGate(settings, consents)
	if err != nil {
		t.Fatal(err)
	}
	sweeper, err := NewEvidenceSweeper(gate, store, policies, nil)
	if err != nil {
		t.Fatal(err)
	}
	sweeper.now = func() time.Time { return testNow }
	return sweeper
}

func granted() *stubConsents {
	return &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](3), State: "granted", DecidedBy: objectids.UserIDFromTestNumber(7), DecidedAt: testNow.Add(-time.Hour)}}
}

// A withdrawn consent, and a platform switch that went off, erase the text of
// the project; an active consent keeps it.
func TestTheSweeperErasesTheTextOfAProjectThatIsNoLongerAllowed(t *testing.T) {
	policies := fakePolicies{platform: retention.Policy{Class: retention.ClassMonitoringEvidence}}
	cases := []struct {
		name     string
		settings *stubSettings
		consents *stubConsents
		erased   bool
	}{
		{"consent active", onSettings(), granted(), false},
		{"consent revoked", onSettings(), &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](4), State: "revoked", DecidedAt: testNow}}, true},
		{"never granted", onSettings(), &stubConsents{}, true},
		{"switch off", &stubSettings{settings: PlatformSettings{EnabledSince: testNow.Add(-48 * time.Hour), Caps: DefaultCaps()}}, granted(), true},
		{"granted before the switch was last turned on", onSettings(), &stubConsents{found: true, record: ConsentRecord{ID: objectids.V4FromTestNumber[objectids.ObjectID](4), State: "granted", DecidedAt: testNow.Add(-72 * time.Hour)}}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			store := &fakeEvidence{projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1)}}
			result, err := sweeperOver(t, c.settings, c.consents, store, policies).Pass(t.Context())
			// A pass always asks: with a consent that allows reading it keeps the
			// results of runs under that consent and erases the rest; without
			// one it keeps none.
			wantKeep := objectids.ObjectID{}
			if !c.erased {
				wantKeep = objectids.V4FromTestNumber[objectids.ObjectID](3)
			}
			if err != nil || len(store.erased) != 1 || store.kept[0] != wantKeep {
				t.Fatalf("result = %+v err = %v erased = %v kept = %v, want keep %d", result, err, store.erased, store.kept, wantKeep)
			}
		})
	}
}

// A consent that cannot be read erases nothing: the next pass asks again, and
// the run path is closed on the same error.
func TestTheSweeperErasesNothingOnAConsentItCannotRead(t *testing.T) {
	consents := &stubConsents{err: errors.New("unreachable")}
	store := &fakeEvidence{projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1)}}
	result, err := sweeperOver(t, onSettings(), consents, store, fakePolicies{platform: retention.Policy{Class: retention.ClassMonitoringEvidence}}).Pass(t.Context())
	if err != nil || len(store.erased) != 0 || result.Skipped != 1 {
		t.Fatalf("result = %+v err = %v erased = %v", result, err, store.erased)
	}
}

// The age sweep deletes past the platform maximum, a project may only shorten
// it, and keep-forever deletes nothing.
func TestTheAgeSweepFollowsThePolicyAndAProjectMayOnlyShortenIt(t *testing.T) {
	store := &fakeEvidence{projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(2), objectids.ProjectIDFromTestNumber(3)}}
	policies := fakePolicies{
		platform:  retention.Policy{Class: retention.ClassMonitoringEvidence, MaxAgeDays: days(180), AllowProjectOverride: true},
		overrides: map[objectids.ProjectID]retention.Policy{objectids.ProjectIDFromTestNumber(2): {Class: retention.ClassMonitoringEvidence, MaxAgeDays: days(30)}, objectids.ProjectIDFromTestNumber(3): {Class: retention.ClassMonitoringEvidence, MaxAgeDays: days(400)}},
	}
	if _, err := sweeperOver(t, onSettings(), granted(), store, policies).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := store.deleted[objectids.ProjectIDFromTestNumber(1)]; !got.Equal(testNow.AddDate(0, 0, -180)) {
		t.Fatalf("project 1 cutoff = %v", got)
	}
	if got := store.deleted[objectids.ProjectIDFromTestNumber(2)]; !got.Equal(testNow.AddDate(0, 0, -30)) {
		t.Fatalf("project 2 cutoff = %v", got)
	}
	if got := store.deleted[objectids.ProjectIDFromTestNumber(3)]; !got.Equal(testNow.AddDate(0, 0, -180)) {
		t.Fatalf("a longer project value must not outlive the platform's: %v", got)
	}
	forever := &fakeEvidence{projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1)}}
	if _, err := sweeperOver(t, onSettings(), granted(), forever, fakePolicies{platform: retention.Policy{Class: retention.ClassMonitoringEvidence}}).Pass(t.Context()); err != nil || len(forever.deleted) != 0 {
		t.Fatalf("keep forever deleted %v err = %v", forever.deleted, err)
	}
}

func TestTheSweeperDoesNothingInAMaintenanceWindow(t *testing.T) {
	store := &fakeEvidence{projects: []objectids.ProjectID{objectids.ProjectIDFromTestNumber(1)}}
	sweeper := sweeperOver(t, onSettings(), &stubConsents{}, store, fakePolicies{platform: retention.Policy{Class: retention.ClassMonitoringEvidence, MaxAgeDays: days(1)}})
	sweeper.WithPause(func(context.Context) (bool, error) { return true, nil })
	if _, err := sweeper.Pass(t.Context()); err != nil || len(store.erased) != 0 || len(store.deleted) != 0 {
		t.Fatalf("erased %v deleted %v err = %v", store.erased, store.deleted, err)
	}
}
