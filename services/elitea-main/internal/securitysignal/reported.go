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

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/projectaccess"
)

// ReasonProject is the refusal reason of a reported signal that names a
// project that does not exist.
const ReasonProject = "project"

// ErrUnknownProject refuses a reported signal whose project does not exist.
var ErrUnknownProject = errors.New("security signal names a project that does not exist")

var projectExistsSQL = "SELECT " + projectaccess.ProjectExists(1)

// IngestReported stores a reported batch in tx (READ COMMITTED, as for
// Ingest). It returns nil when every signal is stored (written, folded into
// an open window, or a duplicate of a stored event id). A *RejectError is
// the first refusal: the caller must roll tx back, since the signals before
// it may have been written. Any other error is a database failure.
//
// Unknown projects are checked first, so a batch refused for its project
// counts that refusal and offers nothing to ingest.
func (i *Ingester) IngestReported(ctx context.Context, tx pgx.Tx, inputs []Input) error {
	if tx == nil {
		return ErrNoTransaction
	}
	known := map[int64]bool{}
	var refused error
	for _, in := range inputs {
		if in.ProjectID <= 0 {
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
	results, err := i.IngestBatch(ctx, tx, inputs)
	if err != nil {
		return err
	}
	for _, r := range results {
		if r.Err != nil {
			return r.Err
		}
	}
	return nil
}
