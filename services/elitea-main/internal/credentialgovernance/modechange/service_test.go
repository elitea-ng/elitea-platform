package modechange

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// fakeStore keeps one state and one pending change in memory. Its Decide
// enforces nothing the service does not: a rule the service skips shows up as
// a change that was applied.
type fakeStore struct {
	state   *profile.ModeState
	pending *Change
	byID    map[string]Change
	created []NewChange
	decided []Decision
}

func newFakeStore(mode profile.Mode) *fakeStore {
	return &fakeStore{state: &profile.ModeState{Mode: mode, PolicyRevisionID: "rev-1", Version: 1}, byID: map[string]Change{}}
}

func (f *fakeStore) ModeState(context.Context) (profile.ModeState, error) {
	if f.state == nil {
		return profile.ModeState{}, profile.ErrNoModeState
	}
	return *f.state, nil
}

func (f *fakeStore) ExpireStale(_ context.Context, now time.Time) error {
	if f.pending != nil && f.pending.ExpiresAt != nil && !now.Before(*f.pending.ExpiresAt) {
		expired := *f.pending
		expired.State = "expired"
		f.byID[expired.ID] = expired
		f.pending = nil
	}
	return nil
}

func (f *fakeStore) Pending(context.Context) (Change, bool, error) {
	if f.pending == nil {
		return Change{}, false, nil
	}
	return *f.pending, true, nil
}

func (f *fakeStore) Get(_ context.Context, id string) (Change, error) {
	change, ok := f.byID[id]
	if !ok {
		return Change{}, ErrNotFound
	}
	return change, nil
}

func (f *fakeStore) List(context.Context, int, int) ([]Change, int64, error) { return nil, 0, nil }

func (f *fakeStore) Create(_ context.Context, change NewChange) (Change, error) {
	f.created = append(f.created, change)
	row := Change{
		ID: "chg-" + string(rune('a'+len(f.created))), FromMode: change.FromMode, ToMode: change.ToMode, Note: change.Note,
		ProposedBy: change.Proposer, State: "pending", PreflightDigest: change.PreflightDigest[:], ExpiresAt: &change.ExpiresAt,
	}
	if change.ApplyNow {
		row.State = "applied"
		f.state = &profile.ModeState{Mode: change.ToMode, PolicyRevisionID: change.ToRevisionID, Version: 2}
	} else {
		f.pending = &row
	}
	f.byID[row.ID] = row
	return row, nil
}

func (f *fakeStore) Decide(_ context.Context, decision Decision) (Change, error) {
	f.decided = append(f.decided, decision)
	row := f.byID[decision.ID]
	row.State = string(decision.Outcome)
	f.byID[row.ID] = row
	f.pending = nil
	if decision.Outcome == OutcomeApplied {
		f.state = &profile.ModeState{Mode: row.ToMode, PolicyRevisionID: "rev-1", Version: 2}
	}
	return row, nil
}

func healthy() Probes {
	ok := func(context.Context) error { return nil }
	count := func(n int64) func(context.Context) (int64, error) {
		return func(context.Context) (int64, error) { return n, nil }
	}
	return Probes{
		Revision: ok, SecretStore: ok, AuditOutbox: ok,
		UserIdentityVerified: func(context.Context) (bool, error) { return true, nil },
		GovernedWorkers:      func(context.Context) (int, int, error) { return 2, 2, nil },
		ActiveBindings:       count(3),
		WouldDeny:            func(context.Context, time.Time) (int64, error) { return 0, nil },
		PausedLegacyRuns:     count(0),
		GovernedRunsInFlight: count(0),
	}
}

const note = "Moving the platform to governed credentials."

func service(t *testing.T, store *fakeStore, probes Probes, lock bool) *Service {
	t.Helper()
	s, err := NewService(store, probes, lock, "rev-1")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOffToAuditOnlyAppliesAtOnceWithNoSecondPerson(t *testing.T) {
	store := newFakeStore(profile.ModeOff)
	s := service(t, store, healthy(), false)
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeAudit, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	if change.State != "applied" || store.state.Mode != profile.ModeAudit {
		t.Fatalf("Off to Audit only: state %q, mode %q; want applied and audit", change.State, store.state.Mode)
	}
}

func TestARiseToEnforceWaitsAndNeedsADifferentPerson(t *testing.T) {
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, healthy(), false)
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	if change.State != "pending" || store.state.Mode != profile.ModeAudit {
		t.Fatalf("a rise to Enforce must wait: state %q, mode %q", change.State, store.state.Mode)
	}
	if _, err := s.Confirm(context.Background(), "alice", change.ID, nil); !errors.Is(err, ErrSamePerson) {
		t.Fatalf("the proposer confirming = %v, want ErrSamePerson", err)
	}
	if _, err := s.Decline(context.Background(), "alice", change.ID); !errors.Is(err, ErrSamePerson) {
		t.Fatalf("the proposer declining = %v, want ErrSamePerson", err)
	}
	if _, err := s.Confirm(context.Background(), "bob", change.ID, nil); err != nil {
		t.Fatal(err)
	}
	if store.state.Mode != profile.ModeEnforce {
		t.Fatalf("mode after the confirmation = %q, want enforce", store.state.Mode)
	}
}

