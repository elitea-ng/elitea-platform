package securitysignal

// reference_status.go: whether the stored step a reference would name still
// has its content, read at export time (ADR-0058 E7.1a, issue 2429).
//
// The read is the run_steps row only (the digest, the object key and the
// expiry the step_content retention class sets). The object store is never
// called: a row with an object key and no expiry is stored. A batch of
// signals costs one indexed read per run (run_steps_step_key, run_id and
// step_id), never one per signal.

import (
	"context"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/google/uuid"
)

// StepContentStatus is what the export sees of one side of a stored step.
// The values are runevidence.ContentStatus's, plus StepContentAbsent.
type StepContentStatus string

// The step content statuses.
const (
	StepContentStored    StepContentStatus = "stored"
	StepContentExpired   StepContentStatus = "expired"
	StepContentEmpty     StepContentStatus = "empty"
	StepContentNotStored StepContentStatus = "not_stored"
	// StepContentAbsent: no step of that id in that run of that project.
	StepContentAbsent StepContentStatus = "absent"
)

// StepKey names one side of one step of a run of a project.
type StepKey struct {
	ProjectID objectids.ProjectID
	RunID     string
	StepID    uuid.UUID
	Side      string
}

// StepStatusSource answers the content status of each key.
type StepStatusSource interface {
	StepContentStatuses(ctx context.Context, keys []StepKey) (map[StepKey]StepContentStatus, error)
}

// PostgresStepStatus reads the statuses from elitea_runtime.run_steps.
type PostgresStepStatus struct{ DB RowsQuerier }

const stepStatusSQL = `
SELECT step_id, inputs_digest IS NOT NULL, inputs_object_key IS NOT NULL,
       outputs_digest IS NOT NULL, outputs_object_key IS NOT NULL, content_expired_at IS NOT NULL
  FROM elitea_runtime.run_steps
 WHERE run_id = $1 AND step_id = ANY($3::uuid[])
   AND EXISTS (SELECT 1 FROM elitea_runtime.run_step_heads h
                WHERE h.run_id = run_steps.run_id AND h.project_id = $2)`

type stepRun struct {
	project objectids.ProjectID
	run     string
}

// StepContentStatuses implements StepStatusSource with one query per run.
// A key whose step is not in the run, or is in another project's run, is
// StepContentAbsent.
func (s PostgresStepStatus) StepContentStatuses(ctx context.Context, keys []StepKey) (map[StepKey]StepContentStatus, error) {
	out := make(map[StepKey]StepContentStatus, len(keys))
	runs := map[stepRun][]uuid.UUID{}
	var order []stepRun
	for _, k := range keys {
		out[k] = StepContentAbsent
		r := stepRun{k.ProjectID, k.RunID}
		if _, seen := runs[r]; !seen {
			order = append(order, r)
		}
		runs[r] = append(runs[r], k.StepID)
	}
	for _, r := range order {
		found, err := s.readRun(ctx, r, runs[r])
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			if k.ProjectID != r.project || k.RunID != r.run {
				continue
			}
			if row, ok := found[k.StepID]; ok {
				out[k] = row.status(k.Side)
			}
		}
	}
	return out, nil
}

type stepStatusRow struct {
	inDigest, inKey, outDigest, outKey, expired bool
}

// status is the content status of one side. content_expired_at is one
// stamp for the whole row, and the retention sweep keeps the object keys,
// so a side is expired only when it had an object key: a side with a
// digest and no key was never stored, whatever the stamp says.
// (runevidence.Record.Status checks the stamp first; for the reason a
// receiver reads, never stored is the true one.)
func (r stepStatusRow) status(side string) StepContentStatus {
	digest, key := r.inDigest, r.inKey
	if side == SideOutputs {
		digest, key = r.outDigest, r.outKey
	}
	switch {
	case !digest:
		return StepContentEmpty
	case !key:
		return StepContentNotStored
	case r.expired:
		return StepContentExpired
	default:
		return StepContentStored
	}
}

func (s PostgresStepStatus) readRun(ctx context.Context, r stepRun, steps []uuid.UUID) (map[uuid.UUID]stepStatusRow, error) {
	rows, err := s.DB.Query(ctx, stepStatusSQL, r.run, r.project, steps)
	if err != nil {
		return nil, fmt.Errorf("read the step content status: %w", err)
	}
	defer rows.Close()
	found := map[uuid.UUID]stepStatusRow{}
	for rows.Next() {
		var (
			id  uuid.UUID
			row stepStatusRow
		)
		if err := rows.Scan(&id, &row.inDigest, &row.inKey, &row.outDigest, &row.outKey, &row.expired); err != nil {
			return nil, fmt.Errorf("read the step content status: %w", err)
		}
		found[id] = row
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the step content status: %w", err)
	}
	return found, nil
}
