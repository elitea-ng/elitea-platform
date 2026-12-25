package agentexecution

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestAdmissionParticipantIDIsTheTurnTarget(t *testing.T) {
	cases := []struct {
		name      string
		admission Admission
		want      objectids.ParticipantID
	}{
		{"current", Admission{CurrentTurn: &CurrentApplicationTurn{TargetParticipantID: objectids.ParticipantIDFromTestNumber(3)}}, objectids.ParticipantIDFromTestNumber(3)},
		{"adhoc", Admission{CurrentAdhocTurn: &CurrentAdhocTurn{TargetParticipantID: objectids.ParticipantIDFromTestNumber(4)}}, objectids.ParticipantIDFromTestNumber(4)},
		{"regenerate", Admission{CurrentRegenerateTurn: &CurrentRegenerateTurn{TargetParticipantID: objectids.ParticipantIDFromTestNumber(5)}}, objectids.ParticipantIDFromTestNumber(5)},
		{"continue", Admission{CurrentContinueTurn: &CurrentContinueTurn{TargetParticipantID: objectids.ParticipantIDFromTestNumber(6)}}, objectids.ParticipantIDFromTestNumber(6)},
		{"fanout wake", Admission{CurrentFanoutWakeTurn: &CurrentFanoutWakeTurn{}}, objectids.ParticipantID{}},
		{"none", Admission{}, objectids.ParticipantID{}},
	}
	for _, c := range cases {
		if got := c.admission.ParticipantID(); got != c.want {
			t.Errorf("%s: ParticipantID() = %d, want %d", c.name, got, c.want)
		}
	}
}
