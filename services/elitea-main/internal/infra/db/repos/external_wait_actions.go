package repos

// Check now, Continue now and the waiting card's list (ADR-0045 Amendment 1,
// A1.8; issue 4122): who may act, the per-minute compare-and-set, the
// after-commit live event of a poll, and the line a resume leaves on the
// response.
//
// Who may act is the ledger's rule, not a new one. Both are user participants
// of the conversation. Continue now is further limited to the people who may
// answer the run's cards (lockOwnedResponse: the conversation's author or the
// question's author). A project administrator outside the conversation can do
// neither: the admin tools are suspension and emergency stop, not answering a
// person's run.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

var _ conditionwait.ActionStore = (*ExternalWaitRepository)(nil)

// ExternalWaitUpdatedEventType is the project-plane event the waiting card
// reads, at most once per poll of its target.
const ExternalWaitUpdatedEventType = "agent_external_wait_updated"

const participantOfResponseSQL = `
SELECT conversation.id
FROM chat_message_group response
JOIN chat_conversations conversation ON conversation.id = response.conversation_id
WHERE response.uuid = $1::uuid
 AND EXISTS (
   SELECT 1 FROM chat_participant_mapping mapping
   JOIN chat_participants participant ON participant.id = mapping.participant_id AND participant.entity_name = 'user'
   WHERE mapping.conversation_id = conversation.id
    AND participant.entity_meta->>'id' ~ '^[1-9][0-9]{0,17}$' AND participant.entity_meta->>'id' = $2::uuid::text)`

// authorizeWaitCaller checks the caller on the transaction: a user
// participant of the response's conversation, and with author the person who
// may answer the run's cards. A missing response and a foreign one are
// indistinguishable (ErrNotAllowed).
func authorizeWaitCaller(ctx context.Context, tx sqlExecutor, selector conditionwait.Selector, author bool) error {
	if author {
		_, err := lockOwnedResponse(ctx, tx, domain.Selector{ProjectID: selector.ProjectID,
			ActorUserID: selector.ActorUserID, ResponseMessageID: selector.ResponseMessageID}, false)
		if errors.Is(err, domain.ErrNotAllowed) {
			return conditionwait.ErrNotAllowed
		}
		return err
	}
	var conversationID objectids.ConversationID
	err := tx.QueryRow(ctx, participantOfResponseSQL, selector.ResponseMessageID, selector.ActorUserID).Scan(&conversationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return conditionwait.ErrNotAllowed
	}
	return err
}

func (r *ExternalWaitRepository) checkWaitPermission(ctx context.Context, tx sqlExecutor, selector conditionwait.Selector,
	permission string) error {
	err := r.interrupts.permissions(ctx, tx, selector.ProjectID, selector.ActorUserID, permission)
	if errors.Is(err, domain.ErrNotAllowed) {
		return conditionwait.ErrNotAllowed
	}
	return err
}

func validWaitSelector(selector conditionwait.Selector) bool {
	return selector.ProjectID.Valid() && selector.ActorUserID.Valid() && domain.ValidResponseMessageID(selector.ResponseMessageID)
}

const waitDetailSelect = `
SELECT w.wait_id::text, w.project_id, COALESCE(w.application_id, '00000000-0000-0000-0000-000000000000'::uuid), w.actor_user_id, w.conversation_uuid::text,
       w.root_response_id::text, w.state, w.interrupt_key IS NOT NULL, w.governed, w.toolkit_id, w.spec::text,
       w.created_at, w.wait_until, w.timeout_lowered, COALESCE(t.host, ''), COALESCE(t.sha, ''), t.last_state,
       w.last_checked_at, w.summary, COALESCE(w.resumed_by, ''), COALESCE(w.resumed_by_user_id, 0),
       COALESCE(w.interrupt_key, ''), w.tool_call_id,
       COALESCE((SELECT jsonb_path_query_array(convert_from(card.card_json, 'UTF8')::jsonb, '$.parent_agent_path[*].name')
                 FROM elitea_runtime.execution_interrupts card
                 WHERE card.root_response_id = w.root_response_id AND card.interrupt_key = w.interrupt_key), '[]'::jsonb)
FROM elitea_runtime.external_waits w
LEFT JOIN elitea_runtime.external_condition_targets t ON t.target_id = w.target_id`

