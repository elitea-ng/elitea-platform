package output

// The worker's tool, output contract and egress signals (ADR-0058 E3.2
// #2370, E3.3 #2371, E3.4 #2372) against a real PostgreSQL: each type the
// worker raises is stored with the run's agent (application and release)
// as its target and the run's conversation as its correlation, from Main's
// own records and never from the frame. Runs when ELITEA_TEST_DATABASE_URL
// is set; skips otherwise.

import (
	"context"
	"maps"
	"testing"

	"github.com/google/uuid"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
)

// signalRelease is the release of the agent run.
const signalRelease = "00000000-0000-4000-8000-000000000008"

// seedSignalAgentRun adds the agent admission row (the agent signalAgent, release
// 8) and the run head with its conversation to a seedSignalClaim
// execution, and returns the conversation.
func seedSignalAgentRun(t *testing.T, executionID string, exec func(sql string, args ...any) error) string {
	t.Helper()
	conversation := uuid.NewString()
	bundle := "bundle-" + executionID
	for _, stmt := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO elitea_runtime.input_bundle_entries (
    input_bundle_id, entry_id, entry_version, semantic_role, media_type,
    content_digest, content_size, content_reference, classification,
    required_grant_audience, content_bytes
) VALUES ($1, 'request', '1', 'request', 'application/json',
    decode(repeat('cd', 32), 'hex'), 2, 'inline://request', 'internal', 'worker', '{}'::bytea)`, []any{bundle}},
		{`INSERT INTO elitea_runtime.agent_execution_jobs (
    execution_id, generation, capability_id, input_bundle_id, request_entry_id,
    client_stream_id, client_message_id, client_execution_generation, sio_event, application_id, release_id
) VALUES ($1, 1, 'agent.execute.application.v1', $2, 'request', 'stream-'||$1, 'message-'||$1, '1', 'chat_predict', $3, '00000000-0000-4000-8000-000000000008')`,
			[]any{executionID, bundle, signalAgent}},
		{`INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, application_id, conversation_uuid)
VALUES ($1, $3, $4, $2::uuid)`, []any{executionID, conversation, signalProject, signalAgent}},
	} {
		if err := exec(stmt.sql, stmt.args...); err != nil {
			t.Fatalf("seed the agent run: %v", err)
		}
	}
	return conversation
}

// The worker's E3.2-E3.4 payloads, as the worker's builders make them.
func workerToolSignalPayloads() []*runtimev1.SecuritySignalV1 {
	payload := func(signalType, disposition string, labels []string, tool, toolkit string) *runtimev1.SecuritySignalV1 {
		p := testSignalPayload()
		p.SignalType, p.Disposition, p.Labels = signalType, disposition, labels
		p.Host, p.Port, p.ToolName, p.ToolkitType = "", 0, tool, toolkit
		return p
	}
	egress := testSignalPayload()
	egress.Labels = []string{"reason:address-not-public"}
	egress.Host, egress.ToolName, egress.ToolkitType = "metadata.example.com", "", ""
	return []*runtimev1.SecuritySignalV1{
		payload("tool.denied", "blocked", []string{"control:grant"}, "delete_repo", "github"),
		payload("tool.denied", "blocked", []string{"control:envelope"}, "create_issue", "github"),
		payload("tool.denied", "blocked", []string{"control:catalogue"}, "execute_generic_rq", "jira"),
		payload("tool.denied", "blocked", []string{"control:unattended"}, "run_skill_script", "elitea_skills_runtime"),
		payload("tool.untrusted_read_then_act", "approval_required", []string{"category:external_send"}, "send_message", "slack"),
		payload("tool.definition_changed", "blocked", []string{"reason:pin_mismatch"}, "search", "mcp"),
		payload("tool.definition_changed", "blocked", []string{"reason:undeclared_call"}, "gh", ""),
		payload("content.output_contract_violation", "rejected", []string{"contract:json_schema", "scope:agent"}, "", ""),
		egress,
	}
}

// Every worker tool, output contract and egress signal type of an agent run
// is stored, resolved, with the run's agent as its target and the run's
// conversation as its correlation.
func TestWorkerToolSignalsAreStoredWithTheRunsAgentAndConversation(t *testing.T) {
	pool := newSignalPool(t)
	execution := newSignalExecution()
	seedSignalClaim(t, pool, execution, "live")
	conversation := seedSignalAgentRun(t, execution, func(sql string, args ...any) error {
		_, err := pool.Exec(context.Background(), sql, args...)
		return err
	})
	payloads := workerToolSignalPayloads()
	frames := make([]*runtimev1.ExecutionOutputFrameV1, 0, len(payloads))
	for i, p := range payloads {
		frames = append(frames, signalFrameFor(t, execution, uint64(i+1), p))
	}
	acks := publishSignals(t, pool, frames...)
	if len(acks) != len(payloads) {
		t.Fatalf("acks = %v", acks)
	}
	for i, ack := range acks {
		if ack.GetRejection() != nil {
			t.Fatalf("frame %d (%s) refused: %v", i+1, payloads[i].GetSignalType(), ack)
		}
	}
	rows, err := pool.Query(context.Background(), `
SELECT signal_type,
       convert_from(canonical, 'UTF8')::jsonb->'signal'->>'attribution',
       convert_from(canonical, 'UTF8')::jsonb->'signal'->>'disposition',
       coalesce(convert_from(canonical, 'UTF8')::jsonb->'target'->>'id', ''),
       coalesce(convert_from(canonical, 'UTF8')::jsonb->'target'->>'release_id', ''),
       coalesce(convert_from(canonical, 'UTF8')::jsonb->'correlation'->>'conversation_id', '')
  FROM elitea_runtime.security_signals
 WHERE signal_type <> 'chain.epoch_link'
 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	// Equal signals of one type, project, agent and disposition share a
	// dedup key: the first is a ledger row and the rest fold into its
	// coalescing window, so the ledger holds one row per type here. Rows
	// are compared as a set, not in arrival order.
	want := map[string]string{}
	for _, p := range payloads {
		want[p.GetSignalType()] = p.GetDisposition()
	}
	got := map[string]string{}
	for rows.Next() {
		var signalType, attribution, disposition, target, release, conversationID string
		if err := rows.Scan(&signalType, &attribution, &disposition, &target, &release, &conversationID); err != nil {
			t.Fatal(err)
		}
		if _, seen := got[signalType]; seen {
			t.Fatalf("%s stored twice: equal signals must coalesce", signalType)
		}
		got[signalType] = disposition
		if attribution != "resolved" || target != signalAgent.String() || release != signalRelease || conversationID != conversation {
			t.Fatalf("%s: attribution %q target %q release %q conversation %q, want resolved %s %s %s",
				signalType, attribution, target, release, conversationID, signalAgent, signalRelease, conversation)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
}
