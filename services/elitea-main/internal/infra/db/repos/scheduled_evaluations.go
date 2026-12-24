package repos

// The storage of the scheduled evaluation of default versions (issue 4162,
// shared 0401): which agents take part, what the scheduler last saw and
// scored, and the claim that lets one replica start an agent.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/releasegate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scheduledeval"
)

// ScheduledEvaluations stores the scheduler's state.
type ScheduledEvaluations struct {
	pool  *pgxpool.Pool
	gates *ReleaseGates
}

// NewScheduledEvaluations builds the store over pool.
func NewScheduledEvaluations(pool *pgxpool.Pool) (*ScheduledEvaluations, error) {
	gates, err := NewReleaseGates(pool)
	if err != nil {
		return nil, err
	}
	return &ScheduledEvaluations{pool: pool, gates: gates}, nil
}

var _ scheduledeval.Store = (*ScheduledEvaluations)(nil)

// ListSuites answers the agent's gate suites.
func (s *ScheduledEvaluations) ListSuites(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]releasegate.SuiteConfig, error) {
	return s.gates.ListSuites(ctx, tenantProjectID, applicationID)
}

// Candidates answers the agents to look at. The query part "looked" picks them: the ones
// checked longest ago, one per project before any project's second. The final
// order gives the free slots out: the agents of a project in the order of
// their last attempt, and the project that was served longest ago first, so a
// project with many agents takes one place per round.
func (s *ScheduledEvaluations) Candidates(ctx context.Context, attemptedBefore time.Time, limit int) ([]scheduledeval.Candidate, error) {
	rows, err := s.pool.Query(ctx, `
		WITH cadence AS (
			SELECT tenant_project_id, application_id,
			       jsonb_object_agg(dataset_id::text, reevaluate_every_days) AS periods
			FROM elitea_lifecycle.release_gate_suites
			WHERE reevaluate_every_days IS NOT NULL
			GROUP BY tenant_project_id, application_id
		), agents AS (
			SELECT cadence.*, COALESCE(state.attempt, 0) AS attempt, state.checked_at,
			       state.attempt_started_at, state.attempt_ended_at,
			       state.seen_version_id, state.seen_digest, state.seen_since,
			       state.scored_version_id, state.scored_digest,
			       COALESCE(state.suite_scores, '{}'::jsonb) AS suite_scores,
			       max(state.attempt_started_at) OVER (PARTITION BY cadence.tenant_project_id) AS project_served_at
			FROM cadence
			LEFT JOIN elitea_lifecycle.scheduled_evaluations AS state
			  ON state.tenant_project_id = cadence.tenant_project_id
			 AND state.application_id = cadence.application_id
		), looked AS (
			SELECT agents.*,
			       row_number() OVER (PARTITION BY tenant_project_id
			                          ORDER BY checked_at NULLS FIRST, application_id) AS place
			FROM agents
			WHERE attempt_started_at IS NULL
			   OR (attempt_ended_at IS NOT NULL AND attempt_started_at <= $1)
			ORDER BY place, checked_at NULLS FIRST, tenant_project_id
			LIMIT $2
		)
		SELECT looked.tenant_project_id, looked.application_id, looked.periods, looked.attempt,
		       looked.seen_version_id, looked.seen_digest, looked.seen_since,
		       looked.scored_version_id, looked.scored_digest, looked.suite_scores,
		       release.application_version_id,
		       COALESCE(release.definition ->> 'instructions', ''),
		       COALESCE(release.definition -> 'llm_settings' ->> 'model_name', '')
		FROM looked
		LEFT JOIN elitea_lifecycle.application_release_heads AS head
		  ON head.tenant_project_id = looked.tenant_project_id
		 AND head.application_id = looked.application_id
		LEFT JOIN elitea_lifecycle.application_releases AS release
		  ON release.id = head.release_id
		 AND release.tenant_project_id = head.tenant_project_id
		 AND release.application_id = head.application_id
		ORDER BY row_number() OVER (PARTITION BY looked.tenant_project_id
		                            ORDER BY looked.attempt_started_at NULLS FIRST, looked.application_id),
		         looked.project_served_at NULLS FIRST, looked.tenant_project_id`, attemptedBefore, limit)
	if err != nil {
		return nil, fmt.Errorf("scheduled evaluations: candidates: %w", err)
	}
	candidates, err := pgx.CollectRows(rows, scanScheduledCandidate)
	if err != nil {
		return nil, fmt.Errorf("scheduled evaluations: candidates: %w", err)
	}
	return candidates, nil
}