func scanWaitDetail(row sqlRow) (conditionwait.WaitDetail, error) {
	var detail conditionwait.WaitDetail
	var spec string
	var lastState, summary, path []byte
	var checked *time.Time
	var resumedBy string
	if err := row.Scan(&detail.WaitID, &detail.ProjectID, &detail.ApplicationID, &detail.ActorUserID,
		&detail.ConversationUUID, &detail.ResponseID, &detail.State, &detail.Armed, &detail.Governed, &detail.ToolkitID,
		&spec, &detail.CreatedAt, &detail.WaitUntil, &detail.TimeoutLowered, &detail.Host, &detail.SHA, &lastState,
		&checked, &summary, &resumedBy, &detail.ResumedByUserID, &detail.InterruptKey, &detail.ToolCallID, &path); err != nil {
		return detail, err
	}
	decoded, err := externalwait.DecodeSpec([]byte(spec))
	if err != nil {
		return detail, err
	}
	detail.Spec = decoded
	if len(lastState) > 0 {
		var snapshot externalwait.Snapshot
		if json.Unmarshal(lastState, &snapshot) == nil {
			detail.LastState = &snapshot
		}
	}
	if checked != nil {
		detail.LastCheckedAt = *checked
	}
	detail.Summary = summary
	_ = json.Unmarshal(path, &detail.AgentPath)
	detail.ResumedBy = externalwait.ResumedBy(resumedBy)
	return detail, nil
}

// ListWaits lists the open, armed waits of a response for a user participant.
func (r *ExternalWaitRepository) ListWaits(ctx context.Context, selector conditionwait.Selector) ([]conditionwait.WaitDetail, error) {
	if !validWaitSelector(selector) {
		return nil, conditionwait.ErrNotAllowed
	}
	waits := []conditionwait.WaitDetail{}
	err := r.interrupts.projects.WithinProjectTx(ctx, selector.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx sqlExecutor) error {
			if err := authorizeWaitCaller(ctx, tx, selector, false); err != nil {
				return err
			}
			if err := r.checkWaitPermission(ctx, tx, selector, domain.PermissionList); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, waitDetailSelect+`
WHERE w.root_response_id = $1::uuid AND w.project_id = $2 AND w.state = 'WAITING' AND w.interrupt_key IS NOT NULL
ORDER BY w.created_at LIMIT 16`, selector.ResponseMessageID, selector.ProjectID)
			if err != nil {
				return err
			}
			for rows.Next() {
				detail, err := scanWaitDetail(rows)
				if err != nil {
					rows.Close()
					return err
				}
				waits = append(waits, detail)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			// Only the people who may answer the run's cards may continue it.
			canContinue := authorizeWaitCaller(ctx, tx, selector, true) == nil
			for index := range waits {
				waits[index].CanContinue = canContinue
			}
			return nil
		})
	if err != nil {
		return nil, fmt.Errorf("list external waits: %w", err)
	}
	return waits, nil
}

// AuthorizeWait reads one wait for the caller (see conditionwait.ActionStore).
func (r *ExternalWaitRepository) AuthorizeWait(ctx context.Context, selector conditionwait.Selector, waitID string,
	author bool) (conditionwait.WaitDetail, error) {
	if !validWaitSelector(selector) {
		return conditionwait.WaitDetail{}, conditionwait.ErrNotAllowed
	}
	var detail conditionwait.WaitDetail
	err := r.interrupts.projects.WithinProjectTx(ctx, selector.ProjectID,
		pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx sqlExecutor) error {
			if err := authorizeWaitCaller(ctx, tx, selector, author); err != nil {
				return err
			}
			permission := domain.PermissionList
			if author {
				permission = domain.PermissionDecide
			}
			if err := r.checkWaitPermission(ctx, tx, selector, permission); err != nil {
				return err
			}
			var err error
			detail, err = scanWaitDetail(tx.QueryRow(ctx, waitDetailSelect+`
WHERE w.wait_id = NULLIF($1::text, '')::uuid AND w.root_response_id = $2::uuid AND w.project_id = $3`,
				waitID, selector.ResponseMessageID, selector.ProjectID))
			if errors.Is(err, pgx.ErrNoRows) {
				return conditionwait.ErrWaitNotFound
			}
			return err
		})
	if err != nil {
		if errors.Is(err, conditionwait.ErrNotAllowed) || errors.Is(err, conditionwait.ErrWaitNotFound) {
			return conditionwait.WaitDetail{}, err
		}
		return conditionwait.WaitDetail{}, fmt.Errorf("authorize external wait: %w", err)
	}
	detail.CanContinue = author
	return detail, nil
}

