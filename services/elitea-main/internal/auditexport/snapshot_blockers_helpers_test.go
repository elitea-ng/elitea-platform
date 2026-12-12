package auditexport

import (
	"fmt"
	"strings"
	"time"
)

// snapshotBlocker is a backend whose open transaction holds the snapshot
// xmin back, so a newer row is not exportable yet.
type snapshotBlocker struct {
	PID         int32
	Application string
	State       string
	XactAge     time.Duration
	Query       string
}

// blockerQueryLimit bounds the query text a blocker shows.
const blockerQueryLimit = 200

// describeBlockers is the failure text of a visibility wait that timed out:
// each backend that holds the snapshot back, the oldest first.
func describeBlockers(blockers []snapshotBlocker) string {
	if len(blockers) == 0 {
		return "no other backend holds the snapshot xmin back now (it was released at the bound)"
	}
	parts := make([]string, 0, len(blockers))
	for _, b := range blockers {
		q := strings.Join(strings.Fields(b.Query), " ")
		if r := []rune(q); len(r) > blockerQueryLimit {
			q = string(r[:blockerQueryLimit]) + "..."
		}
		parts = append(parts, fmt.Sprintf("pid %d application %q state %q transaction open %s query %q",
			b.PID, b.Application, b.State, b.XactAge.Round(time.Millisecond), q))
	}
	return "the snapshot xmin is held back by: " + strings.Join(parts, "; ")
}
