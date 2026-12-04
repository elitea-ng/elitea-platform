package securitysignal

import (
	"slices"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// The registry's dispositions are the shared vocabulary's list, in order
// (issue 2487): a disposition added to one and not the other fails here.
func TestDispositionsAreTheSharedVocabulary(t *testing.T) {
	shared := guardrailoutcome.Dispositions()
	got := make([]string, 0, len(dispositions))
	for _, d := range dispositions {
		got = append(got, string(d))
	}
	if !slices.Equal(got, shared) {
		t.Fatalf("registry dispositions %v, guardrailoutcome.Dispositions %v", got, shared)
	}
}

// Every guardrail verdict outcome that gives a signal maps to a disposition
// of the registry, and the detector-failure type takes exactly the two
// failure dispositions.
func TestGuardrailOutcomesMapToRegistryDispositions(t *testing.T) {
	for _, outcome := range guardrailoutcome.Outcomes() {
		d, ok := guardrailoutcome.Disposition(outcome)
		if !ok {
			continue
		}
		if !Disposition(d).Valid() {
			t.Fatalf("outcome %q maps to %q, which the registry does not know", outcome, d)
		}
	}
	typ, ok := Builtin().Lookup("content.guardrail_unavailable")
	if !ok {
		t.Fatal("content.guardrail_unavailable is not registered")
	}
	var want []Disposition
	for _, outcome := range []string{guardrailoutcome.ErrorOpen, guardrailoutcome.ErrorClosed} {
		d, _ := guardrailoutcome.Disposition(outcome)
		want = append(want, Disposition(d))
	}
	if !slices.Equal(typ.Dispositions, want) {
		t.Fatalf("content.guardrail_unavailable dispositions %v, want %v", typ.Dispositions, want)
	}
}