func TestOnlyTheProposerCancels(t *testing.T) {
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, healthy(), false)
	change, _, _ := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note})
	if _, err := s.Cancel(context.Background(), "bob", change.ID); !errors.Is(err, ErrProposerOnly) {
		t.Fatalf("another person cancelling = %v, want ErrProposerOnly", err)
	}
	if _, err := s.Cancel(context.Background(), "alice", change.ID); err != nil {
		t.Fatal(err)
	}
}

func TestALoweringNeedsASecondPerson(t *testing.T) {
	store := newFakeStore(profile.ModeEnforce)
	s := service(t, store, healthy(), false)
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeOff, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	if change.State != "pending" || !store.created[0].Weakening {
		t.Fatalf("a lowering must wait and be marked weakening: state %q, weakening %v", change.State, store.created[0].Weakening)
	}
}

func TestAFailingBlockingCheckRefusesARiseButNeverALowering(t *testing.T) {
	probes := healthy()
	probes.SecretStore = func(context.Context) error { return errors.New("down") }
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, probes, false)
	if _, preflight, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note}); !errors.Is(err, ErrPreflightBlocked) || !preflight.Blocked {
		t.Fatalf("a rise with a failing check = %v (blocked %v), want ErrPreflightBlocked", err, preflight.Blocked)
	}
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeOff, Note: note}); err != nil {
		t.Fatalf("a lowering is never blocked, got %v", err)
	}
}

func TestEnforceNeedsTheWouldDenyCountAcknowledged(t *testing.T) {
	probes := healthy()
	probes.WouldDeny = func(context.Context, time.Time) (int64, error) { return 4, nil }
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, probes, false)
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note}); !errors.Is(err, ErrAcknowledgementRequired) {
		t.Fatalf("no acknowledgement = %v, want ErrAcknowledgementRequired", err)
	}
	wrong := int64(3)
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note, AcknowledgedWouldDeny: &wrong}); !errors.Is(err, ErrAcknowledgementRequired) {
		t.Fatalf("a wrong count = %v, want ErrAcknowledgementRequired", err)
	}
	right := int64(4)
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note, AcknowledgedWouldDeny: &right})
	if err != nil {
		t.Fatal(err)
	}
	// The second person acknowledges the number they saw, too.
	if _, err := s.Confirm(context.Background(), "bob", change.ID, nil); !errors.Is(err, ErrAcknowledgementRequired) {
		t.Fatalf("a confirmation without the count = %v, want ErrAcknowledgementRequired", err)
	}
}

func TestAChangedBlockingResultRefusesTheConfirmation(t *testing.T) {
	probes := healthy()
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, probes, false)
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	// The verifier of user identity goes away between the proposal and the confirmation:
	// the blocking result is no longer the one that was proposed.
	probes.UserIdentityVerified = func(context.Context) (bool, error) { return false, nil }
	s.probes = probes
	if _, err := s.Confirm(context.Background(), "bob", change.ID, nil); !errors.Is(err, ErrPreflightBlocked) && !errors.Is(err, ErrPreflightChanged) {
		t.Fatalf("a confirmation after a blocking check changed = %v, want a refusal", err)
	}
	if store.state.Mode != profile.ModeAudit {
		t.Fatalf("the mode moved to %q though the preflight changed", store.state.Mode)
	}
}

func TestTheNoteIsBounded(t *testing.T) {
	store := newFakeStore(profile.ModeOff)
	s := service(t, store, healthy(), false)
	for name, text := range map[string]string{"short": "too short", "long": strings.Repeat("x", MaxNote+1), "blank": strings.Repeat(" ", 20)} {
		if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeAudit, Note: text}); !errors.Is(err, ErrNoteInvalid) {
			t.Errorf("%s note = %v, want ErrNoteInvalid", name, err)
		}
	}
}