func scanScheduledCandidate(row pgx.CollectableRow) (scheduledeval.Candidate, error) {
	var candidate scheduledeval.Candidate
	var seenVersion, scoredVersion *objectids.ApplicationVersionID
	var releaseVersion *int64
	var seenDigest, scoredDigest []byte
	var seenAt *time.Time
	var release scheduledeval.Version
	if err := row.Scan(&candidate.TenantProjectID, &candidate.ApplicationID, &candidate.Periods, &candidate.Attempt,
		&seenVersion, &seenDigest, &seenAt, &scoredVersion, &scoredDigest, &candidate.SuiteScores,
		&releaseVersion, &release.Instructions, &release.ModelName); err != nil {
		return scheduledeval.Candidate{}, err
	}
	candidate.Seen = scheduledMark(seenVersion, seenDigest)
	if candidate.Seen != nil && seenAt != nil {
		candidate.SeenSince = *seenAt
	}
	candidate.Scored = scheduledMark(scoredVersion, scoredDigest)
	if releaseVersion != nil {
		release.ID = *releaseVersion
		candidate.Release = &release
	}
	return candidate, nil
}

func scheduledMark(versionID *objectids.ApplicationVersionID, digest []byte) *scheduledeval.Mark {
	if versionID == nil || len(digest) != sha256.Size {
		return nil
	}
	return &scheduledeval.Mark{VersionID: *versionID, Digest: [sha256.Size]byte(digest)}
}

// Now answers the database's clock: one clock for every replica.
func (s *ScheduledEvaluations) Now(ctx context.Context) (time.Time, error) {
	var now time.Time
	if err := s.pool.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("scheduled evaluations: read the clock: %w", err)
	}
	return now, nil
}

// DefaultVersions reads the version a chat with each agent runs: its default
// version, else `base`, else the first (the rule of cardVersionJoin).
func (s *ScheduledEvaluations) DefaultVersions(ctx context.Context, tenantProjectID objectids.ProjectID, applicationIDs []objectids.ApplicationID) (map[objectids.ApplicationID]scheduledeval.Version, error) {
	versions := make(map[objectids.ApplicationID]scheduledeval.Version, len(applicationIDs))
	schema, err := tenantSchema(strconv.FormatInt(tenantProjectID.Int64(), 10))
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT a.id::bigint, v.id::bigint, COALESCE(v.instructions, ''),
		       COALESCE(v.llm_settings ->> 'model_name', '')
		FROM %[1]s.applications AS a
		CROSS JOIN LATERAL (
			SELECT cv.id, cv.instructions, cv.llm_settings
			FROM %[1]s.application_versions AS cv
			WHERE cv.application_id = a.id
			ORDER BY (cv.id::text = COALESCE(a.meta->>'`+defaultVersionMetaKey+`', '')) DESC,
			         (cv.name = '`+defaultVersionName+`') DESC, cv.id
			LIMIT 1
		) AS v
		WHERE a.id = ANY($1::bigint[])
		  AND COALESCE(a.meta->>'system', '') = ''`, schema), applicationIDs)
	if err == nil {
		var application objectids.ApplicationID
		var version scheduledeval.Version
		_, err = pgx.ForEachRow(rows,
			[]any{&application, &version.ID, &version.Instructions, &version.ModelName},
			func() error {
				versions[application] = version
				return nil
			})
	}
	if missingRelation(err) {
		return versions, nil // the project was deleted
	}
	if err != nil {
		return nil, fmt.Errorf("scheduled evaluations: default versions: %w", err)
	}
	return versions, nil
}

// Observe stores that the pass looked at the agent, and the version it saw.
func (s *ScheduledEvaluations) Observe(ctx context.Context, agent scheduledeval.Agent, seen *scheduledeval.Mark, seenSince, now time.Time) error {
	var versionID *objectids.ApplicationVersionID
	var digest []byte
	var since *time.Time
	if seen != nil {
		versionID, digest, since = &seen.VersionID, seen.Digest[:], &seenSince
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO elitea_lifecycle.scheduled_evaluations (
			tenant_project_id, application_id, seen_version_id, seen_digest, seen_since, checked_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (tenant_project_id, application_id) DO UPDATE SET
			seen_version_id = EXCLUDED.seen_version_id,
			seen_digest = EXCLUDED.seen_digest,
			seen_since = EXCLUDED.seen_since,
			checked_at = EXCLUDED.checked_at`,
		agent.TenantProjectID, agent.ApplicationID, versionID, digest, since, now); err != nil {
		return fmt.Errorf("scheduled evaluations: observe: %w", err)
	}
	return nil
}

