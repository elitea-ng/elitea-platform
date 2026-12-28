package repos

// ADR-0058 E2.7 (issue #2366): a refused delegation the worker reports is
// also an access.delegation_refused, derived in the transaction that accepts
// the frame. The frame is the worker's own fixture (the client frame
// contract, testdata/client-frames/rust.json): no new worker frame and no
// proto change. A replayed frame gives one signal; a narrowed notice gives
// none.

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/delegationnotice"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

// workerFrameFixture is the worker's client frame contract.
const workerFrameFixture = "../../../../../../testdata/client-frames/rust.json"

// workerFrame answers the fixture's frame of type, bound to the answer.
func workerFrame(t *testing.T, frameType, streamID, messageID, generation string) json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(workerFrameFixture)
	if err != nil {
		t.Fatal(err)
	}
	var frames map[string]map[string]any
	if err := json.Unmarshal(raw, &frames); err != nil {
		t.Fatal(err)
	}
	frame, ok := frames[frameType]
	if !ok {
		t.Fatalf("the worker fixture has no %s frame", frameType)
	}
	frame["stream_id"], frame["message_id"], frame["execution_generation"] = streamID, messageID, generation
	out, err := json.Marshal(frame)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPostgresDelegationRefusalGivesOneSignal(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentActivitySchemas(t, pool)
	signaltest.ApplyLedger(t, pool)
	ingester := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	t.Cleanup(delegationnotice.InstallRefusalHook(securitysignal.DelegationRefusedSignals(ingester)))

	const (
		conversationID   = "10000000-0000-4000-8000-000000002366"
		responseID       = "20000000-0000-4000-8000-000000002366"
		clientGeneration = "30000000-0000-4000-8000-000000002366"
	)
	admitted := admitPostgresAgentExecution(t, pool, conversationID, responseID, clientGeneration)
	seedCurrentAgentResponseGroup(t, pool, conversationID, responseID, clientGeneration, admitted.ExecutionID)
	store, err := newPostgresSharedStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	project := func(frameType string) {
		t.Helper()
		frame := outputapp.NodeEventFrame{
			Fence:       runtimedomain.Fence{ExecutionID: admitted.ExecutionID, Generation: 1},
			BrowserData: workerFrame(t, frameType, conversationID, responseID, clientGeneration),
		}
		if err := store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
			return projectDelegationNotice(t.Context(), tx, pn(1), frame)
		}); err != nil {
			t.Fatalf("%s: %v", frameType, err)
		}
	}

	project(delegationnotice.EventRefused)
	project(delegationnotice.EventNarrowed)
	// The frame replayed: the same notice id and execution give the same
	// signal id, stored once.
	project(delegationnotice.EventRefused)

	signals := signaltest.SignalsOf(t, pool, securitysignal.TypeDelegationRefused)
	if len(signals) != 1 {
		t.Fatalf("signals %+v: want exactly one (the refusal, once; the narrowing gives none)", signals)
	}
	s := signals[0]
	if reason, _ := s.Label(securitysignal.LabelReason); reason != "no_grant" {
		t.Fatalf("reason label %q", reason)
	}
	if edge, _ := s.Label(securitysignal.LabelEdge); edge != "agent_tool" {
		t.Fatalf("edge label %q", edge)
	}
	if s.ProjectID != pn(1) || s.Actor.Type != "agent" || s.Actor.ID != na(2).String() {
		t.Fatalf("partition %s actor %+v", s.ProjectID, s.Actor)
	}
	// The notice itself is still stored on the answer.
	var notices int
	if err := pool.QueryRow(t.Context(), tq(`
SELECT jsonb_array_length(COALESCE(meta -> 'delegation_notices_v1', '[]'::jsonb))
FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1`), currentResponseGroupID(t, pool, responseID)).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("stored notices %d, want 1 (the narrowing replaces the refusal of the same call)", notices)
	}
}

// A hook that panics, or whose statement fails, never fails the frame: the
// notice is stored and the frame's transaction commits.
func TestPostgresDelegationRefusalHookNeverFailsTheFrame(t *testing.T) {
	for name, hook := range map[string]delegationnotice.RefusalHook{
		"panics": func(context.Context, pgx.Tx, delegationnotice.Refusal) error { panic("hook bug") },
		"statement fails": func(ctx context.Context, tx pgx.Tx, _ delegationnotice.Refusal) error {
			_, err := tx.Exec(ctx, `SELECT 1/0`)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newMigratedPostgresIntegrationPool(t)
			seedCurrentActivitySchemas(t, pool)
			t.Cleanup(delegationnotice.InstallRefusalHook(hook))
			const (
				conversationID   = "10000000-0000-4000-8000-000000012366"
				responseID       = "20000000-0000-4000-8000-000000012366"
				clientGeneration = "30000000-0000-4000-8000-000000012366"
			)
			admitted := admitPostgresAgentExecution(t, pool, conversationID, responseID, clientGeneration)
			seedCurrentAgentResponseGroup(t, pool, conversationID, responseID, clientGeneration, admitted.ExecutionID)
			store, err := newPostgresSharedStore(pool)
			if err != nil {
				t.Fatal(err)
			}
			frame := outputapp.NodeEventFrame{
				Fence:       runtimedomain.Fence{ExecutionID: admitted.ExecutionID, Generation: 1},
				BrowserData: workerFrame(t, delegationnotice.EventRefused, conversationID, responseID, clientGeneration),
			}
			if err := store.WithinTx(t.Context(), pgx.TxOptions{}, func(tx sqlExecutor) error {
				if err := projectDelegationNotice(t.Context(), tx, pn(1), frame); err != nil {
					return err
				}
				_, err := tx.Exec(t.Context(), `SELECT 1`) // the transaction is still usable
				return err
			}); err != nil {
				t.Fatalf("the frame failed: %v", err)
			}
			var notices int
			if err := pool.QueryRow(t.Context(), tq(`
SELECT jsonb_array_length(COALESCE(meta -> 'delegation_notices_v1', '[]'::jsonb))
FROM p_00000000000000000000000000000001.chat_message_group WHERE id = $1`), currentResponseGroupID(t, pool, responseID)).Scan(&notices); err != nil {
				t.Fatal(err)
			}
			if notices != 1 {
				t.Fatalf("stored notices %d, want 1", notices)
			}
		})
	}
}
