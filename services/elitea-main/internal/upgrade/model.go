package upgrade

import (
	"fmt"
	"slices"
	"time"
)

// Roles of the databases that are in scope.
const (
	RoleMain       = "main"
	RoleAgentState = "agentstate"
	RoleDeepWiki   = "deepwiki"
	RoleInventory  = "inventory"
)

// Suffixes of the names during the window. PostgreSQL names are at most 63
// bytes, so Validate refuses a name with no room for them.
const (
	CopySuffix   = "_guid_new"
	PreSuffix    = "_pre_guid"
	FailedInfix  = "_failed_"
	maxNameBytes = 63
)

// Database is one database that the upgrade copies and converts. The name is
// the original's. The DSN is not here on purpose: no log line can leak it.
type Database struct {
	Role string `json:"role"`
	Name string `json:"name"`
}

// CopyName is the name of the copy: <name>_guid_new.
func (d Database) CopyName() string { return d.Name + CopySuffix }

// PreName is the name of the original after the swap: <name>_pre_guid.
func (d Database) PreName() string { return d.Name + PreSuffix }

// FailedName is the name a copy gets when it cannot be dropped.
func (d Database) FailedName(runID string) string { return d.Name + FailedInfix + runID }

// Validate refuses a name that the three suffixes cannot extend.
func (d Database) Validate() error {
	if d.Name == "" || d.Role == "" {
		return fmt.Errorf("%w: a database has no name or no role", ErrUsage)
	}
	if len(d.FailedName(shortID)) > maxNameBytes {
		return Refusef("the database name %q is too long: its copy and its old name need up to %d bytes and PostgreSQL allows %d", d.Name, len(d.FailedName(shortID)), maxNameBytes)
	}
	return nil
}

// shortID is the length of a run id inside a database name.
const shortID = "0123456789ab"

// Place says which physical database a step works on.
type Place int

const (
	// OnCopy is the copy <name>_guid_new, inside the window.
	OnCopy Place = iota
	// InPlace is the original name: a fresh install and a converted database.
	InPlace
)

// Physical is the name of the database that a step works on.
func (d Database) Physical(p Place) string {
	if p == InPlace {
		return d.Name
	}
	return d.CopyName()
}

// StepTiming is how long a step took. The window table is made of these.
type StepTiming struct {
	Step     string    `json:"step"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished,omitzero"`
	Outcome  string    `json:"outcome,omitempty"` // "", "ok", "error", "interrupted"
}

// Duration is zero for a step that has not finished.
func (s StepTiming) Duration() time.Duration {
	if s.Finished.IsZero() {
		return 0
	}
	return s.Finished.Sub(s.Started)
}

// SwapIntent is written before the first rename. The order is the order of the
// renames; a resume finishes it by the names (PlanSwap).
type SwapIntent struct {
	Order    []string  `json:"order"` // the names of the original databases
	Recorded time.Time `json:"recorded"`
}

// Run is the record of one upgrade. It lives in the state database.
type Run struct {
	ID    string `json:"id"`
	Epoch int64  `json:"epoch"`
	State State  `json:"state"`
	Phase Phase  `json:"phase"`

	Databases []Database `json:"databases"`

	// Cause and Message say why a run ended in StateReturned, StateFailed or
	// StateHeld. Refused marks a stop that needs a person.
	Cause   string `json:"cause,omitempty"`
	Message string `json:"message,omitempty"`
	Refused bool   `json:"refused,omitempty"`

	Started   time.Time `json:"started"`
	Heartbeat time.Time `json:"heartbeat"`
	// WindowStart is when the first writer was told to stop. The window bound
	// counts from here.
	WindowStart time.Time `json:"window_start,omitzero"`
	// LastWriterStopped is when the last writer was proven stopped. The wait for
	// upload addresses that old servers gave out counts from here.
	LastWriterStopped time.Time `json:"last_writer_stopped,omitzero"`
	Swapped           time.Time `json:"swapped,omitzero"`
	Finished          time.Time `json:"finished,omitzero"`
	Cleaned           time.Time `json:"cleaned,omitzero"`

	Intent *SwapIntent `json:"intent,omitempty"`
	// WorkDone names the parts of phase B6 that finished, so a resume skips them.
	WorkDone []string `json:"work_done,omitempty"`
	// ReturnDone names the parts of the return that finished.
	ReturnDone []string `json:"return_done,omitempty"`

	Steps []StepTiming `json:"steps,omitempty"`
}

// Clone is a deep copy, so that a snapshot cannot change under a reader.
func (r Run) Clone() Run {
	r.Databases = slices.Clone(r.Databases)
	r.WorkDone = slices.Clone(r.WorkDone)
	r.ReturnDone = slices.Clone(r.ReturnDone)
	r.Steps = slices.Clone(r.Steps)
	if r.Intent != nil {
		intent := *r.Intent
		intent.Order = slices.Clone(intent.Order)
		r.Intent = &intent
	}
	return r
}

// Done says that a part of phase B6 finished.
func (r Run) Done(part string) bool { return slices.Contains(r.WorkDone, part) }

// Main is the main database, the one that holds the platform's tables.
func (r Run) Main() (Database, bool) {
	for _, d := range r.Databases {
		if d.Role == RoleMain {
			return d, true
		}
	}
	return Database{}, false
}