// ReadWait re-reads a wait.
func (r *ExternalWaitRepository) ReadWait(ctx context.Context, waitID string) (conditionwait.WaitDetail, bool, error) {
	detail, err := scanWaitDetail(r.pool.QueryRow(ctx, waitDetailSelect+` WHERE w.wait_id = NULLIF($1::text, '')::uuid`, waitID))
	if errors.Is(err, pgx.ErrNoRows) {
		return conditionwait.WaitDetail{}, false, nil
	}
	if err != nil {
		return conditionwait.WaitDetail{}, false, fmt.Errorf("read external wait: %w", err)
	}
	return detail, true, nil
}

// RequestCheck takes the once-a-minute compare-and-set, moves the target's
// next poll to now, and writes run.external_wait.check_requested, all in one
// transaction: the limit holds across replicas, and a refused call writes
// nothing.
func (r *ExternalWaitRepository) RequestCheck(ctx context.Context, selector conditionwait.Selector, waitID string,
	interval time.Duration) (time.Duration, error) {
	var left time.Duration
	err := r.interrupts.projects.WithinProjectTx(ctx, selector.ProjectID, interruptWriteTx, func(tx sqlExecutor) error {
		left = 0
		var targetID *string
		err := tx.QueryRow(ctx, `
UPDATE elitea_runtime.external_waits
SET check_requested_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE wait_id = $1::uuid AND project_id = $2 AND state = 'WAITING'
  AND (check_requested_at IS NULL OR check_requested_at <= clock_timestamp() - make_interval(secs => $3::double precision))
RETURNING target_id::text`, waitID, selector.ProjectID, interval.Seconds()).Scan(&targetID)
		if errors.Is(err, pgx.ErrNoRows) {
			var remaining float64
			err = tx.QueryRow(ctx, `
SELECT GREATEST(1, ceil(extract(epoch FROM check_requested_at + make_interval(secs => $3::double precision) - clock_timestamp())))
FROM elitea_runtime.external_waits
WHERE wait_id = $1::uuid AND project_id = $2 AND state = 'WAITING' AND check_requested_at IS NOT NULL`,
				waitID, selector.ProjectID, interval.Seconds()).Scan(&remaining)
			if errors.Is(err, pgx.ErrNoRows) {
				return conditionwait.ErrWaitNotOpen
			}
			if err != nil {
				return err
			}
			left = time.Duration(remaining) * time.Second
			return nil
		}
		if err != nil {
			return err
		}
		if targetID != nil {
			if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.external_condition_targets
SET next_poll_at = LEAST(next_poll_at, clock_timestamp()), updated_at = clock_timestamp()
WHERE target_id = $1::uuid`, *targetID); err != nil {
				return err
			}
		}
		wait, found, err := scanWaitRowOn(ctx, tx, waitID)
		if err != nil || !found {
			return err
		}
		return recordExternalWaitEvent(ctx, tx, externalWaitAudit{
			ProjectID: wait.ProjectID, Event: "check_requested", WaitID: wait.WaitID, ExecutionID: wait.ParkedExecution,
			// The principal of this event is the person who asked.
			OwnerUserID: selector.ActorUserID, ConversationID: wait.ConversationUUID, ToolkitID: wait.ToolkitID,
			ConditionType: wait.ConditionType, Repository: wait.Repository, SHA: wait.SHA, PersonID: selector.ActorUserID,
		})
	})
	if err != nil {
		if errors.Is(err, conditionwait.ErrWaitNotOpen) {
			return 0, err
		}
		return 0, fmt.Errorf("request external wait check: %w", err)
	}
	return left, nil
}

func scanWaitRowOn(ctx context.Context, tx sqlExecutor, waitID string) (waitRow, bool, error) {
	wait, err := scanWaitRow(tx.QueryRow(ctx, waitRowSelect, waitID))
	if errors.Is(err, pgx.ErrNoRows) {
		return waitRow{}, false, nil
	}
	return wait, err == nil, err
}

// RequestRecheck moves the next poll of every waiting target of the project's
// repository and commit to now, at most once per interval per target (the
// optional webhook, A1.7). It reads no wait and writes no check state: the
// poll that follows decides. The match is on the project, the repository
// (case-insensitively, as GitHub names it) and the full commit SHA, so a
// target of another project is never touched.
func (r *ExternalWaitRepository) RequestRecheck(ctx context.Context, projectID objectids.ProjectID, repository, sha string,
	interval time.Duration) (int, error) {
	return requestRecheck(ctx, r.pool, projectID, repository, sha, interval)
}

// pgxQuerier is the one statement the re-check needs (a *pgxpool.Pool).
type pgxQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func requestRecheck(ctx context.Context, pool pgxQuerier, projectID objectids.ProjectID, repository, sha string,
	interval time.Duration) (int, error) {
	if !projectID.Valid() || !externalwait.ValidRepository(repository) || !externalwait.ValidSHA(sha) {
		return 0, nil
	}
	var moved int
	err := pool.QueryRow(ctx, `
WITH moved AS (
  UPDATE elitea_runtime.external_condition_targets t
  SET next_poll_at = LEAST(t.next_poll_at, clock_timestamp()), recheck_requested_at = clock_timestamp(),
      updated_at = clock_timestamp()
  WHERE t.project_id = $1 AND lower(t.repository) = lower($2) AND t.sha = $3
    AND (t.recheck_requested_at IS NULL
         OR t.recheck_requested_at <= clock_timestamp() - make_interval(secs => $4::double precision))
    AND EXISTS (SELECT 1 FROM elitea_runtime.external_waits w
                WHERE w.target_id = t.target_id AND w.state = 'WAITING' AND w.armed_at IS NOT NULL)
  RETURNING 1
)
SELECT count(*) FROM moved`, projectID, repository, sha, interval.Seconds()).Scan(&moved)
	if err != nil {
		return 0, fmt.Errorf("request external condition recheck: %w", err)
	}
	return moved, nil
}

// RecheckPool is the webhook's composition when only the pool is at hand:
// it moves the same targets' next poll the same way.
type RecheckPool struct{ querier pgxQuerier }

// NewRecheckPool builds the webhook's re-check on a connection pool.
func NewRecheckPool(querier pgxQuerier) (*RecheckPool, error) {
	if querier == nil {
		return nil, errors.New("recheck pool is required")
	}
	return &RecheckPool{querier: querier}, nil
}

// Recheck moves the matching targets' next poll to now, debounced.
func (p *RecheckPool) Recheck(ctx context.Context, projectID objectids.ProjectID, repository, sha string) (int, error) {
	return requestRecheck(ctx, p.querier, projectID, repository, sha, externalwait.RecheckInterval)
}

// waitUpdatedNotices builds, after a poll committed, one live
// agent_external_wait_updated event per wait the poll wrote a summary for,
// each for the readers of the wait's conversation (read in the wait's project
// transaction). A lost event costs a refresh, never state, so a failure here
// is the caller's to log and drop.
func (r *ExternalWaitRepository) waitUpdatedNotices(ctx context.Context, summaries map[string][]byte) ([]resolvedNotice, error) {
	notices := make([]resolvedNotice, 0, len(summaries))
	for waitID, summary := range summaries {
		progress, ok := externalwait.ProgressFromSummary(summary)
		if !ok {
			continue
		}
		var projectID objectids.ProjectID
		var conversationID, responseID string
		var checked *time.Time
		err := r.pool.QueryRow(ctx, `
SELECT project_id, conversation_uuid::text, root_response_id::text, last_checked_at
FROM elitea_runtime.external_waits
WHERE wait_id = $1::uuid AND state = 'WAITING' AND interrupt_key IS NOT NULL`, waitID).Scan(
			&projectID, &conversationID, &responseID, &checked)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("external wait update notice: %w", err)
		}
		var audience []int64
		if err := r.interrupts.projects.WithinProjectTx(ctx, projectID,
			pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly}, func(tx sqlExecutor) error {
				return tx.QueryRow(ctx, `SELECT `+conversationReadersSQL("$1::text"), conversationID).Scan(&audience)
			}); err != nil {
			return nil, fmt.Errorf("external wait update notice: readers: %w", err)
		}
		data := map[string]any{
			"conversation_id": conversationID, "root_response_id": responseID, "wait_id": waitID,
			"checks": map[string]any{"total": progress.Total, "running": progress.Running, "passed": progress.Passed,
				"failed": progress.Failed},
		}
		if checked != nil {
			data["last_checked_at"] = checked.UTC().Format(time.RFC3339)
		}
		notices = append(notices, resolvedNotice{projectID: projectID, conversationID: conversationID,
			audience: audience, live: []liveEvent{{eventType: ExternalWaitUpdatedEventType, data: data}}})
	}
	return notices, nil
}

// externalWaitResumeEntry is one line of the response's meta.external_wait_resumes
// (A1.8 resume lines): what ended the wait, in counts and names of states
// only. The web words it ("CI finished: 2 failed, 15 passed. Continuing.");
// no check name, no link and no text of a check is stored here.
type externalWaitResumeEntry struct {
	WaitID                 string               `json:"wait_id"`
	Status                 string               `json:"status"`
	Outcome                string               `json:"outcome,omitempty"`
	ResumedBy              string               `json:"resumed_by"`
	PersonID               objectids.UserID     `json:"person_id,omitzero"`
	PersonName             string               `json:"person_name,omitempty"`
	Counts                 *externalwait.Counts `json:"counts,omitempty"`
	WaitedMinutes          int                  `json:"waited_minutes"`
	ContinuedAutomatically bool                 `json:"continued_automatically"`
	PRNumber               int64                `json:"pr_number,omitempty"`
	NewSHA                 string               `json:"new_sha,omitempty"`
}

// markExternalWaitResume writes the resume line onto the response, in the
// admission transaction that resumes the run, so the line exists exactly when
// the continuation does. A line that cannot be built is skipped: the wait
// resumed, and a missing line costs a sentence, not the run.
func markExternalWaitResume(ctx context.Context, tx sqlExecutor, responseID, waitID string) error {
	var raw []byte
	var resumedBy string
	var personID objectids.UserID
	err := tx.QueryRow(ctx, `
SELECT result, COALESCE(resumed_by, ''), COALESCE(resumed_by_user_id, 0)
FROM elitea_runtime.external_waits WHERE wait_id = $1::uuid`, waitID).Scan(&raw, &resumedBy, &personID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the wait's result: %w", err)
	}
	var result struct {
		Status        string               `json:"status"`
		Outcome       string               `json:"outcome"`
		Counts        *externalwait.Counts `json:"counts"`
		WaitedMinutes int                  `json:"waited_minutes"`
		PRNumber      int64                `json:"pr_number"`
		NewSHA        string               `json:"new_sha"`
	}
	if json.Unmarshal(raw, &result) != nil {
		return nil
	}
	entry := externalWaitResumeEntry{WaitID: waitID, Status: result.Status, Outcome: result.Outcome,
		ResumedBy: resumedBy, Counts: result.Counts, WaitedMinutes: result.WaitedMinutes, PRNumber: result.PRNumber,
		NewSHA: result.NewSHA, ContinuedAutomatically: resumedBy != string(externalwait.ResumedByPerson)}
	if personID.Valid() {
		entry.PersonID = personID
		// The name the conversation shows for the person, bounded; none when
		// the participant row has no name (the line then says "a participant").
		var name *string
		if err := tx.QueryRow(ctx, `
SELECT NULLIF(left(btrim(COALESCE(NULLIF(btrim(participant.entity_meta ->> 'user_name'), ''),
                                  NULLIF(btrim(participant.entity_meta ->> 'name'), ''), '')), 128), '')
FROM chat_participants participant
WHERE participant.entity_name = 'user' AND participant.entity_meta ->> 'id' ~ '^[1-9][0-9]{0,17}$'
  AND participant.entity_meta ->> 'id' = $1::uuid::text
ORDER BY participant.id LIMIT 1`, personID).Scan(&name); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the person's name: %w", err)
		}
		if name != nil {
			entry.PersonName = *name
		}
	}
	encoded, err := json.Marshal([]externalWaitResumeEntry{entry})
	if err != nil {
		return nil
	}
	if _, err := tx.Exec(ctx, `
UPDATE chat_message_group
SET meta = jsonb_set(COALESCE(meta, '{}'::jsonb), '{external_wait_resumes}',
                     COALESCE(meta -> 'external_wait_resumes', '[]'::jsonb) || $2::jsonb, true)
WHERE uuid = $1::uuid`, responseID, string(encoded)); err != nil {
		return fmt.Errorf("mark the response with the resume line: %w", err)
	}
	return nil
}
