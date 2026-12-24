package chattemplates_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/chattemplates"
)

var (
	own    = objectids.ProjectIDFromTestNumber(5)
	public = objectids.ProjectIDFromTestNumber(1)
)

func obj(n int) objectids.ObjectID { return objectids.FromTestNumber[objectids.ObjectID](uint64(n)) }

func TestNormalizeGivesAParticipantWithoutAProjectTheTemplatesOwn(t *testing.T) {
	template := chattemplates.Template{Name: "  Support  ", Participants: []chattemplates.Participant{
		{Kind: chattemplates.KindSkill, ID: obj(3)},
		{Kind: chattemplates.KindAgent, ID: obj(4), ProjectID: public},
	}}
	if err := template.Normalize(own, public); err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if template.Name != "Support" || template.Participants[0].ProjectID != own || template.Participants[1].ProjectID != public {
		t.Fatalf("template = %+v: the name is trimmed, a bare participant is the project's, a catalogue agent keeps the public project", template)
	}
}

func TestNormalizeRefusesWhatTheStoreMustNeverSee(t *testing.T) {
	many := make([]chattemplates.Participant, chattemplates.MaxParticipants+1)
	for index := range many {
		many[index] = chattemplates.Participant{Kind: chattemplates.KindSkill, ID: obj(index + 1)}
	}
	for name, tc := range map[string]struct {
		template chattemplates.Template
		want     error
		public   objectids.ProjectID
	}{
		"no name":               {chattemplates.Template{Name: " "}, chattemplates.ErrInvalid, public},
		"a name too long":       {chattemplates.Template{Name: strings.Repeat("x", chattemplates.MaxName+1)}, chattemplates.ErrInvalid, public},
		"too many participants": {chattemplates.Template{Name: "A", Participants: many}, chattemplates.ErrInvalid, public},
		"an unknown kind":       {chattemplates.Template{Name: "A", Participants: []chattemplates.Participant{{Kind: "model", ID: obj(1)}}}, chattemplates.ErrInvalid, public},
		"no id":                 {chattemplates.Template{Name: "A", Participants: []chattemplates.Participant{{Kind: chattemplates.KindAgent}}}, chattemplates.ErrInvalid, public},
		"the same one twice":    {chattemplates.Template{Name: "A", Participants: []chattemplates.Participant{{Kind: chattemplates.KindAgent, ID: obj(1)}, {Kind: chattemplates.KindAgent, ID: obj(1), ProjectID: own}}}, chattemplates.ErrInvalid, public},
	} {
		t.Run(name, func(t *testing.T) {
			if err := tc.template.Normalize(own, tc.public); !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestOnlyAnAgentOrAPipelineMayComeFromAnotherProject(t *testing.T) {
	for kind, ok := range map[chattemplates.Kind]bool{
		chattemplates.KindAgent: true, chattemplates.KindPipeline: true,
		chattemplates.KindToolkit: false, chattemplates.KindMCP: false, chattemplates.KindSkill: false,
	} {
		template := chattemplates.Template{Name: "A", Participants: []chattemplates.Participant{{Kind: kind, ID: obj(1), ProjectID: public}}}
		err := template.Normalize(own, public)
		var unavailable *chattemplates.ParticipantUnavailable
		if ok && err != nil || !ok && !errors.As(err, &unavailable) {
			t.Fatalf("%s from the public project: err = %v, want accepted = %v", kind, err, ok)
		}
	}
	// With no public project at all (the zero id), a participant of any other project is refused.
	template := chattemplates.Template{Name: "A", Participants: []chattemplates.Participant{{Kind: chattemplates.KindAgent, ID: obj(1), ProjectID: objectids.ProjectIDFromTestNumber(9)}}}
	var unavailable *chattemplates.ParticipantUnavailable
	if err := template.Normalize(own, objectids.ProjectID{}); !errors.As(err, &unavailable) || unavailable.Position != 1 {
		t.Fatalf("err = %v, want the first participant unavailable", err)
	}
}
