package upgrade

import (
	"fmt"
)

// The swap is two renames per database:
//
//	1. <name>           -> <name>_pre_guid   (the original steps aside)
//	2. <name>_guid_new  -> <name>            (the copy takes the name)
//
// A kill can fall between them, and a database that was dropped by hand can
// make the names mean something else. PlanSwap decides from the names that
// exist, the recorded intent and the phase. It is a pure function, so the
// whole table is tested, and the part that does the renames (work package 3)
// follows it and does not decide anything by itself.

// Names says which of the three names exist.
type Names struct {
	Original bool // <name>
	Pre      bool // <name>_pre_guid
	Copy     bool // <name>_guid_new
}

// Rename is one ALTER DATABASE ... RENAME.
type Rename struct{ From, To string }

// SwapState is what the names look like.
type SwapState int

const (
	// SwapNotStarted: the original has its name and the copy is ready or not.
	SwapNotStarted SwapState = iota
	// SwapPartial: the original stepped aside and the copy has not taken its name.
	SwapPartial
	// SwapDone: the copy has the name and the original is <name>_pre_guid.
	SwapDone
)

func (s SwapState) String() string {
	switch s {
	case SwapNotStarted:
		return "not-started"
	case SwapPartial:
		return "partial"
	case SwapDone:
		return "done"
	}
	return "unknown"
}

// SwapAction is what to do with one database.
type SwapAction int

const (
	// SwapCopyFirst: the copy is missing and the original is whole. Copy again.
	SwapCopyFirst SwapAction = iota
	// SwapRename: do Plan.Renames in order.
	SwapRename
	// SwapNothing: the swap of this database is done.
	SwapNothing
	// SwapReverse: the copy is gone after the first rename. Put the original back
	// (Plan.Renames). Only before the swap was published.
	SwapReverse
)

// SwapPlan is the decision for one database.
type SwapPlan struct {
	State   SwapState
	Action  SwapAction
	Renames []Rename
}

// PlanSwap decides the next renames of one database.
//
// intent says that the swap was recorded in the state database, which is done
// before the first rename. Without it, an old name <name>_pre_guid cannot be
// ours: it is left by an earlier upgrade and is in the way (a refusal), so a
// whole original and a copy cannot be mistaken for a swap that is done. For a
// whole original and a copy PlanSwap returns SwapRename whether or not the
// intent is recorded: the caller records, then renames.
//
// A resume after the swap was published (published is true: phase swapped or
// later) never reverses, because a new server may have written.
func PlanSwap(db Database, names Names, intent, published bool) (SwapPlan, error) {
	orig, pre, cp := db.Name, db.PreName(), db.CopyName()
	if names.Pre && !intent {
		return SwapPlan{}, Refusef("the old name %q exists although no swap was started: it is left by an earlier upgrade; check that it is not needed and drop it, then run the upgrade again", pre)
	}
	switch {
	case names.Original && !names.Pre && names.Copy:
		return SwapPlan{State: SwapNotStarted, Action: SwapRename, Renames: []Rename{{orig, pre}, {cp, orig}}}, nil
	case names.Original && !names.Pre && !names.Copy:
		if published {
			return SwapPlan{}, fmt.Errorf("upgrade: the swap of %q was published, but only %q exists: the converted database is gone", orig, orig)
		}
		return SwapPlan{State: SwapNotStarted, Action: SwapCopyFirst}, nil
	case !names.Original && names.Pre && names.Copy:
		return SwapPlan{State: SwapPartial, Action: SwapRename, Renames: []Rename{{cp, orig}}}, nil
	case names.Original && names.Pre && !names.Copy:
		return SwapPlan{State: SwapDone, Action: SwapNothing}, nil
	case !names.Original && names.Pre && !names.Copy:
		if published {
			return SwapPlan{}, fmt.Errorf("upgrade: the swap of %q was published, but the name is gone and only %q exists", orig, pre)
		}
		// The first rename was done and the copy is gone: nobody can have written
		// to a database that no name pointed to. Put the original back.
		return SwapPlan{State: SwapPartial, Action: SwapReverse, Renames: []Rename{{pre, orig}}}, nil
	case names.Original && names.Pre && names.Copy:
		// Not a state that the two renames make. A stale %s_pre_guid of an earlier
		// upgrade is in the way: refuse before anything is renamed.
		return SwapPlan{}, Refusef("the database %q, its old name %q and its copy %q all exist: remove the old one by hand after you have checked that it is not needed", orig, pre, cp)
	default:
		return SwapPlan{}, fmt.Errorf("upgrade: none of %q, %q and %q has the data of the platform", orig, pre, cp)
	}
}

// IntentOrder is the order of the renames: the main database last, so that the
// database that the servers need first is the last to change its name and the
// agent-state and provider databases are done when it is.
func IntentOrder(dbs []Database) []string {
	order := make([]string, 0, len(dbs))
	for _, d := range dbs {
		if d.Role != RoleMain {
			order = append(order, d.Name)
		}
	}
	for _, d := range dbs {
		if d.Role == RoleMain {
			order = append(order, d.Name)
		}
	}
	return order
}
