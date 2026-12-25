package repos

// The run brief and the goal check of an unattended chain (ADR-0045
// decision 11, #1564; shared 0222).
//
// The brief is frozen: SaveBrief moves brief_state from pending to ready,
// failed or off once, in one conditional UPDATE. A check is written once per
// link: RecordCheck sets run_chain_links.done_check only while it is NULL,
// and the chain's consecutive not_met counts move in the same transaction,
// so a replayed settle hook neither counts twice nor checks twice.
//
// A cloud chain's transcript shows both: meta.run_brief on the root's
// answer and meta.goal_check on the checked run's answer. The tenant
// trigger stamps sync_at on the update, so changes_since carries them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runbrief"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/unattended"
)

// runBriefMeta is meta.run_brief of a chain root's answer.
type runBriefMeta struct {
	State string          `json:"state"`
	Brief *runbrief.Brief `json:"brief,omitempty"`
}

// markRunBrief writes meta.run_brief on a cloud answer.
func markRunBrief(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, messageID string, value runBriefMeta) error {
	return markMessageMeta(ctx, tx, projectID, messageID, map[string]any{"run_brief": value})
}

// runBriefStillPending reports whether the chain's brief is still pending.
func runBriefStillPending(ctx context.Context, tx pgx.Tx, root string) (bool, error) {
	var state string
	err := tx.QueryRow(ctx, `
SELECT brief_state FROM elitea_runtime.run_chains WHERE root_execution_id = $1`, root).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("run brief: read the state: %w", err)
	}
	return state == unattended.BriefPending, nil
}

// markMessageMeta merges fields into one answer's meta.
func markMessageMeta(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, messageID string, fields map[string]any) error {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return err
	}
	mark, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s.chat_message_group
SET meta = COALESCE(meta, '{}'::jsonb) || $2::jsonb
WHERE id = $1::uuid`, schema), messageID, string(mark)); err != nil {
		return fmt.Errorf("run brief: mark the answer: %w", err)
	}
	return nil
}

// ChainBrief reads a chain's brief, its counts and its latest check.
func (r *RunChainsRepository) ChainBrief(ctx context.Context, root string) (runbrief.ChainBrief, bool, error) {
	return readChainBrief(ctx, r.pool, root)
}

func readChainBrief(ctx context.Context, queryer rowQueryer, root string) (runbrief.ChainBrief, bool, error) {
	chain := runbrief.ChainBrief{RootExecutionID: root}
	var brief, failures, last []byte
	err := queryer.QueryRow(ctx, `
SELECT c.project_id, c.owner_user_id, c.origin, c.brief_state, c.brief, c.goal_check_failures,
       (SELECT k.done_check FROM elitea_runtime.run_chain_links AS k
        WHERE k.root_execution_id = c.root_execution_id AND k.done_check IS NOT NULL
        ORDER BY k.continuation_index DESC LIMIT 1)
FROM elitea_runtime.run_chains AS c
WHERE c.root_execution_id = $1`, root).Scan(
		&chain.ProjectID, &chain.OwnerUserID, &chain.Origin, &chain.State, &brief, &failures, &last)
	if errors.Is(err, pgx.ErrNoRows) {
		return runbrief.ChainBrief{}, false, nil
	}
	if err != nil {
		return runbrief.ChainBrief{}, false, fmt.Errorf("run brief: read the chain: %w", err)
	}
	if len(brief) != 0 {
		chain.Brief = &runbrief.Brief{}
		if err := json.Unmarshal(brief, chain.Brief); err != nil || !chain.Brief.Valid() {
			return runbrief.ChainBrief{}, false, fmt.Errorf("run brief: the stored brief is not valid: %v", err)
		}
	}
	chain.Failures = map[string]int{}
	if len(failures) != 0 {
		if err := json.Unmarshal(failures, &chain.Failures); err != nil {
			return runbrief.ChainBrief{}, false, fmt.Errorf("run brief: decode the counts: %w", err)
		}
	}
	if len(last) != 0 {
		chain.LastCheck = &runbrief.Result{}
		if err := json.Unmarshal(last, chain.LastCheck); err != nil {
			return runbrief.ChainBrief{}, false, fmt.Errorf("run brief: decode the last check: %w", err)
		}
	}
	return chain, true, nil
}

// SaveBrief moves a pending brief to state once and answers the stored
// chain. A brief that is not pending stays as it is.
func (r *RunChainsRepository) SaveBrief(
	ctx context.Context, root, state string, brief *runbrief.Brief,
) (runbrief.ChainBrief, error) {
	var (
		raw    []byte
		digest *string
	)
	switch {
	case state == unattended.BriefReady && brief != nil:
		stored, sum, err := runbrief.Digest(*brief)
		if err != nil {
			return runbrief.ChainBrief{}, err
		}
		raw, digest = stored, &sum
	case state == unattended.BriefFailed || state == unattended.BriefOff:
		brief = nil
	default:
		return runbrief.ChainBrief{}, errors.New("run brief: a brief moves only to ready, failed or off")
	}
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var (
			origin   string
			project  objectids.ProjectID
			response *string
		)
		err := tx.QueryRow(ctx, `
