package repos

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// GuardrailVerdict is one row of gateway.guardrail_verdicts (migration 0214,
// ADR-0043 decision 1): the result of one guardrail detector on one LLM
// request of a run. The row holds no content: no inspected text and no
// matched text.
type GuardrailVerdict struct {
	OccurredAt   time.Time
	Route        string
	Stage        string
	Row          string
	Detector     string
	DetectorType string
	Action       string
	Outcome      string
	FailMode     string
	Labels       []string
	Findings     int32
	MaxScore     float32
	LatencyMS    int64
	Runs         int32
}

// verdictFactKey is one verdict fact: its event_id (ADR-0058 E1.1), or the
// row id for a row written before the gateway stamped ids. The gateway may
// write a verdict twice with the same event_id when an INSERT's outcome was
// unknown (#2342), so every reader counts or lists distinct facts by it.
const verdictFactKey = `COALESCE(v.event_id::text, v.id::text)`

// GuardrailVerdicts reads up to limit of the guardrail verdicts the LLM
// gateway recorded for a run, oldest first, one per verdict fact. The gateway
// writes them with its request log, keyed by the execution id, which is the
// run id. They are not part of the run's hash chain: the gateway has no
// channel to append to it.
func (s *RunSteps) GuardrailVerdicts(ctx context.Context, projectID objectids.ProjectID, runID string, limit int) ([]GuardrailVerdict, error) {
	rows, err := s.pool.Query(ctx, `
SELECT occurred_at, route, stage, row_name, detector, detector_type, action, outcome,
       fail_mode, labels, findings, max_score, latency_ms, runs
  FROM (SELECT DISTINCT ON (`+verdictFactKey+`) v.*
          FROM gateway.guardrail_verdicts v
         WHERE v.execution_id = $1 AND v.project_id = $2
         ORDER BY `+verdictFactKey+`, v.id) AS v
 ORDER BY occurred_at, id
 LIMIT $3`, runID, projectID, limit)
	if err != nil {
		return nil, fmt.Errorf("run steps: read guardrail verdicts: %w", err)
	}
	verdicts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (GuardrailVerdict, error) {
		var v GuardrailVerdict
		err := row.Scan(&v.OccurredAt, &v.Route, &v.Stage, &v.Row, &v.Detector, &v.DetectorType, &v.Action,
			&v.Outcome, &v.FailMode, &v.Labels, &v.Findings, &v.MaxScore, &v.LatencyMS, &v.Runs)
		return v, err
	})
	if err != nil {
		return nil, fmt.Errorf("run steps: read guardrail verdicts: %w", err)
	}
	return verdicts, nil
}

// GuardrailNoticeVerdict is the guardrail verdicts of a run that a chat notice
// reports, aggregated per (stage, entry, detector, action, outcome): the person
// who sent the message must be told when the gateway blocked the request,
// masked part of it, warned about it, or could not run a guardrail whose fail
// mode is closed. Like GuardrailVerdict it holds no content.
type GuardrailNoticeVerdict struct {
	// OccurredAt is the first verdict of the group.
	OccurredAt time.Time
	Stage      string
	Row        string
	Detector   string
	Action     string
	Outcome    string
	// Labels are the distinct labels of the group, sorted.
	Labels []string
	// Requests is the number of verdicts (LLM requests) in the group,
	// counted once per event_id.
	Requests int
	// EventIDs are the maxNoticeEventIDs EARLIEST distinct event ids of the
	// group (ADR-0058 E1.1): the first verdict's signal is the one that
	// opened the ledger row or the coalescing window, so a long run keeps
	// the ids that resolve. They are the key to their signals' notice references
	// (GuardrailNoticeReferences). Empty for rows written before 0302.
	EventIDs []string
}

// maxNoticeEventIDs bounds the event ids read per notice group: one
// resolving reference is enough for a notice.
const maxNoticeEventIDs = 20

// GuardrailNoticeOutcomes are the verdict outcomes a chat notice reports
// (guardrailoutcome.NoticeOutcomes). A pass, a flag and a failure under fail
// mode open say nothing to the person: a flag is an audit record by
// definition, and an open failure changed nothing.
var GuardrailNoticeOutcomes = guardrailoutcome.NoticeOutcomes()

