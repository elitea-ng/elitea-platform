package rules_test

// Unit tests of the rule evaluator (issue #2355): registration, group keys,
// the confidence floor and tuning. No database.

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

func entry(role string) securitysignal.Entry {
	return securitysignal.Entry{
		EventID: "00000000-0000-4000-8000-000000000001", ProjectID: objectids.ProjectIDFromTestNumber(7),
		Actor:       securitysignal.Actor{Type: "user", ID: "5e0d3c1a-9f2b-4c7e-a1d8-3b6f2e9c0a47", Role: role},
		Correlation: &securitysignal.Correlation{CorrelationID: "run-1"},
		Signal: securitysignal.Signal{
			Type: "content.prompt_injection", Category: "content", Origin: securitysignal.OriginServer,
			Confidence: securitysignal.ConfidenceMedium,
			Provenance: &securitysignal.SignalProvenance{Kind: "retrieval", DocumentID: "doc-1", Author: "a1b2", Digest: "d1"},
		},
	}
}

func TestTheGroupKeyCannotBeBuiltFromAnAffectedActor(t *testing.T) {
	if _, ok := rules.BySubject(entry("affected")); ok {
		t.Fatal("BySubject built a group key from an affected actor")
	}
	if _, ok := rules.BySubject(entry("")); ok {
		t.Fatal("BySubject built a group key from an actor with no role")
	}
	unknown := entry("subject")
	unknown.Actor = securitysignal.Actor{Type: "unknown", ID: securitysignal.WithheldActorID, Role: "subject"}
	if _, ok := rules.BySubject(unknown); ok {
		t.Fatal("BySubject grouped a withheld person")
	}
	if k, ok := rules.BySubject(entry("subject")); !ok || k.IsZero() || k.Kinds() != "subject" {
		t.Fatalf("BySubject refused the subject: %v %v", k, ok)
	}
	if _, ok := rules.Compose(rules.GroupKey{}); ok {
		t.Fatal("Compose accepted a zero key")
	}

	// Compile-time half: GroupKey has no exported field (no literal can fill
	// it), and every exported function that returns one takes only an entry
	// or group keys, so no code path can hand it an actor, a user id or a
	// string.
	typ := reflect.TypeFor[rules.GroupKey]()
	for n := range typ.NumField() {
		if f := typ.Field(n); f.IsExported() {
			t.Fatalf("GroupKey has an exported field %s", f.Name)
		}
	}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, de := range entries {
		name := de.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() || fn.Type.Results == nil {
				continue
			}
			returnsKey := false
			for _, r := range fn.Type.Results.List {
				if id, ok := r.Type.(*ast.Ident); ok && id.Name == "GroupKey" {
					returnsKey = true
				}
			}
			if !returnsKey {
				continue
			}
			for _, p := range fn.Type.Params.List {
				switch pt := p.Type.(type) {
				case *ast.SelectorExpr:
					if pt.Sel.Name == "Entry" {
						continue
					}
				case *ast.Ellipsis:
					if id, ok := pt.Elt.(*ast.Ident); ok && id.Name == "GroupKey" {
						continue
					}
				}
				t.Errorf("%s: %s builds a GroupKey from a parameter that is not an entry or a group key", name, fn.Name.Name)
			}
		}
	}
}

func TestClaimedProvenanceGivesNoGroupKey(t *testing.T) {
	e := entry("affected")
	yes := true
	e.Signal.Provenance.Claimed = &yes
	for name, by := range map[string]func(securitysignal.Entry) (rules.GroupKey, bool){
		"provenance": rules.ByProvenance, "digest": rules.ByDigest, "author": rules.ByAuthor,
	} {
		if _, ok := by(e); ok {
			t.Errorf("%s built a group key from claimed provenance", name)
		}
	}
	e.Signal.Provenance.Claimed = nil
	for name, by := range map[string]func(securitysignal.Entry) (rules.GroupKey, bool){
		"provenance": rules.ByProvenance, "digest": rules.ByDigest, "author": rules.ByAuthor,
	} {
		if _, ok := by(e); !ok {
			t.Errorf("%s refused server provenance", name)
		}
	}
}

