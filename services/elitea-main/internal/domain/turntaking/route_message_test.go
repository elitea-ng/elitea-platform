package turntaking

import (
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"testing"
)

// RouteMessage is the one rule the cloud start and the desktop Local work
// start route a person's message by (issue 3049).
func TestRouteMessage(t *testing.T) {
	lead := Settings{Policy: PolicyLead, Lead: objectids.ParticipantIDFromTestNumber(12)}
	cases := []struct {
		name        string
		settings    Settings
		participant objectids.ParticipantID
		addressed   []objectids.ParticipantID
		want        []objectids.ParticipantID
		err         error
	}{
		{"no target under a lead goes to the lead", lead, objectids.ParticipantID{}, nil, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(12)}, nil},
		{"a sticky target under a lead yields to the lead", lead, objectids.ParticipantIDFromTestNumber(11), nil, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(12)}, nil},
		{"a target outside the address yields to it", lead, objectids.ParticipantIDFromTestNumber(11), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(13)}, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(13)}, nil},
		{"a target inside the address answers first", Default, objectids.ParticipantIDFromTestNumber(13), []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(12), objectids.ParticipantIDFromTestNumber(13)}, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(13), objectids.ParticipantIDFromTestNumber(12)}, nil},
		{"a target that is no agent is ignored", Default, objectids.ParticipantIDFromTestNumber(99), nil, nil, ErrAgentTargetRequired},
		{"no target and no lead is refused", Default, objectids.ParticipantID{}, nil, nil, ErrAgentTargetRequired},
		{"an addressee outside the conversation is refused", Default, objectids.ParticipantID{}, []objectids.ParticipantID{objectids.ParticipantIDFromTestNumber(99)}, nil, ErrNotInConversation},
	}
	for _, tc := range cases {
		got, err := RouteMessage(tc.settings, tc.participant, tc.addressed, roster)
		if !errors.Is(err, tc.err) || (tc.err == nil && !reflect.DeepEqual(got, tc.want)) {
			t.Errorf("%s: got %v, %v; want %v, %v", tc.name, got, err, tc.want, tc.err)
		}
	}
	if !errors.Is(ErrNoTarget, ErrAgentTargetRequired) {
		t.Fatal("ErrNoTarget must be ErrAgentTargetRequired")
	}
}

func TestLeadIsIgnoredWhenItLeft(t *testing.T) {
	if got := Lead(Settings{Policy: PolicyLead, Lead: objectids.ParticipantIDFromTestNumber(99)}, roster); got.Valid() {
		t.Fatalf("a departed lead = %d", got)
	}
	if got := Lead(Settings{Policy: PolicyLead, Lead: objectids.ParticipantIDFromTestNumber(12)}, roster); got != objectids.ParticipantIDFromTestNumber(12) {
		t.Fatalf("lead = %d", got)
	}
	if got := Lead(Default, roster); got.Valid() {
		t.Fatalf("addressed lead = %d", got)
	}
}
