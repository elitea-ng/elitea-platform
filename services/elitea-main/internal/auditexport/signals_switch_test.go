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
					case fresh != nil && *fresh:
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
	for raw, want := range map[string]string{"": "unset", "true": "true", "false": "false", "1": "true", "0": "false"} {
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
	if _, err := parseSignalsVariable("maybe"); err == nil {
		t.Fatal("a value that is not a boolean was accepted")
	}
}