UPDATE elitea_runtime.run_chains AS c
SET brief = $3::jsonb, brief_sha256 = $4, brief_state = $2, updated_at = clock_timestamp()
WHERE c.root_execution_id = $1 AND c.brief_state = 'pending'
RETURNING c.origin, c.project_id,
          (SELECT k.response_message_id FROM elitea_runtime.run_chain_links AS k
           WHERE k.execution_id = c.root_execution_id)`,
			root, state, nullableJSON(raw), digest).Scan(&origin, &project, &response)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("run brief: save: %w", err)
		}
		if origin != unattended.OriginCloud || response == nil {
			return nil
		}
		return markRunBrief(ctx, tx, project, *response, runBriefMeta{State: state, Brief: brief})
	})
	if err != nil {
		return runbrief.ChainBrief{}, err
	}
	chain, found, err := r.ChainBrief(ctx, root)
	if err == nil && !found {
		err = errors.New("run brief: the chain is missing")
	}
	return chain, err
}

// ClaimBrief claims a pending brief for this replica: true when no other
// replica holds a claim younger than runbrief.ClaimLapse. Only the claimant
// asks the model.
func (r *RunChainsRepository) ClaimBrief(ctx context.Context, root string) (bool, error) {
	tag, err := r.pool.Exec(ctx, `
UPDATE elitea_runtime.run_chains
SET brief_claimed_at = clock_timestamp()
WHERE root_execution_id = $1 AND brief_state = 'pending'
  AND (brief_claimed_at IS NULL OR brief_claimed_at < clock_timestamp() - make_interval(secs => $2))`,
		root, runbrief.ClaimLapse.Seconds())
	if err != nil {
		return false, fmt.Errorf("run brief: claim: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// ReleaseBrief drops this replica's claim on a brief that stays pending, so
// a later call can retry at once.
func (r *RunChainsRepository) ReleaseBrief(ctx context.Context, root string) error {
	if _, err := r.pool.Exec(ctx, `
UPDATE elitea_runtime.run_chains SET brief_claimed_at = NULL
WHERE root_execution_id = $1 AND brief_state = 'pending'`, root); err != nil {
		return fmt.Errorf("run brief: release the claim: %w", err)
	}
	return nil
}

// LinkCheck answers whether executionID is a link of root, and its stored
// check.
func (r *RunChainsRepository) LinkCheck(
	ctx context.Context, root, executionID string,
) (*runbrief.Result, bool, error) {
	var raw []byte
	err := r.pool.QueryRow(ctx, `
SELECT done_check FROM elitea_runtime.run_chain_links
WHERE execution_id = $2 AND root_execution_id = $1`, root, executionID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("goal check: read the link: %w", err)
	}
	if len(raw) == 0 {
		return nil, true, nil
	}
	var result runbrief.Result
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, true, fmt.Errorf("goal check: decode the stored check: %w", err)
	}
	return &result, true, nil
}

// RecordCheck writes a link's check and the chain's counts once. A second
// call answers the first check and changes nothing.
func (r *RunChainsRepository) RecordCheck(
	ctx context.Context, root, executionID string, result runbrief.Result, failures map[string]int,
) (runbrief.Result, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return runbrief.Result{}, err
	}
	if failures == nil {
		failures = map[string]int{}
	}
	counts, err := json.Marshal(failures)
	if err != nil {
		return runbrief.Result{}, err
	}
	stored := result
	err = pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		var (
			response *string
			origin   string
			project  objectids.ProjectID
		)
		err := tx.QueryRow(ctx, `
