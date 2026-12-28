package securitysignal

// reference_resolve.go: the signal behind a reference token, for the resolve
// routes of story E7.1b (ADR-0058 section 7, issue 2682).
//
// A token names a ledger row, a run, a step and a side, and is signed; the
// resolve routes still re-check it against the ledger: the row must exist
// (retention or erasure may have removed it), and it must carry that step,
// that is its correlation id is the run and its locator's step reference is
// the step and side. So a token resolves only to what a signal carries, and
// never to a step of a run that has no signal.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrReferencedSignalNotFound reports a ledger row that is gone or is not a
// signal.
var ErrReferencedSignalNotFound = errors.New("security signal reference: the signal is not in the ledger")

// ReferencedSignal is what a resolve route reads of a ledger row.
type ReferencedSignal struct {
	ID        int64
	EventID   string
	ProjectID objectids.ProjectID
	Type      string
	// RunID is the signal's correlation_id; StepRef its locator's step
	// reference. Either is empty when the signal has none.
	RunID   string
	StepRef string
}

// Carries reports whether the signal carries the step side ref names.
func (s ReferencedSignal) Carries(ref EvidenceReference) bool {
	return s.ID == ref.SignalID && s.RunID != "" && s.RunID == ref.RunID &&
		s.StepRef == ref.StepID.String()+":"+ref.Side
}

var referencedSignalSQL = `
SELECT s.id, s.event_id::text, ` + RowProjectSQL("s") + `, s.signal_type, s.canonical
  FROM elitea_runtime.security_signals AS s
 WHERE s.id = $1 AND s.signal_type <> 'chain.epoch_link'`

// ReadReferencedSignal reads ledger row id. It does no access check: the
// caller checks the partition and the caller's view.
func ReadReferencedSignal(ctx context.Context, q Querier, id int64) (ReferencedSignal, error) {
	var (
		out       ReferencedSignal
		canonical []byte
	)
	err := q.QueryRow(ctx, referencedSignalSQL, id).Scan(&out.ID, &out.EventID, &out.ProjectID, &out.Type, &canonical)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReferencedSignal{}, ErrReferencedSignalNotFound
	}
	if err != nil {
		return ReferencedSignal{}, fmt.Errorf("read the referenced signal: %w", err)
	}
	var c Canonical
	if err := json.Unmarshal(canonical, &c); err != nil {
		return ReferencedSignal{}, fmt.Errorf("read the referenced signal: %w", err)
	}
	if c.Correlation != nil {
		out.RunID = c.Correlation.CorrelationID
	}
	if c.Signal.Locator != nil {
		out.StepRef = c.Signal.Locator.StepRef
	}
	return out, nil
}

// TypeEvidenceRead is the signal of one read through the central evidence
// reference route.
const TypeEvidenceRead = "access.evidence_read"

// EvidenceReadSignal is the access.evidence_read signal of one accepted
// central read by userID of a signal of projectID, with the reason code the
// reader stated as its one label. It holds no step id, no run id and no
// text.
func EvidenceReadSignal(eventID string, at time.Time, projectID objectids.ProjectID, userID objectids.UserID, reasonCode string) Input {
	in := Input{
		EventID: eventID, Time: at.UTC(), ProjectID: projectID, Type: TypeEvidenceRead, Disposition: DispositionObserved,
		Actor:  InputActor{Type: "user", UserID: userID, Role: "subject"},
		Labels: []string{LabelReason + reasonCode},
	}
	return in
}