// Claim starts an attempt. The advisory lock makes the slot count and the
// update one step for every replica; the attempt number makes a claim on an
// old read lose.
func (s *ScheduledEvaluations) Claim(ctx context.Context, candidate scheduledeval.Candidate, reason faults.Code, now time.Time) (int64, error) {
	var attempt int64
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`SELECT pg_advisory_xact_lock(hashtextextended('elitea_lifecycle.scheduled_evaluations', 0))`); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `
			UPDATE elitea_lifecycle.scheduled_evaluations
			SET attempt = attempt + 1, attempt_reason = $4, attempt_started_at = $5,
			    attempt_ended_at = NULL, refusal_code = NULL, run_ids = '{}'
			WHERE tenant_project_id = $1 AND application_id = $2 AND attempt = $3
			RETURNING attempt`,
			candidate.TenantProjectID, candidate.ApplicationID, candidate.Attempt, string(reason), now).Scan(&attempt)
		if errors.Is(err, pgx.ErrNoRows) {
			return scheduledeval.ErrTaken
		}
		if err != nil {
			return err
		}
		// The counts include this claim; a claim over a bound rolls back.
		var open, inProject int
		if err := tx.QueryRow(ctx, `
			SELECT count(*), count(*) FILTER (WHERE tenant_project_id = $1)
			FROM elitea_lifecycle.scheduled_evaluations
			WHERE attempt_started_at IS NOT NULL AND attempt_ended_at IS NULL`,
			candidate.TenantProjectID).Scan(&open, &inProject); err != nil {
			return err
		}
		switch {
		case open > scheduledeval.MaxOpen:
			return scheduledeval.ErrFull
		case inProject > scheduledeval.MaxOpenPerProject:
			return scheduledeval.ErrProjectFull
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("scheduled evaluations: claim: %w", err)
	}
	return attempt, nil
}

// RecordRun adds a run to the attempt and records its suite as scored. The
// suites of another version are forgotten.
func (s *ScheduledEvaluations) RecordRun(ctx context.Context, agent scheduledeval.Agent, attempt int64, run scheduledeval.Run, now time.Time) error {
	digest := run.Version.Digest()
	return s.update(ctx, "record run", `
		UPDATE elitea_lifecycle.scheduled_evaluations
		SET run_ids = CASE WHEN $4::bigint = ANY(run_ids) THEN run_ids ELSE run_ids || $4::bigint END,
		    attempt_ended_at = NULL,
		    scored_version_id = $5, scored_digest = $6,
		    suite_scores = CASE WHEN scored_version_id = $5 AND scored_digest = $6
		                        THEN suite_scores ELSE '{}'::jsonb END
		                   || jsonb_build_object($7::text, $8::timestamptz)
		WHERE tenant_project_id = $1 AND application_id = $2 AND attempt = $3`,
		agent.TenantProjectID, agent.ApplicationID, attempt, run.ID, run.Version.ID, digest[:],
		strconv.FormatInt(run.DatasetID, 10), now)
}