WITH linked AS (
    UPDATE elitea_runtime.run_chain_links
    SET done_check = $3::jsonb
    WHERE execution_id = $2 AND root_execution_id = $1 AND done_check IS NULL
    RETURNING root_execution_id, response_message_id
)
UPDATE elitea_runtime.run_chains AS c
SET goal_check_failures = $4::jsonb, updated_at = clock_timestamp()
FROM linked
WHERE c.root_execution_id = linked.root_execution_id
RETURNING linked.response_message_id, c.origin, c.project_id`,
			root, executionID, string(raw), string(counts)).Scan(&response, &origin, &project)
		if errors.Is(err, pgx.ErrNoRows) {
			var previous []byte
			if err := tx.QueryRow(ctx, `
SELECT done_check FROM elitea_runtime.run_chain_links
WHERE execution_id = $2 AND root_execution_id = $1`, root, executionID).Scan(&previous); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return runbrief.ErrNotLink
				}
				return fmt.Errorf("goal check: read the stored check: %w", err)
			}
			if len(previous) == 0 {
				return runbrief.ErrNotLink
			}
			return json.Unmarshal(previous, &stored)
		}
		if err != nil {
			return fmt.Errorf("goal check: record: %w", err)
		}
		if origin != unattended.OriginCloud || response == nil {
			return nil
		}
		return markMessageMeta(ctx, tx, project, *response, map[string]any{"goal_check": result.Public()})
	})
	return stored, err
}

func nullableJSON(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	return string(raw)
}

// transcriptGroups bounds how many message groups a transcript reads.
const transcriptGroups = 200

// transcriptToolOutputRunes bounds each tool output in a transcript.
const transcriptToolOutputRunes = 1000

// RootRequest is the person's first message of a cloud chain: the text of
// the question that the root's answer replies to.
func (r *RunChainsRepository) RootRequest(ctx context.Context, root string) (string, error) {
	project, response, err := r.rootAnswer(ctx, root)
	if err != nil || response == "" {
		return "", err
	}
	schema, err := tenantSchema(project.String())
	if err != nil {
		return "", err
	}
	var text string
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT COALESCE(string_agg(t.content, E'\n' ORDER BY i.order_index, i.seq), '')
FROM %[1]s.chat_message_group AS answer
JOIN %[1]s.chat_message_group AS question ON question.id = answer.reply_to_id
JOIN %[1]s.chat_message_items AS i ON i.message_group_id = question.id
JOIN %[1]s.chat_messages_text AS t ON t.id = i.id
WHERE answer.id = $1::uuid`, schema), response).Scan(&text)
	if err != nil {
		return "", fmt.Errorf("run brief: read the request: %w", err)
	}
	return text, nil
}

