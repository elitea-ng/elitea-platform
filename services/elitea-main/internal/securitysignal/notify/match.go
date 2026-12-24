package notify

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// SignalView is what the matcher reads of a committed signal: no content,
// no person.
type SignalView struct {
	Type       string
	Category   string
	Severity   securitysignal.Severity
	Confidence securitysignal.Confidence
	// Origin is server, client or client_attested; empty reads as server.
	Origin string
	// ProjectID owns the signal; 0 is the platform partition.
	ProjectID objectids.ProjectID
	// Floor is the floor-type rule of decision 2 (securitysignal.IsFloorType).
	Floor bool
	// Derived is a derived.* signal of the rule evaluator.
	Derived bool
}

// ViewOf is the view of a ledger entry.
func ViewOf(e securitysignal.Entry) SignalView {
	return SignalView{
		Type:       e.Signal.Type,
		Category:   e.Signal.Category,
		Severity:   e.Signal.Severity,
		Confidence: e.Signal.Confidence,
		Origin:     e.Signal.Origin,
		ProjectID:  e.ProjectID,
		Floor:      securitysignal.IsFloorType(e.Signal.Type),
		Derived:    e.Signal.Category == securitysignal.DerivedCategory,
	}
}

// Class is the counter class of the signal.
func (s SignalView) Class() Class {
	if s.Floor {
		return ClassFloor
	}
	return ClassStandard
}

// ConfidenceRank orders a signal's confidence: low 0, medium 1, high 2. A
// signal with no detector is a fact Main recorded itself: high when its
// origin is server (or absent), and -1, below every threshold, otherwise.
// It is the rule evaluator's order (rules.confidenceRank).
func ConfidenceRank(c securitysignal.Confidence, origin string) int {
	switch c {
	case securitysignal.ConfidenceLow:
		return 0
	case securitysignal.ConfidenceMedium:
		return 1
	case securitysignal.ConfidenceHigh:
		return 2
	case "":
		if origin == "" || origin == securitysignal.OriginServer {
			return 2
		}
	}
	return -1
}

// Matches reports whether route matches the signal. A pure function: it
// reads nothing but its arguments.
//
//   - A disabled route matches nothing.
//   - The route's categories and projects, when set, narrow every signal,
//     floor-type and derived ones included.
//   - Within them, a floor-type signal matches a route that includes floor
//     types, and a derived signal one that includes derived signals,
//     whatever their severity and confidence.
//   - Every other signal must reach both the severity threshold and the
//     minimum confidence.
func Matches(route Route, s SignalView) bool {
	if !route.Enabled {
		return false
	}
	if len(route.Categories) > 0 && !slices.Contains(route.Categories, s.Category) {
		return false
	}
	if len(route.ProjectIDs) > 0 && !slices.Contains(route.ProjectIDs, s.ProjectID) {
		return false
	}
	if s.Floor && route.IncludeFloorTypes {
		return true
	}
	if s.Derived && route.IncludeDerived {
		return true
	}
	if s.Severity.Rank() < 0 || s.Severity.Rank() < route.MinSeverity.Rank() {
		return false
	}
	rank := ConfidenceRank(s.Confidence, s.Origin)
	return rank >= 0 && rank >= ConfidenceRank(route.MinConfidence, "")
}

// Match returns the routes that match the signal, in their order.
func Match(routes []Route, s SignalView) []Route {
	var out []Route
	for _, route := range routes {
		if Matches(route, s) {
			out = append(out, route)
		}
	}
	return out
}
