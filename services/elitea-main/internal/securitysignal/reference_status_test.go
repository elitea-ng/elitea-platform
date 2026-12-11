package securitysignal

import "testing"

// A side is expired only when it had an object key: the stamp is one for
// the whole row, so the side that was never stored keeps saying so.
func TestStepStatusRowOfEachSide(t *testing.T) {
	for name, tc := range map[string]struct {
		row  stepStatusRow
		side string
		want StepContentStatus
	}{
		"stored":                      {stepStatusRow{inDigest: true, inKey: true}, SideInputs, StepContentStored},
		"empty":                       {stepStatusRow{}, SideInputs, StepContentEmpty},
		"digest only":                 {stepStatusRow{outDigest: true}, SideOutputs, StepContentNotStored},
		"stored, expired":             {stepStatusRow{inDigest: true, inKey: true, expired: true}, SideInputs, StepContentExpired},
		"never stored, row expired":   {stepStatusRow{inDigest: true, inKey: true, outDigest: true, expired: true}, SideOutputs, StepContentNotStored},
		"empty side, row expired":     {stepStatusRow{inDigest: true, inKey: true, expired: true}, SideOutputs, StepContentEmpty},
		"outputs stored, inputs none": {stepStatusRow{outDigest: true, outKey: true}, SideOutputs, StepContentStored},
	} {
		if got := tc.row.status(tc.side); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}
