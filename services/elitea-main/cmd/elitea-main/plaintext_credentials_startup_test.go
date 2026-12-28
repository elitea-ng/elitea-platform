package main

import (
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func sealSwitchEnv(value string, set bool) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == sealPlaintextOnStartEnv && set {
			return value, true
		}
		return "", false
	}
}

// Issue #3719: the start-up seal is on unless switched off, and a typo stops
// nothing silently on.
func TestSealPlaintextOnStartSwitch(t *testing.T) {
	for _, tc := range []struct {
		value string
		set   bool
		want  bool
		bad   bool
	}{
		{set: false, want: true},
		{value: "", set: true, want: true},
		{value: "true", set: true, want: true},
		{value: " FALSE ", set: true, want: false},
		{value: "off", set: true, bad: true},
	} {
		got, err := sealPlaintextOnStartFromEnv(sealSwitchEnv(tc.value, tc.set))
		if (err != nil) != tc.bad || (!tc.bad && got != tc.want) {
			t.Errorf("%q (set %v): got %v, err %v", tc.value, tc.set, got, err)
		}
		if err != nil && strings.Contains(err.Error(), tc.value) && tc.value != "" {
			t.Errorf("the error echoes the value: %v", err)
		}
	}
}

// The posture counts rows, not fields, and not what a pass sealed; what is
// left after the seal (an undeclared field, an unknown type) stays counted.
func TestPlaintextRowsByProjectCountsWhatIsLeft(t *testing.T) {
	findings := []plaintextFinding{
		{ProjectID: objectids.ProjectIDFromTestNumber(2), Table: "configuration", RowID: plaintextRowID("10"), Field: "api_key", Reason: reasonSecretNotSealed, Action: actionReported},
		{ProjectID: objectids.ProjectIDFromTestNumber(2), Table: "configuration", RowID: plaintextRowID("10"), Field: "extra.token", Reason: reasonUndeclaredCredential, Action: actionManual},
		{ProjectID: objectids.ProjectIDFromTestNumber(2), Table: "configuration", RowID: plaintextRowID("11"), Field: "api_key", Reason: reasonSecretNotSealed, Action: actionSealed},
		{ProjectID: objectids.ProjectIDFromTestNumber(5), Table: "configuration", RowID: plaintextRowID("3"), Field: "x", Reason: reasonUnknownType, Action: actionManual},
	}
	got := plaintextRowsByProject(findings)
	if len(got) != 2 || got[0].ProjectID != objectids.ProjectIDFromTestNumber(2) || got[0].Rows != 1 || got[1].ProjectID != objectids.ProjectIDFromTestNumber(5) || got[1].Rows != 1 {
		t.Fatalf("counts = %+v, want one row in project 2 and one in project 5", got)
	}
	sealed, left := countSealOutcome(findings)
	if sealed != 1 || left != 3 {
		t.Fatalf("sealed %d left %d, want 1 and 3", sealed, left)
	}
}