func TestOneChangeWaitsAtATimeAndItExpires(t *testing.T) {
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, healthy(), false)
	clock := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	s.SetClock(func() time.Time { return clock })
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeOff, Note: note}); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("a second request = %v, want ErrPendingExists", err)
	}
	clock = clock.Add(RequestTTL + time.Minute)
	if _, err := s.Confirm(context.Background(), "bob", change.ID, nil); !errors.Is(err, ErrExpired) {
		t.Fatalf("a confirmation after the time = %v, want ErrExpired", err)
	}
}

func TestALockedDeploymentRefusesEveryProposal(t *testing.T) {
	store := newFakeStore(profile.ModeOff)
	s := service(t, store, healthy(), true)
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeAudit, Note: note}); !errors.Is(err, ErrLocked) {
		t.Fatalf("a proposal under the lock = %v, want ErrLocked", err)
	}
}

// A change proposed before the lock was switched on cannot be applied under it;
// it can still be declined or cancelled.
func TestTheLockRefusesTheConfirmationOfAnEarlierProposal(t *testing.T) {
	for name, end := range map[string]func(*Service, string) error{
		"decline": func(s *Service, id string) error { _, err := s.Decline(context.Background(), "bob", id); return err },
		"cancel":  func(s *Service, id string) error { _, err := s.Cancel(context.Background(), "alice", id); return err },
	} {
		store := newFakeStore(profile.ModeAudit)
		change, _, err := service(t, store, healthy(), false).Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note})
		if err != nil {
			t.Fatal(err)
		}
		locked := service(t, store, healthy(), true)
		if _, err := locked.Confirm(context.Background(), "bob", change.ID, nil); !errors.Is(err, ErrLocked) {
			t.Fatalf("a confirmation under the lock = %v, want ErrLocked", err)
		}
		if store.state.Mode != profile.ModeAudit {
			t.Fatalf("the mode moved to %q under the lock", store.state.Mode)
		}
		if err := end(locked, change.ID); err != nil {
			t.Fatalf("%s under the lock = %v, want it allowed", name, err)
		}
	}
}

func TestAnUnknownTargetAndTheSameModeAreRefused(t *testing.T) {
	store := newFakeStore(profile.ModeAudit)
	s := service(t, store, healthy(), false)
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: "paused", Note: note}); !errors.Is(err, ErrTargetInvalid) {
		t.Fatalf("an unknown target = %v, want ErrTargetInvalid", err)
	}
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeAudit, Note: note}); !errors.Is(err, ErrUnchanged) {
		t.Fatalf("the same mode = %v, want ErrUnchanged", err)
	}
}

func TestAMissingStateReadsAsEnforce(t *testing.T) {
	store := newFakeStore(profile.ModeOff)
	store.state = nil
	s := service(t, store, healthy(), false)
	if _, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeEnforce, Note: note}); !errors.Is(err, ErrUnchanged) {
		t.Fatalf("no stored mode and a request for Enforce = %v, want ErrUnchanged: a missing mode is Enforce", err)
	}
}

func TestADigestIgnoresCountsAndWarnings(t *testing.T) {
	a := Preflight{From: profile.ModeAudit, Target: profile.ModeEnforce, Checks: []Check{
		{ID: CheckSecretStoreReady, Status: StatusPass, Blocking: true},
		{ID: CheckWouldDenyRecent, Status: StatusWarning},
	}}
	b := a
	b.Checks = []Check{{ID: CheckSecretStoreReady, Status: StatusPass, Blocking: true}, {ID: CheckWouldDenyRecent, Status: StatusPass}}
	if a.Digest() != b.Digest() {
		t.Fatal("a warning moved the digest")
	}
	b.Checks[0].Status = StatusFail
	if a.Digest() == b.Digest() {
		t.Fatal("a blocking failure did not move the digest")
	}
}

// A lowering is confirmed even when a blocking check changed since it was
// proposed: the way back from Enforce must stay open, and a secret store that
// went down is the moment an operator steps back.
func TestALoweringIsConfirmedAfterABlockingCheckChanged(t *testing.T) {
	probes := healthy()
	store := newFakeStore(profile.ModeEnforce)
	s := service(t, store, probes, false)
	change, _, err := s.Propose(context.Background(), "alice", ProposeRequest{Target: profile.ModeAudit, Note: note})
	if err != nil {
		t.Fatal(err)
	}
	probes.SecretStore = func(context.Context) error { return errors.New("down") }
	s.probes = probes
	if _, err := s.Confirm(context.Background(), "bob", change.ID, nil); err != nil {
		t.Fatalf("a lowering after a blocking check changed = %v, want it applied", err)
	}
	if store.state.Mode != profile.ModeAudit {
		t.Fatalf("mode = %q, want audit", store.state.Mode)
	}
}