// GuardrailNoticeVerdicts reads the notice verdicts of a run for ONE user: the
// run is read by execution id (the run id) and the caller's own user id, so a
// member of the project reads the notices of their own runs only. The groups
// are built in SQL, so a long run with many requests can never push a blocking
// outcome out of the limit: the number of rows is bounded by the number of
// guardrail entries, not by the number of requests. Oldest group first; verdicts
// written in one statement share occurred_at, so the first row id breaks the tie
// in write order.
func (s *RunSteps) GuardrailNoticeVerdicts(ctx context.Context, projectID objectids.ProjectID, userID int64, runID string, limit int) ([]GuardrailNoticeVerdict, error) {
	rows, err := s.pool.Query(ctx, `
SELECT stage, row_name, detector, action, outcome,
       min(occurred_at) AS first_at,
       count(DISTINCT `+verdictFactKey+`) AS requests,
       COALESCE(array_agg(DISTINCT label ORDER BY label) FILTER (WHERE label IS NOT NULL), '{}') AS labels,
       COALESCE((
         SELECT array_agg(e.event_id ORDER BY e.first_seen, e.event_id)
           FROM (SELECT g.event_id::text AS event_id, min(g.occurred_at) AS first_seen
                   FROM gateway.guardrail_verdicts g
                  WHERE g.execution_id = $1 AND g.project_id = $2 AND g.user_id = $3
                    AND g.outcome = v.outcome AND g.stage IS NOT DISTINCT FROM v.stage
                    AND g.row_name IS NOT DISTINCT FROM v.row_name AND g.detector IS NOT DISTINCT FROM v.detector
                    AND g.action IS NOT DISTINCT FROM v.action AND g.event_id IS NOT NULL
                  GROUP BY g.event_id
                  ORDER BY first_seen, g.event_id
                  LIMIT $6) e), '{}') AS event_ids
  FROM gateway.guardrail_verdicts v
  LEFT JOIN LATERAL unnest(v.labels) AS label ON true
 WHERE execution_id = $1 AND project_id = $2 AND user_id = $3 AND outcome = ANY($4)
 GROUP BY stage, row_name, detector, action, outcome
 ORDER BY first_at, min(id)
 LIMIT $5`, runID, projectID, userID, GuardrailNoticeOutcomes, limit, maxNoticeEventIDs)
	if err != nil {
		return nil, fmt.Errorf("run steps: read guardrail notices: %w", err)
	}
	verdicts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (GuardrailNoticeVerdict, error) {
		var v GuardrailNoticeVerdict
		err := row.Scan(&v.Stage, &v.Row, &v.Detector, &v.Action, &v.Outcome, &v.OccurredAt, &v.Requests, &v.Labels, &v.EventIDs)
		return v, err
	})
	if err != nil {
		return nil, fmt.Errorf("run steps: read guardrail notices: %w", err)
	}
	return verdicts, nil
}

// GuardrailNoticeReferences answers the notice reference (32 lowercase hex
// characters, ADR-0058 E6.8) of each of eventIDs whose signal has one, keyed
// by event id. The caller passes the event ids of verdicts it already read
// for the caller's own run (GuardrailNoticeVerdicts), and the read is held
// to the project's partition, so it never widens what the person sees.
//
// A signal written to the ledger resolves through its row; a signal folded
// into a coalescing window has no row and resolves to the window's oldest
// reference. An event id with no signal (signals off, a dropped signal) is
// absent from the answer: no reference is ever made up here.
func (s *RunSteps) GuardrailNoticeReferences(ctx context.Context, projectID objectids.ProjectID, eventIDs []string) (map[string]string, error) {
	out := map[string]string{}
	if len(eventIDs) == 0 {
		return out, nil
	}
	rows, err := s.pool.Query(ctx, guardrailNoticeReferencesSQL, strconv.FormatInt(projectID.Int64(), 10), eventIDs)
	if err != nil {
		return nil, fmt.Errorf("run steps: read notice references: %w", err)
	}
	type pair struct{ eventID, reference string }
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pair, error) {
		var p pair
		err := row.Scan(&p.eventID, &p.reference)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("run steps: read notice references: %w", err)
	}
	for _, p := range pairs {
		out[p.eventID] = p.reference
	}
	return out, nil
}

// guardrailNoticeReferencesSQL resolves each event id to one reference: the
// ledger row's own reference first (never an epoch link row: a chain
// record, not a signal), else the oldest reference of a window
// of the partition that folded it.
const guardrailNoticeReferencesSQL = `
SELECT ids.event_id::text, replace(ref.reference::text, '-', '')
  FROM (SELECT DISTINCT unnest($2::uuid[]) AS event_id) AS ids
 CROSS JOIN LATERAL (
       SELECT reference FROM (
              SELECT r.reference, 0 AS rank, r.created_at
                FROM elitea_runtime.security_signals sig
                JOIN elitea_runtime.security_signal_references r ON r.signal_id = sig.id
               WHERE sig.event_id = ids.event_id AND sig.partition = $1
                 AND sig.signal_type <> 'chain.epoch_link'
              UNION ALL
              SELECT r.reference, 1 AS rank, r.created_at
                FROM elitea_runtime.security_signal_windows w
                JOIN elitea_runtime.security_signal_references r ON r.window_id = w.id
               WHERE w.partition = $1 AND ids.event_id = ANY (w.folded_event_ids)
       ) AS candidates
        ORDER BY rank, created_at, reference
        LIMIT 1) AS ref`
