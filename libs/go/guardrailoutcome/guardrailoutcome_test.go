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

// TestPromptAttackTable covers every origin by every combination of found_in
// labels (ADR-0058 decision 3, E1.6b): the one table the gateway and the
// reconcile routine type a prompt-attack verdict with.
func TestPromptAttackTable(t *testing.T) {
	origins := []string{"", OriginServer, OriginClient, OriginClientAttested, "elsewhere"}
	foundIns := [][]string{
		nil,
		{FoundInUserTurn},
		{FoundInToolResult},
		{FoundInEnvelope},
		{FoundInToolResult, FoundInEnvelope},
		{FoundInUserTurn, FoundInEnvelope},
		{FoundInUserTurn, FoundInToolResult},
		{FoundInUserTurn, FoundInToolResult, FoundInEnvelope},
		{FoundInSelfSupplied},
		{FoundInSelfSupplied, FoundInEnvelope},
		{FoundInSelfSupplied, FoundInToolResult},
		{FoundInUserTurn, FoundInSelfSupplied},
	}
	for _, origin := range origins {
		for _, found := range foundIns {
			labels := []string{LabelSlotPromptInjection, ConfidenceLabel(ConfidenceMedium)}
			if origin != "" {
				labels = append(labels, OriginLabel(origin))
			}
			untrusted, own := false, false
			for _, f := range found {
				labels = append(labels, FoundInLabel(f))
				if f == FoundInUserTurn || f == FoundInSelfSupplied {
					own = true
				} else {
					untrusted = true
				}
			}
			var wantType, wantOrigin, wantRole string
			wantOK := true
			switch {
			case origin == OriginClient:
				wantType, wantOrigin, wantRole = SignalJailbreak, OriginClient, ActorSubject
			case origin == OriginClientAttested && untrusted && !own:
				// A registered desktop's signed request (E9.11b).
				wantType, wantOrigin, wantRole = SignalPromptInjection, OriginClientAttested, ActorAffected
			case origin == OriginClientAttested:
				wantType, wantOrigin, wantRole = SignalJailbreak, OriginClient, ActorSubject
			case origin != OriginServer:
				wantOK = false
			case untrusted && !own:
				wantType, wantOrigin, wantRole = SignalPromptInjection, OriginServer, ActorAffected
			default:
				wantType, wantOrigin, wantRole = SignalJailbreak, OriginServer, ActorSubject
			}
			typ, o, role, ok := PromptAttack(labels)
			if typ != wantType || o != wantOrigin || role != wantRole || ok != wantOK {
				t.Errorf("%v: %q %q %q %v, want %q %q %q %v", labels, typ, o, role, ok, wantType, wantOrigin, wantRole, wantOK)
			}
			m, mok := MapVerdict(DetectorTypeHTTP, labels, Flagged)
			if mok != wantOK || (wantOK && (m.Type != wantType || m.Origin != wantOrigin || m.ActorRole != wantRole || m.Detector != DetectorClassifier)) {
				t.Errorf("MapVerdict %v: %+v %v", labels, m, mok)
			}
		}
	}
}

// A prompt-attack verdict of a regex is a custom pattern; a data detector
// type never types one; a failure stays a failure.
func TestPromptAttackDetectorClasses(t *testing.T) {
	labels := []string{LabelPromptInjection, OriginLabel(OriginServer), FoundInLabel(FoundInEnvelope)}
	if m, ok := MapVerdict(DetectorTypeRegex, labels, Blocked); !ok || m.Detector != DetectorCustomPattern || m.Type != SignalPromptInjection {
		t.Fatalf("regex: %+v %v", m, ok)
	}
	for _, dt := range []string{DetectorTypeSecrets, DetectorTypePersonalData, DetectorTypePresidio, "unknown"} {
		if m, ok := MapVerdict(dt, labels, Blocked); ok {
			t.Errorf("%s typed a prompt attack: %+v", dt, m)
		}
	}
	if m, ok := MapVerdict(DetectorTypeHTTP, append(labels, "detector_error"), ErrorClosed); !ok || m.Type != SignalGuardrailUnavailable {
		t.Fatalf("failure: %+v %v", m, ok)
	}
	for _, l := range []string{OriginLabel(OriginServer), FoundInLabel(FoundInUserTurn), LabelSlotPromptInjection, ConfidenceLabel(ConfidenceHigh)} {
		if !IsSystemLabel(l) {
			t.Errorf("%s is not a system label", l)
		}
	}
	if IsSystemLabel(LabelPromptInjection) || IsSystemLabel("pii:email") {
		t.Error("a finding label is a system label")
	}
}

func TestLeadingLabel(t *testing.T) {
	for l, want := range map[string]bool{
		"confidence:medium": true, "claimed_part:envelope": true, "origin:server": true, "found_in:tool_result": true,
		"prompt_injection": false, "slot:prompt_injection": false, "pii:email": false,
	} {
		if got := LeadingLabel(l); got != want {
			t.Errorf("LeadingLabel(%q) = %v, want %v", l, got, want)
		}
	}
}

// The built-in injection heuristic (E1.11, issue 2352) is its own detector
// class, declared low: its prompt attacks are typed like any other and
// carry the heuristic's class, never the classifier's.
func TestInjectionHeuristicClassIsLow(t *testing.T) {
	if c, ok := DetectorConfidence(DetectorInjectionHeuristic); !ok || c != ConfidenceLow {
		t.Fatalf("injection-heuristic confidence %q %v, want low", c, ok)
	}
	labels := []string{LabelPromptInjection, LabelSlotPromptInjection, OriginLabel(OriginServer), FoundInLabel(FoundInToolResult)}
	m, ok := MapVerdict(DetectorTypeInjectionHeuristic, labels, Flagged)
	if !ok || m.Type != SignalPromptInjection || m.Detector != DetectorInjectionHeuristic || m.ActorRole != ActorAffected {
		t.Fatalf("heuristic injection: %+v %v", m, ok)
	}
	labels = []string{LabelPromptInjection, OriginLabel(OriginClient), FoundInLabel(FoundInUserTurn)}
	if m, ok := MapVerdict(DetectorTypeInjectionHeuristic, labels, Flagged); !ok || m.Type != SignalJailbreak || m.Detector != DetectorInjectionHeuristic {
		t.Fatalf("heuristic jailbreak: %+v %v", m, ok)
	}
}