// Transcript is a cloud chain's transcript from the root's question on,
// oldest first: each question's text, and each answer's tool calls (name,
// redacted and bounded arguments, bounded output; see transcriptTools) and
// text. It reads at most transcriptGroups groups, newest first, and stops
// before it passes runbrief.MaxTranscriptBytes; the root question is always
// kept, in a reserved transcriptRootReserve bytes.
func (r *RunChainsRepository) Transcript(ctx context.Context, root string) (string, error) {
	project, response, err := r.rootAnswer(ctx, root)
	if err != nil || response == "" {
		return "", err
	}
	schema, err := tenantSchema(project.String())
	if err != nil {
		return "", err
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
WITH anchor AS (
    SELECT conversation_id, COALESCE(reply_to_id, id) AS first_id
    FROM %[1]s.chat_message_group WHERE id = $1::uuid
)
SELECT g.reply_to_id IS NULL, g.id = anchor.first_id,
       COALESCE((SELECT jsonb_agg(jsonb_build_object(
                            'name', s.tool_name,
                            'args', CASE
                                WHEN s.tool_inputs IS NULL THEN NULL
                                WHEN jsonb_typeof(s.tool_inputs) = 'object' THEN
                                    (SELECT jsonb_object_agg(a.key, CASE
                                                WHEN jsonb_typeof(a.value) = 'string'
                                                    THEN to_jsonb(left(a.value #>> '{}', $4))
                                                WHEN octet_length(a.value::text) <= $4 THEN a.value
                                                ELSE to_jsonb($5::text) END)
                                     FROM (SELECT e.key, e.value FROM jsonb_each(s.tool_inputs) AS e
                                           ORDER BY e.key LIMIT $6) AS a)
                                WHEN octet_length(s.tool_inputs::text) <= $4 THEN s.tool_inputs
                                ELSE to_jsonb($5::text) END,
                            'output', left(COALESCE(s.tool_output, ''), $3)) ORDER BY s.seq)
                 FROM %[1]s.chat_message_trace_step AS s
                 WHERE s.message_group_id = g.id AND s.tool_name IS NOT NULL), '[]'::jsonb),
       COALESCE((SELECT string_agg(t.content, E'\n' ORDER BY i.order_index, i.seq)
                 FROM %[1]s.chat_message_items AS i
                 JOIN %[1]s.chat_messages_text AS t ON t.id = i.id
                 WHERE i.message_group_id = g.id), '')
FROM %[1]s.chat_message_group AS g, anchor
WHERE g.conversation_id = anchor.conversation_id AND g.seq >= (
    SELECT first.seq FROM %[1]s.chat_message_group AS first WHERE first.id = anchor.first_id)
ORDER BY g.seq DESC
LIMIT $2`, schema), response, transcriptGroups, transcriptToolOutputRunes,
		transcriptArgReadRunes, transcriptArgOmitted, transcriptArgKeys)
	if err != nil {
		return "", fmt.Errorf("goal check: read the transcript: %w", err)
	}
	defer rows.Close()
	// The root question is kept whatever the budget: without it the check
	// cannot tell what was asked. Its room is reserved, and the newest
	// groups fill the rest.
	budget := runbrief.MaxTranscriptBytes - transcriptRootReserve
	var (
		parts   []string
		size    int
		sawRoot bool
	)
	for rows.Next() {
		var (
			question, isRoot bool
			steps            []byte
			text             string
		)
		if err := rows.Scan(&question, &isRoot, &steps, &text); err != nil {
			return "", fmt.Errorf("goal check: read the transcript: %w", err)
		}
		part := transcriptPart(question, cutUTF8(transcriptTools(steps), transcriptGroupToolsBytes), text)
		if part == "" {
			continue
		}
		if size+len(part)+2 > budget {
			if len(parts) == 0 {
				parts = append(parts, keepEndUTF8(part, budget))
			}
			break
		}
		parts = append(parts, part)
		size += len(part) + 2
		sawRoot = sawRoot || isRoot
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("goal check: read the transcript: %w", err)
	}
	if !sawRoot {
		request, err := r.RootRequest(ctx, root)
		if err != nil {
			return "", err
		}
		if request = strings.TrimSpace(request); request != "" {
			parts = append(parts, "User:\n"+cutUTF8(request, transcriptRootReserve-16))
		}
	}
	slices.Reverse(parts)
	return strings.Join(parts, "\n\n"), nil
}

func transcriptPart(question bool, tools, text string) string {
	tools, text = strings.TrimSpace(tools), strings.TrimSpace(text)
	if question {
		if text == "" {
			return ""
		}
		return "User:\n" + text
	}
	body := strings.TrimSpace(tools + "\n" + text)
	if body == "" {
		return ""
	}
	return "Agent:\n" + body
}

// rootAnswer is a chain's project and its root's answer message.
func (r *RunChainsRepository) rootAnswer(ctx context.Context, root string) (objectids.ProjectID, string, error) {
	var (
		project  objectids.ProjectID
		response *string
	)
	err := r.pool.QueryRow(ctx, `
SELECT c.project_id, k.response_message_id
FROM elitea_runtime.run_chains AS c
JOIN elitea_runtime.run_chain_links AS k ON k.execution_id = c.root_execution_id
WHERE c.root_execution_id = $1`, root).Scan(&project, &response)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ProjectID{}, "", nil
	}
	if err != nil {
		return objectids.ProjectID{}, "", fmt.Errorf("run brief: read the root: %w", err)
	}
	if response == nil {
		return project, "", nil
	}
	return project, *response, nil
}
