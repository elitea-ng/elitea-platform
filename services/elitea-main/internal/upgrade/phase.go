package upgrade

// Phase is where a run stands. It is written to the state database when the
// step starts ("record, then act"), so after a kill the record names the step
// to do again.
type Phase string

// The phases, in order. The letters are the steps of the design.
const (
	PhaseProbe       Phase = "probe"       // A1 to A3: nothing is changed
	PhaseMaintenance Phase = "maintenance" // B1: maintenance on, wait for open runs
	PhaseFenceOne    Phase = "fence-1"     // B2: stop every writer but main, scheduler, PgBouncer
	PhaseSettle      Phase = "settle"      // B3: audit outbox and budget counters
	PhaseFenceTwo    Phase = "fence-2"     // B4: stop the rest, prove, guard the databases
	PhaseCopy        Phase = "copy"        // B5: copy the databases
	PhaseWork        Phase = "work"        // B6: migrations, conversion and checks on the copy
	PhaseSwap        Phase = "swap"        // B7: the names change
	PhaseSwapped     Phase = "swapped"     // B8: purge the command streams, still fenced
	PhaseOpen        Phase = "open"        // B10: the post step
	PhaseReturning   Phase = "returning"   // the way back to the old state
	PhaseDone        Phase = "done"
)

var phaseOrder = map[Phase]int{
	PhaseProbe: 0, PhaseMaintenance: 1, PhaseFenceOne: 2, PhaseSettle: 3,
	PhaseFenceTwo: 4, PhaseCopy: 5, PhaseWork: 6, PhaseSwap: 7,
	PhaseSwapped: 8, PhaseOpen: 9, PhaseDone: 10,
}

// Valid says whether p is a phase of this package.
func (p Phase) Valid() bool {
	if p == PhaseReturning {
		return true
	}
	_, ok := phaseOrder[p]
	return ok
}

// Before says that p comes earlier than other. PhaseReturning is before nothing
// and after nothing.
func (p Phase) Before(other Phase) bool {
	a, aok := phaseOrder[p]
	b, bok := phaseOrder[other]
	return aok && bok && a < b
}

// BeforeSwap says that the original database is still the one that the name
// points to: the way back is open. The return itself is before the swap.
func (p Phase) BeforeSwap() bool {
	if p == PhaseReturning {
		return true
	}
	return p.Before(PhaseSwap) || p == PhaseSwap
}

// AfterSwap says that no way back exists: a new server may have written.
func (p Phase) AfterSwap() bool {
	return p == PhaseSwapped || p == PhaseOpen || p == PhaseDone
}

// State is what a run is doing.
type State string

const (
	// StateActive: the run is at work, or its instance died and it can resume.
	StateActive State = "active"
	// StateHeld: the names were swapped and a later step failed. It resumes
	// forward only.
	StateHeld State = "held"
	// StateReturned: the platform is back in the old state.
	StateReturned State = "returned"
	// StateFailed: the run failed before anything was fenced.
	StateFailed State = "failed"
	// StateFinished: the platform is open on the converted database.
	StateFinished State = "finished"
)

// Resumable says that a new instance continues this run.
func (s State) Resumable() bool { return s == StateActive || s == StateHeld }