func testRegistry(t *testing.T, derived ...string) *securitysignal.Registry {
	t.Helper()
	r := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		if err := r.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range derived {
		if err := r.Register(securitysignal.Type{
			Name: name, Title: "fixture", Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
			Severity: []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityHigh}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func fixture(id string) rules.Rule {
	return rules.Rule{
		ID: id, Title: "fixture", Types: []string{"content.prompt_injection"},
		GroupBy: rules.GroupByUser,
		Groups: func(e securitysignal.Entry) []rules.Group {
			k, ok := rules.BySubject(e)
			if !ok {
				return nil
			}
			return []rules.Group{{Key: k}}
		},
		Member: rules.MemberRun, Threshold: 3, Window: time.Hour, MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func TestRegistrationChecksTheRuleAndHasNoUnregister(t *testing.T) {
	s := rules.NewSet()
	if err := s.Register(fixture("derived.fixture_rule")); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(fixture("derived.fixture_rule")); err == nil {
		t.Fatal("a rule was registered twice")
	}
	bad := map[string]func(*rules.Rule){
		"not derived":        func(r *rules.Rule) { r.ID = "content.fixture" },
		"counts derived":     func(r *rules.Rule) { r.Types = []string{"derived.other"} },
		"threshold 0":        func(r *rules.Rule) { r.Threshold = 0 },
		"threshold too high": func(r *rules.Rule) { r.Threshold = rules.MaxThreshold + 1 },
		"window too short":   func(r *rules.Rule) { r.Window = time.Second },
		"window too long":    func(r *rules.Rule) { r.Window = rules.MaxWindow + time.Hour },
		"no confidence":      func(r *rules.Rule) { r.MinConfidence = "" },
		"no member":          func(r *rules.Rule) { r.Member = nil },
		"no title":           func(r *rules.Rule) { r.Title = " " },
		"no group key":       func(r *rules.Rule) { r.GroupBy = "" },
		"unknown group key":  func(r *rules.Rule) { r.GroupBy = "person" },
	}
	for name, mutate := range bad {
		r := fixture("derived.fixture_bad")
		mutate(&r)
		if err := s.Register(r); err == nil {
			t.Errorf("%s: registered", name)
		}
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[*rules.Set](), reflect.TypeFor[*rules.Evaluator]()} {
		for n := range typ.NumMethod() {
			m := typ.Method(n)
			for _, word := range []string{"Unregister", "Remove", "Delete", "Drop"} {
				if strings.Contains(m.Name, word) {
					t.Errorf("%s has a method %s: a rule must not be removable", typ, m.Name)
				}
			}
		}
	}
}

func TestNewRefusesARuleWhoseDerivedTypeIsNotRegistered(t *testing.T) {
	s := rules.NewSet()
	if err := s.Register(fixture("derived.fixture_unregistered")); err != nil {
		t.Fatal(err)
	}
	if _, err := rules.New(rules.Config{Rules: s, Registry: testRegistry(t)}); err == nil {
		t.Fatal("an evaluator was built over a rule whose derived type is not registered")
	}
	if _, err := rules.New(rules.Config{Rules: s, Registry: testRegistry(t, "derived.fixture_unregistered")}); err != nil {
		t.Fatal(err)
	}
}

func TestTheDefaultEvaluatorBuildsOverTheBuiltinRegistry(t *testing.T) {
	if _, err := rules.New(rules.Config{}); err != nil {
		t.Fatalf("the platform's rules do not fit the platform registry: %v", err)
	}
}

type overrides map[string]rules.Override

func (o overrides) RuleOverride(id string) (rules.Override, bool) { v, ok := o[id]; return v, ok }

// A rule registered from another package (this external test package,
// standing in for ADR-0059 R1.11's) is listed with its defaults and the
// values in effect; an out-of-bounds override field is ignored, the others
// apply.
func TestARuleFromAnotherPackageIsListedTunableAndKeptWhenDisabled(t *testing.T) {
	s := rules.NewSet()
	if err := s.Register(fixture("derived.fixture_spread")); err != nil {
		t.Fatal(err)
	}
	six, zero := 6, 0
	day := 24 * time.Hour
	high := securitysignal.ConfidenceHigh
	off := false
	ev, err := rules.New(rules.Config{
		Rules: s, Registry: testRegistry(t, "derived.fixture_spread"),
		Overrides: overrides{"derived.fixture_spread": {Threshold: &six, Window: &day, MinConfidence: &high, Enabled: &off}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ls := ev.Rules()
	if len(ls) != 1 || ls[0].ID != "derived.fixture_spread" {
		t.Fatalf("listing %+v", ls)
	}
	want := rules.Settings{Threshold: 6, Window: day, MinConfidence: high, Enabled: false}
	if ls[0].Effective != want || ls[0].Default.Threshold != 3 || !ls[0].Default.Enabled {
		t.Fatalf("listing %+v, want effective %+v", ls[0], want)
	}
	ev, err = rules.New(rules.Config{
		Rules: s, Registry: testRegistry(t, "derived.fixture_spread"),
		Overrides: overrides{"derived.fixture_spread": {Threshold: &zero}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ev.Rules()[0].Effective.Threshold; got != 3 {
		t.Fatalf("an out-of-bounds threshold took effect: %d", got)
	}
}

func TestMemberFunctions(t *testing.T) {
	e := entry("subject")
	if m, ok := rules.MemberRun(e); !ok || m != "run-1" {
		t.Fatalf("MemberRun %q %v", m, ok)
	}
	if m, ok := rules.MemberProject(e); !ok || m != objectids.ProjectIDFromTestNumber(7).String() {
		t.Fatalf("MemberProject %q %v", m, ok)
	}
	e.ProjectID = objectids.ProjectIDFromTestNumber(0)
	if _, ok := rules.MemberProject(e); ok {
		t.Fatal("the platform partition is a member project")
	}
	if _, ok := rules.MemberTarget(e); ok {
		t.Fatal("an entry with no target has a member target")
	}
}

// recordingTx is a transaction that records the statements of the
// evaluator and fails each, so a test sees whether a signal reached the
// counters at all.
type recordingTx struct {
	pgx.Tx
	statements []string
}

var errRecorded = errors.New("recorded")

func (r *recordingTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	r.statements = append(r.statements, sql)
	return pgconn.CommandTag{}, errRecorded
}

func TestALowConfidenceSignalMovesNoCounterAndAMediumOneDoes(t *testing.T) {
	s := rules.NewSet()
	if err := s.Register(fixture("derived.fixture_floor")); err != nil {
		t.Fatal(err)
	}
	ev, err := rules.New(rules.Config{Rules: s, Registry: testRegistry(t, "derived.fixture_floor")})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name       string
		confidence securitysignal.Confidence
		origin     string
		counts     bool
	}{
		{"low", securitysignal.ConfidenceLow, securitysignal.OriginServer, false},
		{"medium", securitysignal.ConfidenceMedium, securitysignal.OriginServer, true},
		{"high", securitysignal.ConfidenceHigh, securitysignal.OriginServer, true},
		{"no detector from the server", "", securitysignal.OriginServer, true},
		{"no detector from a client", "", securitysignal.OriginClient, false},
		{"no detector, client attested", "", securitysignal.OriginClientAttested, false},
	}
	for _, c := range cases {
		e := entry("subject")
		e.Signal.Confidence, e.Signal.Origin = c.confidence, c.origin
		tx := &recordingTx{}
		err := ev.ObserveSignal(context.Background(), tx, e, nil)
		if got := len(tx.statements) > 0; got != c.counts {
			t.Errorf("%s: reached the counters %v, want %v", c.name, got, c.counts)
		}
		if c.counts != errors.Is(err, errRecorded) {
			t.Errorf("%s: error %v", c.name, err)
		}
	}
	// A client signal from an unauthenticated route (no person) counts
	// nowhere, whatever its confidence.
	e := entry("subject")
	e.Signal.Origin, e.Signal.Confidence = securitysignal.OriginClient, securitysignal.ConfidenceHigh
	e.Actor = securitysignal.Actor{Type: "system", ID: "browser", Role: "subject"}
	tx := &recordingTx{}
	if err := ev.ObserveSignal(context.Background(), tx, e, nil); err != nil || len(tx.statements) > 0 {
		t.Fatalf("an unauthenticated client signal reached the counters: %v %v", err, tx.statements)
	}
}

// Which rows count (E0.6b, #2630): a plain row counts as it always did; a
// window summary (a count with folded ids) and a derived signal never do;
// a pre-authentication aggregation entry (a count with no folded ids) is a
// raw signal of one client and counts once, as the member it is.
func TestOnlySummariesAndDerivedSignalsAreKeptOutOfTheCounts(t *testing.T) {
	s := rules.NewSet()
	if err := s.Register(fixture("derived.fixture_floor")); err != nil {
		t.Fatal(err)
	}
	ev, err := rules.New(rules.Config{Rules: s, Registry: testRegistry(t, "derived.fixture_floor")})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		mutate func(*securitysignal.Entry)
		counts bool
	}{
		{"a plain row", func(*securitysignal.Entry) {}, true},
		{"an aggregation entry", func(e *securitysignal.Entry) {
			e.Signal.Count, e.Signal.FirstSeen, e.Signal.LastSeen = 500, "2026-12-04T12:00:00Z", "2026-12-04T12:00:00.9Z"
		}, true},
		{"a window summary", func(e *securitysignal.Entry) {
			e.Signal.Count, e.Signal.Folded = 3, []string{"00000000-0000-4000-8000-000000000002"}
		}, false},
		{"a derived signal", func(e *securitysignal.Entry) { e.Signal.Category = securitysignal.DerivedCategory }, false},
	} {
		e := entry("subject")
		c.mutate(&e)
		tx := &recordingTx{}
		_ = ev.ObserveSignal(context.Background(), tx, e, nil)
		if got := len(tx.statements) > 0; got != c.counts {
			t.Errorf("%s: reached the counters %v, want %v", c.name, got, c.counts)
		}
	}
}

// TestEveryRuleNamesItsGroupKeyAndRegistrySeverity holds the rules listing's
// group key and severity (ADR-0058 E5.13c) to their sources: every
// registered rule names a known group key (checkRule refuses one that does
// not, so a new rule cannot omit it), and its severity is the registry's
// default of its derived type, never a copy kept with the rule.
func TestEveryRuleNamesItsGroupKeyAndRegistrySeverity(t *testing.T) {
	ev, err := rules.New(rules.Config{})
	if err != nil {
		t.Fatal(err)
	}
	listed := ev.Rules()
	if len(listed) != len(rules.Default().Rules()) || len(listed) == 0 {
		t.Fatalf("listed %d rules, registered %d", len(listed), len(rules.Default().Rules()))
	}
	for _, l := range listed {
		if !l.GroupBy.Valid() {
			t.Errorf("%s: group key %q", l.ID, l.GroupBy)
		}
		want, err := securitysignal.Builtin().DefaultSeverity(l.ID, securitysignal.DispositionObserved, securitysignal.AnyValue)
		if err != nil {
			t.Fatalf("%s: %v", l.ID, err)
		}
		if l.Severity != want {
			t.Errorf("%s: severity %q, the registry says %q", l.ID, l.Severity, want)
		}
	}
}