// End ends the attempt.
func (s *ScheduledEvaluations) End(ctx context.Context, agent scheduledeval.Agent, attempt int64, refusal faults.Code, now time.Time) error {
	return s.update(ctx, "end", `
		UPDATE elitea_lifecycle.scheduled_evaluations
		SET attempt_ended_at = $4, refusal_code = NULLIF($5, '')
		WHERE tenant_project_id = $1 AND application_id = $2 AND attempt = $3`,
		agent.TenantProjectID, agent.ApplicationID, attempt, now, string(refusal))
}

// update runs a write fenced by the attempt number. No row means that a later
// attempt replaced this one.
func (s *ScheduledEvaluations) update(ctx context.Context, what, sql string, args ...any) error {
	tag, err := s.pool.Exec(ctx, sql, args...)
	if err != nil {
		return fmt.Errorf("scheduled evaluations: %s: %w", what, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("scheduled evaluations: %s: %w", what, scheduledeval.ErrTaken)
	}
	return nil
}

// OpenAttempts answers the attempts that hold a slot. Claim bounds them.
func (s *ScheduledEvaluations) OpenAttempts(ctx context.Context) ([]scheduledeval.OpenAttempt, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT tenant_project_id, application_id, attempt, attempt_started_at, run_ids
		FROM elitea_lifecycle.scheduled_evaluations
		WHERE attempt_started_at IS NOT NULL AND attempt_ended_at IS NULL
		ORDER BY attempt_started_at`)
	if err != nil {
		return nil, fmt.Errorf("scheduled evaluations: open attempts: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (scheduledeval.OpenAttempt, error) {
		var attempt scheduledeval.OpenAttempt
		err := row.Scan(&attempt.TenantProjectID, &attempt.ApplicationID, &attempt.Attempt, &attempt.StartedAt, &attempt.RunIDs)
		return attempt, err
	})
	if err != nil {
		return nil, fmt.Errorf("scheduled evaluations: open attempts: %w", err)
	}
	return open, nil
}

// AttemptRuns finds the runs of an attempt by their uuids.
func (s *ScheduledEvaluations) AttemptRuns(ctx context.Context, tenantProjectID objectids.ProjectID, uuids []string) ([]scheduledeval.Run, error) {
	schema, err := tenantSchema(strconv.FormatInt(tenantProjectID.Int64(), 10))
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
		SELECT id::bigint, dataset_id::bigint, COALESCE(application_version_id, 0)::bigint,
		       COALESCE(snapshot -> 'agent' ->> 'instructions', ''),
		       COALESCE(snapshot -> 'agent' ->> 'model_name', ''),
		       status IN ('created', 'running')
		FROM %s.eval_runs
		WHERE uuid = ANY($1::text[]::uuid[])
		ORDER BY id`, schema), uuids)
	var runs []scheduledeval.Run
	if err == nil {
		runs, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (scheduledeval.Run, error) {
			var run scheduledeval.Run
			err := row.Scan(&run.ID, &run.DatasetID, &run.Version.ID, &run.Version.Instructions,
				&run.Version.ModelName, &run.Unfinished)
			return run, err
		})
	}
	if missingRelation(err) {
		return nil, nil // the project was deleted
	}
	if err != nil {
		return nil, fmt.Errorf("scheduled evaluations: runs of an attempt: %w", err)
	}
	return runs, nil
}
