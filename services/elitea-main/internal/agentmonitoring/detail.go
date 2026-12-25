package agentmonitoring

import (
	"errors"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// ErrRunNotFound is a run, or a turn of it, that is not an agent's own in this
// project.
var ErrRunNotFound = errors.New("agent monitoring: run not found")

// ErrRunNotRunning is a finish of a run that has already ended: another server
// settled it first. It is not a failure of the one who comes second.
var ErrRunNotRunning = errors.New("agent monitoring: the run is not running")

// TurnFigure is what a turn of a run shows to everyone who may read the tab:
// figures and codes, never a word of the chat.
type TurnFigure struct {
	ID              objectids.ObjectID
	Label           string // User 1: local to the run
	Status          string // ok, error or skipped
	Reason          string
	Score           *float64
	DimensionScores map[string]float64
	// HasText is true while a masked rationale is still kept for the turn.
	HasText bool
}

// RunDetail is one run with the figures of its turns.
type RunDetail struct {
	Run   RunSummary
	Turns []TurnFigure
}

// TurnText is the masked text kept for one judged turn, for the people who hold
// the evidence permission only. Rationale is already masked, and empty once
// erased.
type TurnText struct {
	RunID            objectids.ObjectID
	TurnID           objectids.ObjectID
	ConversationUUID string
	Rationale        string
}
