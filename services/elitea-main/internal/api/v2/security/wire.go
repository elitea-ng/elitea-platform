package security

import (
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The wire shapes (v2.yaml SecuritySignalList, SecuritySignalSummary and
// SecuritySignalDetail). No field can hold a user id: a person is a subject
// surrogate as the ledger stores it (wire_reflect_test.go walks every field).

// SignalList is one page of the list.
type SignalList struct {
	Signals []SignalSummary `json:"signals"`
	// NextCursor is set when another page exists.
	NextCursor *string `json:"next_cursor"`
}

// Actor is who the signal is about. ID is a subject surrogate for a person
// (type user or principal), never a user id. Role is subject or affected;
// a stored form without a role reads as subject.
type Actor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Role string `json:"role"`
}

// Target is what the signal is about: an agent and its release, or a
// person by a subject surrogate.
type Target struct {
	Type      string `json:"type,omitempty"`
	ID        string `json:"id,omitempty"`
	ReleaseID string `json:"release_id,omitempty"`
}

// Correlation names the run, the conversation and the trace: what the
// evidence link needs.
type Correlation struct {
	ExecutionID    *string `json:"execution_id"`
	ConversationID *string `json:"conversation_id"`
	TraceID        *string `json:"trace_id"`
}

// SignalSummary is one row of the list.
type SignalSummary struct {
	SignalID string `json:"signal_id"`
	// ProjectID owns the signal; null is the platform partition (the contract
	// never sends the nil GUID out).
	ProjectID   *objectids.ProjectID `json:"project_id"`
	Time        time.Time            `json:"time"`
	RecordedAt  time.Time            `json:"recorded_at"`
	Type        string               `json:"type"`
	Category    string               `json:"category"`
	Severity    string               `json:"severity"`
	Confidence  *string              `json:"confidence"`
	Disposition *string              `json:"disposition"`
	Origin      string               `json:"origin"`
	Actor       Actor                `json:"actor"`
	Target      *Target              `json:"target"`
	// Count is how many occurrences the row stands for (1 unless coalesced
	// or derived).
	Count       int64       `json:"count"`
	Floor       bool        `json:"floor"`
	Derived     bool        `json:"derived"`
	Correlation Correlation `json:"correlation"`
	// TriageState is the current triage state: new, acknowledged, resolved
	// or false_positive (E5.5a).
	TriageState string `json:"triage_state"`
}

// SignalDetail is one signal: the summary, the signal object of the
// elitea.audit.v1 envelope as stored, and the contributing signals of a
// derived signal.
type SignalDetail struct {
	SignalSummary
	// Signal is the envelope's signal object as the ledger chained it:
	// its detector, provenance (author is a surrogate), locator, labels,
	// evidence digests and the coalescing fields.
	Signal securitysignal.Signal `json:"signal"`
	// ContributingSignalIDs are the event ids of the signals that made a
	// derived signal fire (at most 20); empty for any other signal.
	ContributingSignalIDs []string `json:"contributing_signal_ids"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (d decoded) summary() SignalSummary {
	c := d.canonical
	s := c.Signal
	role := c.Actor.Role
	if role == "" {
		role = ActorRoleSubject
	}
	origin := s.Origin
	if origin == "" {
		origin = securitysignal.OriginServer
	}
	count := s.Count
	if count < 1 {
		count = 1
	}
	out := SignalSummary{
		SignalID:    d.record.EventID,
		ProjectID:   projectOrNull(d.record.ProjectID),
		Time:        d.record.OccurredAt.UTC(),
		RecordedAt:  d.record.RecordedAt.UTC(),
		Type:        s.Type,
		Category:    s.Category,
		Severity:    string(s.Severity),
		Confidence:  optional(string(s.Confidence)),
		Disposition: optional(string(s.Disposition)),
		Origin:      origin,
		Actor:       Actor{Type: c.Actor.Type, ID: c.Actor.ID, Role: role},
		Count:       count,
		Floor:       securitysignal.IsFloorType(s.Type),
		Derived:     s.Category == securitysignal.DerivedCategory,
		TriageState: d.record.TriageState,
	}
	if out.TriageState == "" {
		out.TriageState = TriageNew
	}
	if t := c.Target; t != nil && (t.Type != "" || t.ID != "" || t.ReleaseID != "") {
		out.Target = &Target{Type: t.Type, ID: t.ID, ReleaseID: t.ReleaseID}
	}
	if corr := c.Correlation; corr != nil {
		out.Correlation = Correlation{
			ExecutionID:    optional(corr.CorrelationID),
			ConversationID: optional(corr.ConversationID),
			TraceID:        optional(corr.TraceID),
		}
	}
	return out
}

func (d decoded) detail() SignalDetail {
	out := SignalDetail{
		SignalSummary:         d.summary(),
		Signal:                d.canonical.Signal,
		ContributingSignalIDs: []string{},
	}
	if out.Derived {
		// A derived signal carries its contributing event ids in the
		// coalescing field folded (securitysignal/derived.go).
		out.ContributingSignalIDs = append(out.ContributingSignalIDs, d.canonical.Signal.Folded...)
	}
	return out
}

// projectOrNull is the project of a partition on the wire: null for the
// platform partition, which the database holds as the nil GUID.
func projectOrNull(id objectids.ProjectID) *objectids.ProjectID {
	if !id.Valid() {
		return nil
	}
	return &id
}
