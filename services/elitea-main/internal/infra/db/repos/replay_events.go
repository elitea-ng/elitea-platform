package repos

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"

	executionsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/executions"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/jackc/pgx/v5/pgxpool"
)

const maxReplayBatch = 100

const replayEventReset = "execution.replay_reset"

type ReplayEventsRepository struct {
	store sqlExecutor
}

func NewReplayEventsRepository(pool *pgxpool.Pool) (*ReplayEventsRepository, error) {
	store, err := newPostgresSharedStore(pool)
	if err != nil {
		return nil, err
	}
	return &ReplayEventsRepository{store: store}, nil
}

func newReplayEventsRepository(store sqlExecutor) *ReplayEventsRepository {
	return &ReplayEventsRepository{store: store}
}

func (r *ReplayEventsRepository) Replay(ctx context.Context, projectID, executionID string, afterCursor uint64, limit int) ([]executionsapi.DurableEvent, error) {
	projectionProjectID, err := parseProjectID(projectID)
	if err != nil || executionID == "" || afterCursor > math.MaxInt64 || limit <= 0 || limit > maxReplayBatch {
		return nil, executionsapi.ErrInvalidEventStream
	}
	rows, err := r.store.Query(ctx, `
WITH matching_execution AS MATERIALIZED (
    SELECT execution_id, generation
    FROM elitea_runtime.execution_jobs
    WHERE projection_project_id = $1
      AND execution_id = $2
), replay_bounds AS MATERIALIZED (
    SELECT COALESCE(max(s.pruned_through_cursor), 0) AS pruned_through,
           greatest(
               COALESCE(max(s.last_node_cursor), 0),
               COALESCE((
                   SELECT max(r.cursor)
                   FROM elitea_runtime.execution_replay_events AS r
                   WHERE r.projection_project_id = $1
                     AND r.execution_id = $2
               ), 0)
           ) AS high_cursor
    FROM elitea_runtime.execution_replay_state AS s
    JOIN matching_execution AS m
      ON m.execution_id = s.execution_id
     AND m.generation = s.generation
), validated AS MATERIALIZED (
    SELECT b.pruned_through,
           b.high_cursor,
           EXISTS (SELECT 1 FROM matching_execution) AS execution_present,
           ($3::bigint = 0
            OR $3::bigint = b.pruned_through
            OR EXISTS (
                SELECT 1
                FROM elitea_runtime.execution_replay_events AS r
                WHERE r.projection_project_id = $1
                  AND r.execution_id = $2
                  AND r.cursor = $3
            )) AS cursor_recognized,
           CASE
               WHEN $3::bigint < b.pruned_through THEN b.pruned_through
               ELSE $3::bigint
           END AS effective_cursor
    FROM replay_bounds AS b
), replay_rows AS (
    SELECT replay.cursor,
           replay.event_type,
           replay.event_bytes,
           replay.event_digest,
           CASE
               WHEN replay.event_type = 'execution.node_event'
                AND COALESCE(convert_from(replay.event_bytes, 'UTF8')::jsonb ->> 'type', '') IN (
                    'full_message',
                    'agent_hitl_interrupt',
                    'mcp_authorization_required'
                )
               THEN EXISTS (
                   SELECT 1
                   FROM elitea_runtime.output_inbox AS terminal
                   WHERE terminal.execution_id = replay.execution_id
                     AND terminal.generation = replay.generation
                     AND terminal.payload_type = 'AGENT_EXECUTION_RESULT'
                     AND terminal.projected_at IS NOT NULL
               )
               ELSE TRUE
           END AS visible,
           COALESCE(binding.participant_id, 0) AS participant_id,
           COALESCE(binding.addressed_to, '{}'::integer[]) AS addressed_to
    FROM validated AS v
    JOIN elitea_runtime.execution_replay_events AS replay
      ON replay.projection_project_id = $1
     AND replay.execution_id = $2
     AND replay.cursor > v.effective_cursor
    -- shared/0227: the participant an agent run answers as, stamped on its
    -- frames by the event handler (ADR-0050 decision 7b).
    LEFT JOIN elitea_runtime.agent_execution_jobs AS binding
      ON binding.execution_id = replay.execution_id
     AND binding.generation = replay.generation
    WHERE v.execution_present
      AND v.pruned_through >= 0
      AND v.high_cursor >= v.pruned_through
      AND ($3::bigint < v.pruned_through OR ($3::bigint <= v.high_cursor AND v.cursor_recognized))
      AND v.effective_cursor < v.high_cursor
      AND ($3::bigint >= v.pruned_through OR $4::int > 1)
    ORDER BY replay.cursor
    LIMIT $4
)
SELECT v.pruned_through,
       v.high_cursor,
       v.execution_present,
       v.cursor_recognized,
       COALESCE(r.cursor, 0),
       COALESCE(r.event_type, ''),
       COALESCE(r.event_bytes, ''::bytea),
       COALESCE(r.event_digest, ''::bytea),
       COALESCE(r.visible, FALSE),
       COALESCE(r.participant_id, 0),
       COALESCE(r.addressed_to, '{}'::integer[])
FROM validated AS v
LEFT JOIN replay_rows AS r ON TRUE
ORDER BY r.cursor NULLS LAST`,
		projectionProjectID,
		executionID,
		int64(afterCursor),
		limit,
	)
	if err != nil {
		return nil, fmt.Errorf("query durable execution replay: %w", err)
	}
	defer rows.Close()

	events := make([]executionsapi.DurableEvent, 0, limit)
	sawBounds := false
	for rows.Next() {
		var prunedThrough, highCursor, cursor, participantID int64
		var executionPresent, cursorRecognized, visible bool
		var event executionsapi.DurableEvent
		var digestBytes []byte
		var addressedTo []objectids.ParticipantID
		if err := rows.Scan(
			&prunedThrough,
			&highCursor,
			&executionPresent,
			&cursorRecognized,
			&cursor,
			&event.Type,
			&event.Data,
			&digestBytes,
			&visible,
			&participantID,
			&addressedTo,
		); err != nil {
			return nil, fmt.Errorf("scan durable execution replay: %w", err)
		}
		if !sawBounds {
			if !executionPresent || prunedThrough < 0 || highCursor < prunedThrough {
				return nil, executionsapi.ErrInvalidEventStream
			}
			effectiveCursor := int64(afterCursor)
			if effectiveCursor < prunedThrough {
				resetData, marshalErr := json.Marshal(struct {
					Reason string `json:"reason"`
				}{
					Reason: "progress_retention_window_elapsed",
				})
				if marshalErr != nil {
					return nil, fmt.Errorf("encode execution replay reset: %w", marshalErr)
				}
				events = append(events, executionsapi.DurableEvent{
					Cursor: uint64(prunedThrough),
					Type:   replayEventReset,
					Data:   resetData,
				})
			} else if effectiveCursor > highCursor || !cursorRecognized {
				return nil, executionsapi.ErrInvalidEventStream
			}
			sawBounds = true
			if cursor == 0 || len(events) >= limit {
				break
			}
		}
		if len(events) >= limit {
			break
		}
		if cursor <= 0 || len(event.Data) == 0 || len(event.Data) > 64*1024 || !json.Valid(event.Data) {
			return nil, executionsapi.ErrInvalidEventStream
		}
		digest, err := storedDigest(digestBytes)
		if err != nil || runtimedomain.SHA256(event.Data) != digest {
			return nil, executionsapi.ErrInvalidEventStream
		}
		if !visible {
			// A later cursor must not make this projection-hidden event unreachable.
			break
		}
		event.Cursor = uint64(cursor)
		event.Data = append(json.RawMessage(nil), event.Data...)
		if participantID > 0 {
			event.Participant = &executionsapi.EventParticipant{ID: participantID, AddressedTo: widenParticipantIDs(addressedTo)}
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate durable execution replay: %w", err)
	}
	if !sawBounds {
		return nil, executionsapi.ErrInvalidEventStream
	}
	return events, nil
}

var _ executionsapi.EventRepository = (*ReplayEventsRepository)(nil)

func widenParticipantIDs(ids []int32) []int64 {
	widened := make([]int64, 0, len(ids))
	for _, id := range ids {
		widened = append(widened, int64(id))
	}
	return widened
}

// Preceding reads the newest `limit` agent-run events at and before
// throughCursor, oldest first, with the run's participant: a resumed event
// stream restates the participant's state from them. An execution without a
// participant reads none.
func (r *ReplayEventsRepository) Preceding(ctx context.Context, projectID, executionID string, throughCursor uint64, limit int) ([]executionsapi.DurableEvent, error) {
	projectionProjectID, err := parseProjectID(projectID)
	if err != nil || executionID == "" || throughCursor == 0 || throughCursor > math.MaxInt64 || limit <= 0 || limit > maxReplayBatch {
		return nil, executionsapi.ErrInvalidEventStream
	}
	rows, err := r.store.Query(ctx, `
SELECT recent.cursor, recent.event_type, recent.event_bytes, recent.participant_id, recent.addressed_to
FROM (
    SELECT replay.cursor, replay.event_type, replay.event_bytes,
           binding.participant_id, COALESCE(binding.addressed_to, '{}'::integer[]) AS addressed_to
    FROM elitea_runtime.execution_replay_events AS replay
    JOIN elitea_runtime.agent_execution_jobs AS binding
      ON binding.execution_id = replay.execution_id
     AND binding.generation = replay.generation
     AND binding.participant_id IS NOT NULL
    WHERE replay.projection_project_id = $1
      AND replay.execution_id = $2
      AND replay.cursor <= $3
      AND replay.event_type IN ('execution.node_event', 'execution.failed')
    ORDER BY replay.cursor DESC
    LIMIT $4
) AS recent
ORDER BY recent.cursor`, projectionProjectID, executionID, int64(throughCursor), limit)
	if err != nil {
		return nil, fmt.Errorf("query preceding execution events: %w", err)
	}
	defer rows.Close()
	events := []executionsapi.DurableEvent{}
	for rows.Next() {
		var cursor, participantID int64
		var addressedTo []objectids.ParticipantID
		var event executionsapi.DurableEvent
		if err := rows.Scan(&cursor, &event.Type, &event.Data, &participantID, &addressedTo); err != nil {
			return nil, fmt.Errorf("scan preceding execution event: %w", err)
		}
		if cursor <= 0 || participantID <= 0 || !json.Valid(event.Data) {
			continue
		}
		event.Cursor = uint64(cursor)
		event.Data = append(json.RawMessage(nil), event.Data...)
		event.Participant = &executionsapi.EventParticipant{ID: participantID, AddressedTo: widenParticipantIDs(addressedTo)}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate preceding execution events: %w", err)
	}
	return events, nil
}

var _ executionsapi.EventStateSource = (*ReplayEventsRepository)(nil)
