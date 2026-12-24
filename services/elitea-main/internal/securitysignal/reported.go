package securitysignal

// Reported signals (ADR-0058 section 4, story E2.4a, issue #2360): the
// batches the sub-application host and the scheduler send through
// SecuritySignalService/Report (internal/transport/runtimegrpc/securitysignal,
// adapted by internal/securitysignal/reportsink).
//
// The reporter passes facts; ingest decides everything else, as for every
// producer. What a reported batch adds:
//
//   - the ownership rule: a reporter-supplied project is only a claim about
//     where the control fired, so a project that does not exist is refused
//     with the reason "project" (counted on the ingest counter) before any
//     write;
//   - all or nothing: one refused signal refuses the batch. IngestReported
//     returns the first refusal and the caller rolls the transaction back.
//     A signal the store switch or a switched-off category keeps out is not
//     a refusal of the reporter: it is counted and left out, and the rest of
//     the batch is stored, so a floor type reported next to it is never
//     lost (ADR-0058 decision 2).

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/projectaccess"
)

// ReasonProject is the refusal reason of a reported signal that names a
// project that does not exist.
const ReasonProject = "project"

// ErrUnknownProject refuses a reported signal whose project does not exist.
var ErrUnknownProject = errors.New("security signal names a project that does not exist")

var projectExistsSQL = "SELECT " + projectaccess.ProjectExists(1)

// switchedOff reports a refusal by an administrator's or operator's switch
// (a category or the whole store off): the signal is left out, not refused.
func switchedOff(err error) bool {
	var re *RejectError
	return errors.As(err, &re) && (re.Reason == ReasonStoreDisabled || re.Reason == ReasonCategoryDisabled)
}

// IngestReported stores a reported batch in tx (READ COMMITTED, as for
// Ingest). It returns nil when every signal is stored (written, folded into
// an open window, or a duplicate of a stored event id) or left out by a
// switch (switchedOff). A *RejectError is
// the first refusal: the caller must roll tx back (a refusal found while
// storing may follow written signals). Any other error is a database
// failure. Outcomes are counted only for a batch stored whole.
//
// Unknown projects are checked first, so a batch refused for its project
// counts that refusal and offers nothing to ingest.
func (i *Ingester) IngestReported(ctx context.Context, tx pgx.Tx, inputs []Input) error {
	if tx == nil {
		return ErrNoTransaction
	}
	known := map[objectids.ProjectID]bool{}
	var refused error
	for _, in := range inputs {
		if in.ProjectID.IsZero() {
			continue
		}
		exists, checked := known[in.ProjectID]
		if !checked {
			if err := tx.QueryRow(ctx, projectExistsSQL, in.ProjectID).Scan(&exists); err != nil {
				return fmt.Errorf("security signal project check: %w", err)
			}
			known[in.ProjectID] = exists
		}
		if !exists {
			err := reject(ReasonProject, ErrUnknownProject)
			i.countErr(ctx, err)
			if refused == nil {
				refused = err
			}
		}
	}
	if refused != nil {
		return refused
	}
	// Every input is checked before anything is stored, so a refused batch
	// stores nothing and counts only its refusals: no outcome is counted for
	// a signal the caller then rolls back.
	all := make([]prepared, len(inputs))
	ready := make([]int, 0, len(inputs))
	for n, in := range inputs {
		p, err := i.prepare(ctx, tx, in)
		if err != nil {
			i.countErr(ctx, err)
			if switchedOff(err) {
				continue
			}
			return err
		}
		all[n] = p
		ready = append(ready, n)
	}
	if len(ready) == 0 {
		return nil
	}
	_, outs, errs, err := i.storeAll(ctx, tx, all, ready)
	if err != nil {
		i.countErr(ctx, err)
		return err
	}
	for _, e := range errs {
		if e != nil {
			i.countErr(ctx, e)
			return e
		}
	}
	for k, n := range ready {
		i.countOutcome(ctx, all[n], outs[k])
	}
	return nil
}
