package auditexport

// The sink filter (ADR-0058 decisions 2 and 6, story E0.15a, issue 2561):
// the one function that decides whether a platform sink receives an event.
// The sink registry of E4.1 (#2388, #2660, #2661) persists a Filter per sink
// and calls Admits; nothing else filters events for a sink.
//
// A floor-type signal (securitysignal.IsFloorType), a chain checkpoint and a
// chain re-anchor link (E4.15a) pass every filter whatever it says: no configuration can keep a
// detection-weakening change, a broken chain or a break-glass activation
// away from a platform sink.

import (
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// EventTypeCheckpoint is the event_type of a signed chain checkpoint
// (ocsf.CheckpointType; that package imports this one, so the filter test
// keeps the two equal).
const EventTypeCheckpoint = "chain.checkpoint"

// Filter narrows what a sink receives. A zero Filter admits every event.
type Filter struct {
	// Sources admits only events of these sources; empty is every source.
	Sources []Source
	// MinSeverity admits only signals of this severity or above; "" is
	// every severity. Events of other sources have no severity and are not
	// narrowed by it.
	MinSeverity securitysignal.Severity
	// Categories admits only signals of these categories; empty is every
	// category.
	Categories []string
	// Projects admits only events of these tenant projects; empty is every
	// project and the platform partition.
	Projects []int64
}

// Admits reports whether a sink with filter f receives e. A floor-type
// signal, a chain checkpoint and a chain link are always admitted.
func (f Filter) Admits(e Event) bool {
	if e.EventType == EventTypeCheckpoint || e.EventType == EventTypeChainLink {
		return true
	}
	if e.Source == SourceSecuritySignal && e.Signal != nil && securitysignal.IsFloorType(e.Signal.Type) {
		return true
	}
	if len(f.Sources) > 0 && !slices.Contains(f.Sources, e.Source) {
		return false
	}
	if len(f.Projects) > 0 && (e.Tenant.ProjectID == nil || !slices.Contains(f.Projects, *e.Tenant.ProjectID)) {
		return false
	}
	if e.Signal == nil {
		return true
	}
	if len(f.Categories) > 0 && !slices.Contains(f.Categories, e.Signal.Category) {
		return false
	}
	if f.MinSeverity != "" && securitysignal.Severity(e.Signal.Severity).Rank() < f.MinSeverity.Rank() {
		return false
	}
	return true
}
