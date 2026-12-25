// Package chattemplates is the rules of a project's chat templates (issue
// 4237): up to five saved sets of chat participants, one of which can be the
// default. A new chat the web opens starts with the default template's
// participants.
//
// # A template adds no capability
//
// A template names participants by id; it grants nothing and checks nothing
// about who opens the chat. The web adds the participants of the default
// template one by one through the participant routes a person uses by hand, so
// the opener's own permissions, an archived or unavailable agent and the
// participant limits apply exactly as they do to a hand-made add, and a
// participant the opener may not use is left out and named while the chat
// still opens.
//
// # Ids, not names
//
// A template stores the kind, the id and the owning project of each
// participant. The name is read when the template is listed, so a rename shows
// at once, and a participant that was deleted is not found and drops out of
// the answer.
//
// The tables are shared/0417; storage is repos.ChatTemplates.
package chattemplates

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// The permission that writes templates is the project settings permission the
// router already holds; there is no template permission of its own.

// Limits.
const (
	// MaxTemplates is how many templates a project keeps. The database holds
	// the same number (shared/0417: the slot column).
	MaxTemplates = 5
	// MaxParticipants bounds one template.
	MaxParticipants = 20
	// MaxName is the longest template name, in characters.
	MaxName = 128
)

// Kind is what a participant is.
type Kind string

// The kinds of a template participant.
const (
	KindAgent    Kind = "agent"
	KindPipeline Kind = "pipeline"
	KindToolkit  Kind = "toolkit"
	KindMCP      Kind = "mcp"
	KindSkill    Kind = "skill"
)

// Kinds lists every kind, in the order the participants picker shows them.
var Kinds = []Kind{KindAgent, KindPipeline, KindToolkit, KindMCP, KindSkill}

// Valid reports whether k is one of the five kinds.
func (k Kind) Valid() bool {
	for _, kind := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// SharedCatalogue reports whether the kind may come from the public project's
// catalogue: an agent or a pipeline can; a toolkit, an MCP and a skill belong
// to the project that holds them.
func (k Kind) SharedCatalogue() bool { return k == KindAgent || k == KindPipeline }

// Participant is one entry of a template: what it is, its id and the project
// that owns it. ID is an ObjectID because Kind decides which object it names
// (an agent, a toolkit or a skill), so no single typed id fits.
type Participant struct {
	Kind      Kind
	ID        objectids.ObjectID
	ProjectID objectids.ProjectID
}

// Template is what a person saves.
type Template struct {
	Name         string
	Default      bool
	Participants []Participant
}

// Resolved is a participant with the name it has now.
type Resolved struct {
	Participant
	Name string
}

// Stored is a template as the project holds it. Participants lists only those
// that still exist.
type Stored struct {
	ID           objectids.ObjectID
	ProjectID    objectids.ProjectID
	Name         string
	Default      bool
	Participants []Resolved
	CreatedBy    objectids.UserID
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Errors the store and the handler answer.
var (
	ErrNotFound  = errors.New("the chat template does not exist")
	ErrNameTaken = errors.New("a chat template of this project already has that name")
	ErrLimit     = fmt.Errorf("a project keeps at most %d chat templates: delete one first", MaxTemplates)
	ErrInvalid   = errors.New("the chat template is not valid")
	// ErrConflict is a save that lost a race for the last slot or the default
	// to another save that kept trying; the caller can send it again.
	ErrConflict = errors.New("another save changed the chat templates at the same time: try again")
)

// ParticipantUnavailable names the first participant (1-based) a save refused
// because it does not exist in the project, or a catalogue the project may not
// take it from.
type ParticipantUnavailable struct {
	Position int
	Kind     Kind
}

func (e *ParticipantUnavailable) Error() string {
	return fmt.Sprintf("participant %d (%s) does not exist in this project", e.Position, e.Kind)
}

// Normalize trims the name and checks the template. projectID is the project
// the template belongs to, publicProjectID the public project (0: none). A
// participant without a project is the template's own; the only other project
// it may name is the public one, and only for an agent or a pipeline.
func (t *Template) Normalize(projectID, publicProjectID objectids.ProjectID) error {
	t.Name = strings.TrimSpace(t.Name)
	if t.Name == "" || utf8.RuneCountInString(t.Name) > MaxName {
		return fmt.Errorf("%w: the name must be 1 to %d characters", ErrInvalid, MaxName)
	}
	if len(t.Participants) > MaxParticipants {
		return fmt.Errorf("%w: a template holds at most %d participants", ErrInvalid, MaxParticipants)
	}
	type key struct {
		kind    Kind
		project objectids.ProjectID
		id      objectids.ObjectID
	}
	seen := make(map[key]struct{}, len(t.Participants))
	for index := range t.Participants {
		participant := &t.Participants[index]
		if !participant.Kind.Valid() {
			return fmt.Errorf("%w: participant %d has no valid kind", ErrInvalid, index+1)
		}
		if !participant.ID.Valid() {
			return fmt.Errorf("%w: participant %d has no valid id", ErrInvalid, index+1)
		}
		if participant.ProjectID.IsZero() {
			participant.ProjectID = projectID
		}
		if participant.ProjectID != projectID && (participant.ProjectID != publicProjectID || !participant.Kind.SharedCatalogue()) {
			return &ParticipantUnavailable{Position: index + 1, Kind: participant.Kind}
		}
		identity := key{participant.Kind, participant.ProjectID, participant.ID}
		if _, duplicate := seen[identity]; duplicate {
			return fmt.Errorf("%w: participant %d is listed twice", ErrInvalid, index+1)
		}
		seen[identity] = struct{}{}
	}
	return nil
}
