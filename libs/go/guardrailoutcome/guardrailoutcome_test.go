package guardrailoutcome

import (
	"slices"
	"testing"
)

// adrDispositions is the list of ADR-0058 decision 1 (`signal.disposition`),
// copied from the ADR so that a change of Dispositions is a deliberate edit
// of two places.
var adrDispositions = []string{
	"blocked", "masked", "flagged", "warned", "approval_required", "rejected",
	"throttled", "suspended", "error_open", "error_closed", "observed",
}

func TestDispositionsAreTheADRList(t *testing.T) {
	if !slices.Equal(Dispositions(), adrDispositions) {
		t.Fatalf("Dispositions() = %v, ADR-0058 lists %v", Dispositions(), adrDispositions)
	}
}

// Every outcome has a disposition, except pass, which has an explicit none,
// and every disposition is one of the ADR.
func TestEveryOutcomeHasADisposition(t *testing.T) {
	for _, o := range Outcomes() {
		d, ok := Disposition(o)
		if o == Pass {
			if ok || d != "" {
				t.Fatalf("pass maps to %q: a pass is never a signal", d)
			}
			continue
		}
		if !ok {
			t.Fatalf("outcome %q has no disposition", o)
		}
		if !slices.Contains(adrDispositions, d) {
			t.Fatalf("outcome %q maps to %q, which is not an ADR-0058 disposition", o, d)
		}
	}
	if d, ok := Disposition("nonsense"); ok || d != "" {
		t.Fatalf("a value that is not an outcome maps to %q", d)
	}
}

func TestSubsetsAreOutcomes(t *testing.T) {
	for name, set := range map[string][]string{
		"notice": NoticeOutcomes(), "hit": HitOutcomes(), "refusal": RefusalOutcomes(), "warning": WarningOutcomes(),
	} {
		for _, o := range set {
			if !IsOutcome(o) {
				t.Fatalf("%s subset names %q, which is not an outcome", name, o)
			}
		}
	}
	// The evaluation figures split the hits into refused, masked and
	// warned: the three groups are disjoint and cover the hits exactly.
	groups := slices.Concat(RefusalOutcomes(), []string{Masked}, WarningOutcomes())
	sortedGroups, sortedHits := slices.Sorted(slices.Values(groups)), slices.Sorted(slices.Values(HitOutcomes()))
	if !slices.Equal(sortedGroups, sortedHits) {
		t.Fatalf("refusal+masked+warning = %v, hits = %v", sortedGroups, sortedHits)
	}
}

// The recorded hit decision, one case per outcome.
func TestHitDecision(t *testing.T) {
	want := map[string]bool{
		Pass: false, Flagged: true, Warned: true, Masked: true, Blocked: true, ErrorOpen: false, ErrorClosed: true,
	}
	for _, o := range Outcomes() {
		w, ok := want[o]
		if !ok {
			t.Fatalf("outcome %q has no recorded hit decision", o)
		}
		if IsHit(o) != w {
			t.Fatalf("IsHit(%q) = %v, want %v", o, IsHit(o), w)
		}
	}
}

func TestFailModes(t *testing.T) {
	cases := []struct {
		named   string
		actions []string
		want    string
	}{
		{"", nil, FailOpen},
		{"", []string{ActionFlag, ActionWarn}, FailOpen},
		{"", []string{ActionFlag, ActionBlock}, FailClosed},
		{"", []string{ActionMask}, FailClosed},
		{"", []string{"unknown"}, FailClosed},
		{FailOpen, []string{ActionBlock}, FailOpen},
		{FailClosed, []string{ActionFlag}, FailClosed},
		{"sideways", []string{ActionFlag}, FailOpen},
	}
	for _, c := range cases {
		if got := EffectiveFailMode(c.named, c.actions...); got != c.want {
			t.Errorf("EffectiveFailMode(%q, %v) = %q, want %q", c.named, c.actions, got, c.want)
		}
	}
}

func TestIsAction(t *testing.T) {
	for _, a := range Actions() {
		if !IsAction(a) {
			t.Fatal(a)
		}
	}
	if IsAction("allow") || IsOutcome("allowed") || IsNotice(Flagged) || !IsNotice(ErrorClosed) {
		t.Fatal("membership")
	}
}

// TestClaimedPartLabelNeverChangesTheType: the claimed_part label of a
// request that is not trusted (ADR-0058 E1.6a) is a system label, so a
// personal-data-only verdict stays personal data.
func TestClaimedPartLabelNeverChangesTheType(t *testing.T) {
	for _, kind := range []string{"tool_result", "envelope", "user_turn"} {
		labels := []string{"pii:email", LabelClaimedPartPrefix + kind}
		with, ok1 := MapVerdict(DetectorTypeHTTP, labels, "flagged")
		without, ok2 := MapVerdict(DetectorTypeHTTP, labels[:1], "flagged")
		if !ok1 || !ok2 || with != without || with.Type != SignalPII {
			t.Fatalf("%s: with %+v, without %+v", kind, with, without)
		}
	}
}
