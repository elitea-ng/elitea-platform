package auditexport

import (
	"fmt"
	"testing"
)

// The effective switch over the nine combinations of the variable (unset,
// true, false) and the column (NULL, true, false), with seeded_fresh both
// ways, and NULL seeded_fresh (a record with no install fact).
func TestSignalSwitchCombinations(t *testing.T) {
	yes, no := true, false
	three := []struct {
		name string
		v    *bool
	}{{"unset", nil}, {"true", &yes}, {"false", &no}}
	for _, fresh := range []*bool{&yes, &no, nil} {
		for _, variable := range three {
			for _, column := range three {
				freshName := "null"
				if fresh != nil {
					freshName = fmt.Sprint(*fresh)
				}
				t.Run(fmt.Sprintf("variable=%s/column=%s/seeded_fresh=%s", variable.name, column.name, freshName), func(t *testing.T) {
					var want bool
					var why SignalSwitchReason
					switch {
					case variable.v != nil:
						want, why = *variable.v, SignalSwitchVariable
					case column.v != nil:
						want, why = *column.v, SignalSwitchSinkSetting
					case fresh == nil:
						want, why = false, SignalSwitchNoInstallFact
					case *fresh:
						want, why = true, SignalSwitchFreshInstall
					default:
						want, why = false, SignalSwitchUpgrade
					}
					got, gotWhy := SignalSwitch(variable.v, column.v, fresh)
					if got != want || gotWhy != why {
						t.Fatalf("SignalSwitch = %v (%s), want %v (%s)", got, gotWhy, want, why)
					}
				})
			}
		}
	}
	// The table above restates the rule; pin the cases the issue names.
	pinned := []struct {
		variable, column, fresh *bool
		want                    bool
	}{
		{nil, nil, &no, false},   // upgrade default: off
		{nil, nil, &yes, true},   // fresh install default: on
		{&yes, nil, &no, true},   // the variable turns an upgrade on
		{&no, nil, &yes, false},  // the variable turns a fresh install off
		{nil, &yes, &no, true},   // the column decides when the variable is unset
		{&no, &yes, &yes, false}, // the variable wins over the column
		{nil, nil, nil, false},   // no install fact: off until set
	}
	for i, c := range pinned {
		if got, _ := SignalSwitch(c.variable, c.column, c.fresh); got != c.want {
			t.Errorf("pinned case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestSignalsVariableParsing(t *testing.T) {
	for raw, want := range map[string]string{"": "unset", "true": "true", "false": "false", "TRUE": "true", "False": "false"} {
		got, err := parseSignalsVariable(raw)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		label := "unset"
		if got != nil {
			label = fmt.Sprint(*got)
		}
		if label != want {
			t.Errorf("%q read as %s, want %s", raw, label, want)
		}
	}
	// Only true and false: the chart, the schema and the docs name no other
	// spelling, so strconv.ParseBool's 1, t, 0 and f are refused too.
	for _, raw := range []string{"maybe", "1", "0", "t", "f", "T", "yes", " true"} {
		if _, err := parseSignalsVariable(raw); err == nil {
			t.Errorf("%q was accepted", raw)
		}
	}
}

// The gate reports a transition to off on the first off pass and after
// every on-to-off change, never while a sink stays off, and a no_record
// pass neither counts as a transition nor changes the remembered state.
func TestSignalGateTransitions(t *testing.T) {
	g := newSignalGate(nil)
	steps := []struct {
		why   SignalSwitchReason
		off   bool
		want  bool
		label string
	}{
		{SignalSwitchUpgrade, true, true, "first pass, off"},
		{SignalSwitchUpgrade, true, false, "stays off"},
		{SignalSwitchNoRecord, true, false, "no record while off"},
		{SignalSwitchUpgrade, true, false, "off again after no record"},
		{SignalSwitchSinkSetting, false, false, "turned on"},
		{SignalSwitchNoRecord, true, false, "no record while on"},
		{SignalSwitchSinkSetting, true, true, "turned off again"},
		{SignalSwitchSinkSetting, true, false, "stays off again"},
	}
	for _, s := range steps {
		if got := g.observe("otlp", s.why, s.off); got != s.want {
			t.Fatalf("%s: transition %v, want %v", s.label, got, s.want)
		}
	}
	if g.observe("webhook", SignalSwitchNoRecord, true) {
		t.Fatal("a first no_record pass is a transition")
	}
	if !g.observe("webhook", SignalSwitchUpgrade, true) {
		t.Fatal("the first real off pass after a no_record pass is not a transition")
	}
	g.forget([]string{"webhook"})
	if !g.observe("webhook", SignalSwitchUpgrade, true) {
		t.Fatal("after forget, an off pass is not a transition again")
	}
}
