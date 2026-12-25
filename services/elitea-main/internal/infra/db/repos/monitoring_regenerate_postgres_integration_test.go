package repos

import (
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
)

// A regenerate replaces the answer in its message group, so the text kept from
// the answer it replaced is erased at once: the old words of a deleted answer
// are not served from a monitoring result. The score stays, and another turn's
// text is untouched.
func TestARegeneratedAnswerErasesTheTextKeptFromTheOldOne(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentAgentContinuationSchema(t, pool)
	groupID, _ := commitAnsweredTurnForRegeneration(t, pool, "Old answer with code.")
	_ = groupID
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.monitoring_runs (application_id, application_version_id, mode, trigger, status)
VALUES ('00000000-0000-0000-0000-000000000031', '00000000-0000-0000-0000-000000000041', 'history', 'on_demand', 'finished')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.monitoring_turn_results (run_id, conversation_id, conversation_uuid, question_group_uuid,
  response_group_uuid, text_digest, answering_version_id, label, status, score, rationale)
SELECT (SELECT max(id) FROM p_00000000000000000000000000000001.monitoring_runs), (SELECT id FROM p_00000000000000000000000000000001.chat_conversations LIMIT 1), gen_random_uuid(), gen_random_uuid(), r.uuid, decode(repeat('ab', 32), 'hex'), '00000000-0000-0000-0000-000000000041'::uuid, 'User 1', 'ok', r.score, r.text
FROM (VALUES ($1::uuid, 80.0, 'about the old answer'), (gen_random_uuid(), 70.0, 'about another turn')) AS r(uuid, score, text)`, regenCanvasResponse); err != nil {
		t.Fatal(err)
	}
	startRepo, err := NewCurrentAgentStartRepository(pool, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	target, err := startRepo.ResolveCurrentRegeneration(ctx, agentexecutionapp.CurrentRegenerationResolveRequest{
		ProjectID: objectids.ProjectIDFromTestNumber(1), ActorUserID: objectids.UserIDFromTestNumber(11), ResponseMessageID: regenCanvasResponse,
	})
	if err != nil {
		t.Fatal(err)
	}
	resetAndAnswerRegeneration(t, pool, target, "The regenerated answer.")

	var kept, erased int
	var score float64
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE rationale IS NOT NULL), count(*) FILTER (WHERE rationale_erased_at IS NOT NULL),
  max(score) FILTER (WHERE response_group_uuid = $1::uuid) FROM p_00000000000000000000000000000001.monitoring_turn_results`, regenCanvasResponse).Scan(&kept, &erased, &score); err != nil {
		t.Fatal(err)
	}
	if kept != 1 || erased != 1 || score != 80 {
		t.Fatalf("kept %d erased %d score %v: only the replaced answer's text goes, its score stays", kept, erased, score)
	}
}
