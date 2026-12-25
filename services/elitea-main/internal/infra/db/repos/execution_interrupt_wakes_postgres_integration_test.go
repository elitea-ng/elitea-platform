package repos

// Wake admission, the parked terminal projection, new-turn supersede and the
// after-commit signals of the per-interrupt decision ledger against a real
// PostgreSQL (fanout-interrupt-decisions v1.1 §5, §8, §8.1, §9). Requires
// ELITEA_TEST_DATABASE_URL; every test skips without it.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	outputapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/output"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/executioninterrupt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// wakeHarness adds the real agent admission path to the ledger harness.
type wakeHarness struct {
	*interruptHarness
	jobs         *AgentExecutionJobsRepository
	admissions   *agentexecutionapp.AdmissionService
	admitter     *agentexecutionapp.FanoutWakeAdmitter
	logs         *lockedBuffer
	conversation string
	generations  map[string]string
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func randomExecutionID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func newWakeHarness(t *testing.T) *wakeHarness {
	t.Helper()
	return newWakeHarnessIn(t, postgresIntegrationTenantID)
}

// newWakeHarnessIn is newWakeHarness in another project (auditedProject for the
// tests whose code appends to the security audit chain).
func newWakeHarnessIn(t *testing.T, project objectids.ProjectID) *wakeHarness {
	t.Helper()
	h := newInterruptHarnessIn(t, project)
	policy := testAgentDispatchPolicy()
	policy.MaxOutstanding = 256
	jobs, err := NewAgentExecutionJobsRepository(h.pool, policy, project)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := agentexecutionapp.NewInputBundleFactory(agentexecutionapp.InputProfile{
		Classification: "tenant-confidential", RequiredGrantAudience: "elitea.runtime.input.read.v1",
	}, randomExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	admissions, err := agentexecutionapp.NewAdmissionService(jobs, factory, nil, randomExecutionID)
	if err != nil {
		t.Fatal(err)
	}
	logs := &lockedBuffer{}
	admitter, err := agentexecutionapp.NewFanoutWakeAdmitter(h.repo, admissions,
		slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	if err != nil {
		t.Fatal(err)
	}
	w := &wakeHarness{interruptHarness: h, jobs: jobs, admissions: admissions, admitter: admitter, logs: logs, generations: map[string]string{}}
	w.conversation = h.conversationID.String()
	return w
}

// parkable gives a harness response what a real parked execution has: its
// exact frozen request entry, a binding to the conversation, and a paused
// response row carrying fanout_parked_v1.
func (w *wakeHarness) parkable(responseID string) {
	w.t.Helper()
	// A parked execution ran under a claim: the closer of record when its
	// wake fails.
	w.bindLiveClaim(responseID)
	w.parkClaimed(responseID)
}

// parkClaimed is parkable for a response whose execution has its claim.
func (w *wakeHarness) parkClaimed(responseID string) {
	w.t.Helper()
	executionID := w.executions[responseID]
	var generation string
	if err := w.pool.QueryRow(w.t.Context(), `SELECT gen_random_uuid()::text`).Scan(&generation); err != nil {
		w.t.Fatal(err)
	}
	w.generations[responseID] = generation
	input := agentCapacityInput(generation)
	// A static resume marker the wake must drop, and a member it must keep.
	input.Meta = []byte(`{"keep":true,"pipeline_static_resume_v1":{"revision":1}}`)
	encoded, err := proto.MarshalOptions{Deterministic: true}.Marshal(input)
	if err != nil {
		w.t.Fatal(err)
	}
	digest := sha256.Sum256(encoded)
	w.exec(`UPDATE elitea_runtime.input_bundle_entries
SET content_bytes = $2, content_digest = $3, content_size = $4, semantic_role = 'agent.execution_request'
WHERE input_bundle_id = $1`, "bundle-"+executionID, encoded, digest[:], len(encoded))
	w.exec(`UPDATE elitea_runtime.agent_execution_jobs SET client_stream_id = $2, client_execution_generation = $3
WHERE execution_id = $1`, executionID, w.conversation, generation)
	w.exec(`UPDATE p_00000000000000000000000000000001.chat_message_group SET is_streaming = FALSE, task_id = $2::text,
meta = jsonb_build_object('thread_id', 'thread-' || $2::text, 'execution_generation', $3::text,
    'fanout_parked_v1', '{"decision_revision_seen":0,"pending":[],"schema":"elitea.pipeline.fanout-parked.v1"}'::jsonb)
WHERE id = $1::uuid`, responseID, executionID, generation)
}

func (w *wakeHarness) jobsFor(responseID string, revision int64) int {
	return w.count(`SELECT count(*) FROM elitea_runtime.execution_jobs WHERE idempotency_key = $1`,
		agentexecutionapp.FanoutWakeIdempotencyKey(responseID, revision))
}

func (w *wakeHarness) sweep() int {
	w.t.Helper()
	created, err := w.admitter.Sweep(w.t.Context())
	if err != nil {
		w.t.Fatalf("sweep: %v", err)
	}
	return created
}

// queueWake parks the response and decides one card, so the decision queues
// revision 1's wake.
func (w *wakeHarness) queueWake(responseID string) string {
	w.t.Helper()
	w.parkable(responseID)
	key := w.raise(responseID, "fanout-interrupt-card-v1.json")
	if s, err := w.park(responseID, 0); err != nil || s.WakeQueued {
		w.t.Fatalf("park: %+v %v", s, err)
	}
	if _, err := w.decide(interruptOwner, responseID, key, "wake-"+key[:8], "approve", ""); err != nil {
		w.t.Fatal(err)
	}
	if got := w.wakes(responseID); len(got) != 1 || !strings.HasPrefix(got[0], "QUEUED:1:") {
		w.t.Fatalf("wake not queued: %v", got)
	}
	return key
}

// TestDecideVersusParkAdmitsExactlyOneWakeJob extends the decide-vs-park race
// through admission: in both lock orders exactly one wake row is queued, and
// two admitters sweeping concurrently turn it into exactly one fanout_wake
// job; further sweeps admit nothing.
func TestDecideVersusParkAdmitsExactlyOneWakeJob(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	const rounds = 10
	for i := range rounds {
		response := w.newResponse()
		w.parkable(response)
		// shared/0227: the wake answers as the parked run's participant.
		w.exec(`UPDATE elitea_runtime.agent_execution_jobs SET participant_id = '00000000-0000-0000-0000-000000000026', addressed_to = '{00000000-0000-0000-0000-000000000027}'
WHERE execution_id = $1`, w.executions[response])
		key := w.raise(response, "fanout-interrupt-card-v1.json")
		holder, err := w.pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
		if _, err := holder.Exec(t.Context(), `SELECT 1 FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1::uuid FOR UPDATE`, response); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var parkErr, decideErr error
		park := func() { _, parkErr = w.park(response, 0) }
		decide := func() {
			_, decideErr = w.decide(interruptOwner, response, key, fmt.Sprintf("race-%d", i), "approve", "")
		}
		first, second := park, decide
		if i%2 == 1 {
			first, second = decide, park
		}
		wg.Go(first)
		w.waitForLockWaiters(1)
		wg.Go(second)
		w.waitForLockWaiters(2)
		if err := holder.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		wg.Wait()
		if parkErr != nil || decideErr != nil {
			t.Fatalf("round %d: park=%v decide=%v", i, parkErr, decideErr)
		}
		var created [2]int
		var sweepErr [2]error
		start := make(chan struct{})
		var sweepers sync.WaitGroup
		for s := range 2 {
			sweepers.Go(func() {
				<-start
				created[s], sweepErr[s] = w.admitter.Sweep(t.Context())
			})
		}
		close(start)
		sweepers.Wait()
		if sweepErr[0] != nil || sweepErr[1] != nil || created[0]+created[1] != 1 {
			t.Fatalf("round %d: sweeps created %v (%v)", i, created, sweepErr)
		}
		if n := w.jobsFor(response, 1); n != 1 {
			t.Fatalf("round %d: %d wake jobs", i, n)
		}
		if n := w.count(`SELECT count(*) FROM elitea_runtime.agent_execution_jobs AS binding
JOIN elitea_runtime.execution_jobs AS job USING (execution_id, generation)
WHERE job.idempotency_key = $1 AND binding.participant_id = '00000000-0000-0000-0000-000000000026' AND binding.addressed_to = '{00000000-0000-0000-0000-000000000027}'`,
			agentexecutionapp.FanoutWakeIdempotencyKey(response, 1)); n != 1 {
			t.Fatalf("round %d: the wake job did not inherit the participant", i)
		}
		if got := w.wakes(response); len(got) != 1 || !strings.HasPrefix(got[0], "ADMITTED:1:") {
			t.Fatalf("round %d: wakes = %v", i, got)
		}
		if again := w.sweep(); again != 0 {
			t.Fatalf("round %d: a later sweep admitted %d more", i, again)
		}
	}
}

// TestASecondDecisionWaitsForTheRunningWake (FU-273, E1): wakes of one
// parked response are serialized. While a wake runs (or was lost and is being
// reclaimed under its own execution), a decision on another card only queues;
// its wake is admitted once the running wake parks again. So a decided but
// unACKed card can only be applied by the reclaim of the wake that took it.
func TestASecondDecisionWaitsForTheRunningWake(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	response := w.newResponse()
	w.parkable(response)
	first := w.raise(response, "fanout-interrupt-card-v1.json")
	second := w.raise(response, "fanout-interrupt-card-v1.json")
	if s, err := w.park(response, 0); err != nil || s.WakeQueued {
		t.Fatalf("park: %+v %v", s, err)
	}
	if _, err := w.decide(interruptOwner, response, first, "first-"+first[:8], "approve", ""); err != nil {
		t.Fatal(err)
	}
	if admitted := w.sweep(); admitted != 1 {
		t.Fatalf("the first wake: %d admitted", admitted)
	}
	var running string
	if err := w.pool.QueryRow(t.Context(), `SELECT wake_execution_id FROM elitea_runtime.execution_interrupt_wakes
WHERE root_response_id = $1::uuid AND decision_revision = 1`, response).Scan(&running); err != nil {
		t.Fatal(err)
	}
	// A decision on the other card while the first wake runs: recorded, but
	// no wake is even queued (the response is not parked).
	if _, err := w.decide(interruptOwner, response, second, "second-"+second[:8], "approve", ""); err != nil {
		t.Fatal(err)
	}
	if admitted := w.sweep(); admitted != 0 {
		t.Fatalf("a second wake was admitted beside the running one: %d", admitted)
	}
	if got := w.wakes(response); len(got) != 1 || !strings.HasPrefix(got[0], "ADMITTED:1:") {
		t.Fatalf("wakes = %v", got)
	}
	// Only the running wake's own park, having seen revision 1, queues the
	// next wake for the later decision.
	w.executions[response] = running
	if s, err := w.park(response, 1); err != nil || !s.WakeQueued {
		t.Fatalf("the running wake parks: %+v %v", s, err)
	}
	if got := w.wakes(response); len(got) != 2 || !strings.HasPrefix(got[1], "QUEUED:2:") {
		t.Fatalf("wakes after the park = %v", got)
	}
}

// TestLostAdmitIsSweptExactlyOnce: the after-commit kick never ran (a crash
// between commit and admit). The periodic sweep admits the queued wake once,
// as an ordinary continuation job carrying only the wake marker.
func TestLostAdmitIsSweptExactlyOnce(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	response := w.newResponse()
	w.queueWake(response)
	if created := w.sweep(); created != 1 {
		t.Fatalf("sweep created %d", created)
	}
	if created := w.sweep(); created != 0 {
		t.Fatalf("second sweep created %d", created)
	}
	var wakeExecution, entry string
	if err := w.pool.QueryRow(t.Context(), `SELECT wake_execution_id FROM elitea_runtime.execution_interrupt_wakes
WHERE root_response_id = $1::uuid AND state = 'ADMITTED'`, response).Scan(&wakeExecution); err != nil {
		t.Fatal(err)
	}
	var sio, stream, generation, message string
	var content []byte
	if err := w.pool.QueryRow(t.Context(), `
SELECT binding.sio_event, binding.client_stream_id, binding.client_execution_generation, binding.client_message_id,
       entry.content_bytes, entry.entry_id
FROM elitea_runtime.agent_execution_jobs binding
JOIN elitea_runtime.input_bundle_entries entry
  ON entry.input_bundle_id = binding.input_bundle_id AND entry.entry_id = binding.request_entry_id
WHERE binding.execution_id = $1`, wakeExecution).Scan(&sio, &stream, &generation, &message, &content, &entry); err != nil {
		t.Fatal(err)
	}
	if sio != "chat_continue_predict" || stream != w.conversation || generation != w.generations[response] || message != response {
		t.Fatalf("wake binding = %s %s %s %s", sio, stream, generation, message)
	}
	var input runtimev1.AgentExecutionInputV1
	if err := proto.Unmarshal(content, &input); err != nil {
		t.Fatal(err)
	}
	wantMeta := `{"fanout_wake_v1":{"decision_revision":1,"parked_execution_id":"` + w.executions[response] +
		`","parked_generation":1,"response_message_id":"` + response +
		`","schema":"elitea.pipeline.fanout-wake.v1"},"keep":true}`
	if string(input.GetMeta()) != wantMeta || input.GetHitlResume() || input.GetShouldContinue() ||
		string(input.GetUserInput()) != `""` || string(input.GetHitlDecisions()) != `[]` || input.HitlAction != nil ||
		input.GetThreadId() != "thread-"+w.executions[response] || input.GetExecutionGeneration() != w.generations[response] {
		t.Fatalf("wake input: meta=%s resume=%v continue=%v user=%s decisions=%s thread=%s",
			input.GetMeta(), input.GetHitlResume(), input.GetShouldContinue(), input.GetUserInput(), input.GetHitlDecisions(), input.GetThreadId())
	}
	var streaming bool
	var task string
	var parked bool
	if err := w.pool.QueryRow(t.Context(), w.sql(`SELECT is_streaming, task_id, meta ? 'fanout_parked_v1' FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1::uuid`),
		response).Scan(&streaming, &task, &parked); err != nil {
		t.Fatal(err)
	}
	if !streaming || task != wakeExecution || parked {
		t.Fatalf("response after wake admission: streaming=%v task=%s parked=%v", streaming, task, parked)
	}
	// The wake job is granted only to an opted-in Worker (claims.go).
	err := w.repo.shared.WithinTx(t.Context(), interruptWriteTx, func(tx sqlExecutor) error {
		wake, err := isFanoutWakeExecution(t.Context(), tx, wakeExecution)
		if err != nil || !wake {
			return fmt.Errorf("wake job not recognized: %v %v", wake, err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestTwoSweepersAndDuplicateSubmitsAdmitOnce: two admitters sweeping a batch
// concurrently admit each wake once, and two admissions of one claimed wake
// racing past the claim collapse onto one job (the row lock, the QUEUED check
// and the idempotency key in the admission transaction).
func TestTwoSweepersAndDuplicateSubmitsAdmitOnce(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	responses := make([]string, 6)
	for i := range responses {
		responses[i] = w.newResponse()
		w.queueWake(responses[i])
	}
	var total atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			<-start
			created, err := w.admitter.Sweep(t.Context())
			if err != nil {
				t.Error(err)
			}
			total.Add(int64(created))
		})
	}
	close(start)
	wg.Wait()
	if total.Load() != int64(len(responses)) {
		t.Fatalf("two sweepers created %d jobs for %d wakes", total.Load(), len(responses))
	}
	for _, response := range responses {
		if n := w.jobsFor(response, 1); n != 1 {
			t.Fatalf("%d jobs for one wake", n)
		}
	}

	// Duplicate admissions of one claimed target.
	response := w.newResponse()
	w.queueWake(response)
	targets, err := w.repo.ClaimFanoutWakes(t.Context(), agentexecutionapp.FanoutWakeSweepBatch, time.Hour, agentexecutionapp.FanoutWakeMaxAttempts)
	if err != nil || len(targets) != 1 {
		t.Fatalf("claim: %d %v", len(targets), err)
	}
	submit := func() (executionapp.AdmissionOutcome, error) {
		target := targets[0]
		input, err := agentexecutionapp.FanoutWakeInput(target)
		if err != nil {
			return executionapp.AdmissionOutcome{}, err
		}
		return w.admissions.Submit(t.Context(), agentexecutionapp.SubmitRequest{
			Identity: executionapp.AdmissionIdentity{TenantID: target.TenantID, ResourceProjectID: target.ResourceProjectID,
				ProjectionProjectID: target.ProjectionProjectID, ActorID: target.ActorID},
			IdempotencyKey: agentexecutionapp.FanoutWakeIdempotencyKey(response, 1), CapabilityID: target.CapabilityID,
			ClientStreamID: target.Turn.ConversationUUID, ClientMessageID: response, SIOEvent: "chat_continue_predict",
			Input: input, CurrentFanoutWakeTurn: target.Turn.Clone(),
		})
	}
	var outcomes [2]executionapp.AdmissionOutcome
	var errs [2]error
	gate := make(chan struct{})
	for i := range 2 {
		wg.Go(func() {
			<-gate
			outcomes[i], errs[i] = submit()
		})
	}
	close(gate)
	wg.Wait()
	created := 0
	for i := range 2 {
		switch {
		case errs[i] == nil && outcomes[i].Created:
			created++
		case errs[i] == nil, errors.Is(errs[i], agentexecutionapp.ErrFanoutWakeNotQueued):
		default:
			t.Fatalf("duplicate submit %d: %v", i, errs[i])
		}
	}
	if created != 1 || w.jobsFor(response, 1) != 1 {
		t.Fatalf("duplicate submits created %d, jobs %d", created, w.jobsFor(response, 1))
	}
}

// TestWakeActorWhoLostAccessIsCancelled: an actor who lost the project role
// gets no continuation. The claim ends the wake FAILED actor_not_allowed;
// a revocation that lands after the claim is caught again inside the
// admission transaction.
func TestWakeActorWhoLostAccessIsCancelled(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	response := w.newResponse()
	w.queueWake(response)
	w.exec(`DELETE FROM public.auth_core__project_user_role WHERE project_id = '00000000-0000-4000-8000-000000000001' AND user_id = '00000000-0000-0000-0000-000000000008'`)
	if created := w.sweep(); created != 0 {
		t.Fatalf("a wake for a revoked actor created %d jobs", created)
	}
	if got := w.wakes(response); len(got) != 1 || !strings.HasPrefix(got[0], "FAILED:1:") {
		t.Fatalf("wakes = %v", got)
	}
	if code := w.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes WHERE root_response_id = $1::uuid AND failure_code = 'actor_not_allowed'`, response); code != 1 {
		t.Fatal("the refusal reason is not recorded")
	}
	if n := w.jobsFor(response, 1); n != 0 {
		t.Fatalf("%d jobs", n)
	}

	// Revoked between the claim and the admission transaction.
	w.exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000008', '00000000-0000-0000-0000-000000009101')`, w.project)
	late := w.newResponse()
	w.queueWake(late)
	targets, err := w.repo.ClaimFanoutWakes(t.Context(), agentexecutionapp.FanoutWakeSweepBatch, time.Hour, agentexecutionapp.FanoutWakeMaxAttempts)
	if err != nil || len(targets) != 1 {
		t.Fatalf("claim: %d %v", len(targets), err)
	}
	w.exec(`DELETE FROM public.auth_core__project_user_role WHERE project_id = '00000000-0000-4000-8000-000000000001' AND user_id = '00000000-0000-0000-0000-000000000008'`)
	input, err := agentexecutionapp.FanoutWakeInput(targets[0])
	if err != nil {
		t.Fatal(err)
	}
	target := targets[0]
	_, err = w.admissions.Submit(t.Context(), agentexecutionapp.SubmitRequest{
		Identity: executionapp.AdmissionIdentity{TenantID: target.TenantID, ResourceProjectID: target.ResourceProjectID,
			ProjectionProjectID: target.ProjectionProjectID, ActorID: target.ActorID},
		IdempotencyKey: agentexecutionapp.FanoutWakeIdempotencyKey(late, 1), CapabilityID: target.CapabilityID,
		ClientStreamID: target.Turn.ConversationUUID, ClientMessageID: late, SIOEvent: "chat_continue_predict",
		Input: input, CurrentFanoutWakeTurn: target.Turn.Clone(),
	})
	if !errors.Is(err, agentexecutionapp.ErrFanoutWakeActorNotAllowed) || w.jobsFor(late, 1) != 0 {
		t.Fatalf("admission for a revoked actor: %v, jobs %d", err, w.jobsFor(late, 1))
	}
	if got := w.wakes(late); len(got) != 1 || !strings.HasPrefix(got[0], "QUEUED:1:") {
		t.Fatalf("a refused admission changed the wake: %v", got)
	}
}

// parkedTerminal projects a parked terminal frame through the terminal
// transaction, exactly as ProjectAgentExecution does after the frame is
// accepted.
func (w *wakeHarness) parkedTerminal(responseID string, payload []byte) (*currentAgentFanoutParked, error) {
	executionID := w.executions[responseID]
	parsed, err := domain.ParseParked(payload)
	if err != nil {
		return nil, err
	}
	parked := &currentAgentFanoutParked{ThreadID: "thread-" + executionID, Parked: parsed}
	expected := outputapp.ExpectedAgentExecution{ExecutionID: executionID, Generation: 1, ProjectionProjectID: w.project.String(),
		ClientStreamID: w.conversation, ClientMessageID: responseID, ClientExecutionGeneration: w.generations[responseID]}
	err = w.repo.projects.WithinProjectTx(w.t.Context(), w.project, interruptWriteTx, func(tx sqlExecutor) error {
		return persistCurrentAgentTerminal(w.t.Context(), tx, expected, currentAgentTerminal{FanoutParked: parked})
	})
	return parked, err
}

// running makes a parkable response look like it is still streaming, before
// its terminal frame.
func (w *wakeHarness) running(responseID string) {
	w.parkable(responseID)
	w.exec(`UPDATE p_00000000000040008000000000000001.chat_message_group SET is_streaming = TRUE, meta = meta - 'fanout_parked_v1' WHERE id = $1::uuid`, responseID)
}

func parkedPayload(seen int64, cards ...[2]string) []byte {
	entries := make([]string, 0, len(cards))
	for _, card := range cards {
		entries = append(entries, `{"interrupt_id":"`+card[1]+`","interrupt_key":"`+card[0]+`"}`)
	}
	return []byte(fmt.Sprintf(`{"decision_revision_seen":%d,"pending":[%s],"schema":"elitea.pipeline.fanout-parked.v1"}`,
		seen, strings.Join(entries, ",")))
}

func (w *wakeHarness) interruptID(responseID, key string) string {
	var id string
	if err := w.pool.QueryRow(w.t.Context(), `SELECT interrupt_id FROM elitea_runtime.execution_interrupts
WHERE root_response_id = $1::uuid AND interrupt_key = $2`, responseID, key).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// TestParkedTerminalSettlesInTheTerminalTransaction: the terminal projection
// stores the parked payload and settles the park in one transaction. A
// decision that landed before the park (revision > seen) queues the wake
// immediately and it is admitted; a payload naming a card that is not the
// response's, or a revision the ledger never reached, refuses the frame and
// writes nothing.
func TestParkedTerminalSettlesInTheTerminalTransaction(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	response := w.newResponse()
	w.running(response)
	a := w.raise(response, "fanout-interrupt-card-v1.json")
	b := w.raise(response, "fanout-interrupt-card-v1.map-ask-user.json")
	if _, err := w.decide(interruptOwner, response, a, "before-park", "approve", ""); err != nil {
		t.Fatal(err)
	}
	payload := parkedPayload(0, [2]string{b, w.interruptID(response, b)})
	parked, err := w.parkedTerminal(response, payload)
	if err != nil || !parked.Settlement.WakeQueued || parked.Settlement.DecisionRevision != 1 {
		t.Fatalf("park after a decision: %+v %v", parked, err)
	}
	var stored []byte
	var streaming bool
	if err := w.pool.QueryRow(t.Context(), w.sql(`SELECT convert_to((meta -> 'fanout_parked_v1')::text, 'UTF8'), is_streaming
FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1::uuid`), response).Scan(&stored, &streaming); err != nil {
		t.Fatal(err)
	}
	var storedValue, payloadValue any
	_ = json.Unmarshal(stored, &storedValue)
	_ = json.Unmarshal(payload, &payloadValue)
	if streaming || fmt.Sprint(storedValue) != fmt.Sprint(payloadValue) {
		t.Fatalf("parked response row: streaming=%v payload=%s", streaming, stored)
	}
	if created := w.sweep(); created != 1 || w.jobsFor(response, 1) != 1 {
		t.Fatalf("the settled wake created %d jobs", created)
	}

	// Refusals: a foreign card, and a revision ahead of the ledger.
	refused := w.newResponse()
	w.running(refused)
	own := w.raise(refused, "fanout-interrupt-card-v1.json")
	// A card of this response that is already closed cannot be answered: a
	// park listing it would leave nothing answerable (REVIEW-1470 #12).
	closed := w.raise(refused, "fanout-interrupt-card-v1.map-ask-user.json")
	w.exec(`UPDATE elitea_runtime.execution_interrupts SET state = 'SUPERSEDED', revision = revision + 1,
closed_at = clock_timestamp() WHERE root_response_id = $1::uuid AND interrupt_key = $2`, refused, closed)
	for name, body := range map[string][]byte{
		"closed card":    parkedPayload(0, [2]string{closed, w.interruptID(refused, closed)}),
		"foreign card":   parkedPayload(0, [2]string{b, w.interruptID(response, b)}),
		"unknown id":     parkedPayload(0, [2]string{own, "hitl:not-this-card"}),
		"seen too far":   parkedPayload(9, [2]string{own, w.interruptID(refused, own)}),
		"key is foreign": parkedPayload(0, [2]string{strings.Repeat("ab", 32), "hitl:1"}),
	} {
		if _, err := w.parkedTerminal(refused, body); !errors.Is(err, domain.ErrInvalidParked) ||
			!errors.Is(err, outputapp.ErrAgentExecutionResultMismatch) {
			t.Fatalf("%s: %v", name, err)
		}
		if n := w.count(`SELECT count(*) FROM p_00000000000040008000000000000001.chat_message_group WHERE id = $1::uuid AND is_streaming AND NOT meta ? 'fanout_parked_v1'`, refused); n != 1 {
			t.Fatalf("%s: a refused park changed the response", name)
		}
		if n := w.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_responses WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, refused); n != 0 {
			t.Fatalf("%s: a refused park was recorded", name)
		}
	}
	// A clean park with nothing decided records the park, queues nothing.
	if parked, err := w.parkedTerminal(refused, parkedPayload(0, [2]string{own, w.interruptID(refused, own)})); err != nil || parked.Settlement.WakeQueued {
		t.Fatalf("clean park: %+v %v", parked, err)
	}
	if n := w.count(`SELECT count(*) FROM elitea_runtime.execution_interrupt_responses WHERE root_response_id = $1::uuid AND parked_execution_id IS NOT NULL`, refused); n != 1 {
		t.Fatal("the clean park was not recorded")
	}
}

// TestNewTurnSupersedesEarlierOpenCards: the new turn's admission step closes
// every open card of the conversation's earlier responses (SUPERSEDED), fails
// their queued wake (response_superseded), emits agent_hitl_resolved for each
// card and owes one live replay wake per response; cards of the new response
// and of other conversations are untouched.
func TestNewTurnSupersedesEarlierOpenCards(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	parkedEarlier := w.newResponse()
	w.queueWake(parkedEarlier)
	pendingEarlier := w.newResponse()
	pendingKey := w.raise(pendingEarlier, "fanout-interrupt-card-v1.map-ask-user.json")
	newTurn := w.newResponse()
	ownKey := w.raise(newTurn, "fanout-interrupt-card-v1.json")
	otherConversation := w.seedConversation()
	saved := w.conversationID
	w.conversationID = otherConversation
	foreign := w.newResponse()
	foreignKey := w.raise(foreign, "fanout-interrupt-card-v1.json")
	w.conversationID = saved

	var notices []resolvedNotice
	err := w.repo.projects.WithinProjectTx(t.Context(), w.project, interruptWriteTx, func(tx sqlExecutor) error {
		var err error
		notices, err = supersedeEarlierTurnInterrupts(t.Context(), tx, w.project, w.conversation, newTurn, interruptAsker)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 2 || !notices[0].valid() || !notices[1].valid() {
		t.Fatalf("notices = %+v", notices)
	}
	if got := w.row(pendingEarlier, pendingKey).state; got != string(domain.StateSuperseded) {
		t.Fatalf("earlier pending card = %s", got)
	}
	if n := w.count(`SELECT count(*) FROM elitea_runtime.execution_interrupts WHERE root_response_id = $1::uuid AND state = 'SUPERSEDED'`, parkedEarlier); n != 1 {
		t.Fatal("the earlier decided card was not superseded")
	}
	if got := w.wakes(parkedEarlier); len(got) != 1 || !strings.HasPrefix(got[0], "FAILED:1:") {
		t.Fatalf("earlier wake = %v", got)
	}
	if created := w.sweep(); created != 0 {
		t.Fatalf("a superseded wake created %d jobs", created)
	}
	if w.row(newTurn, ownKey).state != string(domain.StatePending) || w.row(foreign, foreignKey).state != string(domain.StatePending) {
		t.Fatal("the new response's or another conversation's card was closed")
	}
	if frames := w.resolvedFrames(pendingEarlier); len(frames) != 1 {
		t.Fatalf("resolved frames for the earlier pending card = %d", len(frames))
	}
}

// recordingSignals checks, at the moment each signal fires, that what it
// announces is already committed: it reads through a separate connection.
type recordingSignals struct {
	t        *testing.T
	h        *interruptHarness
	mu       sync.Mutex
	notified []string
	kicks    int
}

func (s *recordingSignals) Notify(projectID, executionID string, cursor uint64) {
	var visible int
	if err := s.h.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.execution_replay_events
WHERE cursor = $1 AND execution_id = $2 AND event_type = $3`, int64(cursor), executionID, replayEventNodeEvent).Scan(&visible); err != nil {
		s.t.Error(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.notified = append(s.notified, fmt.Sprintf("%s/%s/%d/visible=%d", projectID, executionID, cursor, visible))
}

func (s *recordingSignals) Kick() {
	s.mu.Lock()
	s.kicks++
	s.mu.Unlock()
}

// TestResolvedFrameLiveNotifyAfterCommitOnly: a decision wakes live replay
// streams once, after commit (the frame is visible to another connection when
// the signal fires); a replayed decision and a refused one send nothing. A
// decision on a parked response kicks wake admission once, after commit.
func TestResolvedFrameLiveNotifyAfterCommitOnly(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	signals := &recordingSignals{t: t, h: w.interruptHarness}
	w.repo.SetSignals(&ExecutionInterruptSignals{Replay: signals, Wakes: signals})
	response := w.newResponse()
	key := w.raise(response, "fanout-interrupt-card-v1.json")
	if _, err := w.decide(interruptOwner, response, key, "notify", "approve", ""); err != nil {
		t.Fatal(err)
	}
	var cursor int64
	if err := w.pool.QueryRow(t.Context(), `SELECT cursor FROM elitea_runtime.execution_replay_events WHERE event_id LIKE $1`,
		interruptResolvedEventIDPrefix+response+":%").Scan(&cursor); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("%s/%s/%d/visible=1", w.project, w.executions[response], cursor)
	if len(signals.notified) != 1 || signals.notified[0] != want || signals.kicks != 0 {
		t.Fatalf("notified=%v kicks=%d, want [%s] 0", signals.notified, signals.kicks, want)
	}
	// Replay of the same decision: no new frame, no signal.
	if result, err := w.decide(interruptOwner, response, key, "notify", "approve", ""); err != nil || !result.Replay {
		t.Fatalf("replay: %+v %v", result, err)
	}
	// A refused decision (another request on a decided card): nothing.
	if _, err := w.decide(interruptOwner, response, key, "other", "approve", ""); !errors.Is(err, domain.ErrAlreadyResolved) {
		t.Fatalf("second decision: %v", err)
	}
	if len(signals.notified) != 1 {
		t.Fatalf("signals after replay and refusal = %v", signals.notified)
	}

	parked := w.newResponse()
	w.parkable(parked)
	parkedKey := w.raise(parked, "fanout-interrupt-card-v1.json")
	if _, err := w.park(parked, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := w.decide(interruptOwner, parked, parkedKey, "kick", "approve", ""); err != nil {
		t.Fatal(err)
	}
	if signals.kicks != 1 || len(signals.notified) != 2 || !strings.HasSuffix(signals.notified[1], "visible=1") {
		t.Fatalf("parked decision: kicks=%d notified=%v", signals.kicks, signals.notified)
	}
}

// TestWakeAdmissionLogsCarryNoValues: admission, a typed refusal and a
// deferred admission log fixed reasons only.
func TestWakeAdmissionLogsCarryNoValues(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	var captured lockedBuffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&captured, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)
	const answer = "the private answer text"
	admitted := w.newResponse()
	w.parkable(admitted)
	askKey := w.raise(admitted, "fanout-interrupt-card-v1.map-ask-user.json")
	if _, err := w.park(admitted, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := w.decide(interruptOwner, admitted, askKey, "logs", "answer", answer); err != nil {
		t.Fatal(err)
	}
	corrupt := w.newResponse()
	corruptKey := w.queueWake(corrupt)
	w.exec(`UPDATE elitea_runtime.input_bundle_entries SET content_digest = decode(repeat('00', 32), 'hex') WHERE input_bundle_id = $1`,
		"bundle-"+w.executions[corrupt])
	if created := w.sweep(); created != 1 {
		t.Fatalf("created %d", created)
	}
	// The parked actor (8) loses the project role; the owner (7) decides.
	w.exec(`DELETE FROM public.auth_core__project_user_role WHERE project_id = '00000000-0000-4000-8000-000000000001' AND user_id = '00000000-0000-0000-0000-000000000008'`)
	revoked := w.newResponse()
	revokedKey := w.queueWake(revoked)
	if created := w.sweep(); created != 0 {
		t.Fatalf("created %d for a revoked actor", created)
	}
	logs := w.logs.String() + captured.String()
	for _, code := range []string{"parked_input_invalid", "actor_not_allowed"} {
		if !strings.Contains(logs, code) {
			t.Errorf("refusal %s was not logged: %s", code, logs)
		}
	}
	for _, secret := range []string{answer, askKey, revokedKey, corruptKey, admitted, revoked, corrupt,
		"claim-", "http://", "https://", "thread-"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log carries %q: %s", secret, logs)
		}
	}
}

// liveRecorder records project-plane events and checks, as each fires, that
// the change it announces is committed (read through another connection).
type liveRecorder struct {
	t      *testing.T
	h      *interruptHarness
	mu     sync.Mutex
	events []map[string]any
}

func (l *liveRecorder) PublishInterruptEvent(_ context.Context, projectID objectids.ProjectID, eventType string, payload map[string]any) {
	committed := 0
	switch eventType {
	case "agent_hitl_resolved":
		_ = l.h.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.execution_interrupts
WHERE root_response_id = $1::uuid AND interrupt_key = $2 AND revision = $3`,
			payload["root_response_id"], payload["interrupt_key"], payload["revision"]).Scan(&committed)
	case LiveFanoutWakeAdmittedEventType:
		_ = l.h.pool.QueryRow(context.Background(), `SELECT count(*) FROM elitea_runtime.execution_interrupt_wakes
WHERE wake_execution_id = $1 AND state = 'ADMITTED'`, payload["execution_id"]).Scan(&committed)
	}
	recorded := map[string]any{"project": projectID.String(), "type": eventType, "committed": committed}
	for key, value := range payload {
		recorded[key] = value
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.events = append(l.events, recorded)
}

func (l *liveRecorder) take() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.events
	l.events = nil
	return out
}

// TestLiveProjectEventsAfterCommitToReadersOnly: each resolution publishes one
// agent_hitl_resolved on the project plane, after commit, addressed to the
// conversation's readers (author and user participants; a project member
// outside the conversation is not in the audience), carrying the action but
// never the value. A replay publishes nothing. Admitting the wake publishes
// one agent_fanout_wake_admitted naming the new execution.
func TestLiveProjectEventsAfterCommitToReadersOnly(t *testing.T) {
	w := newWakeHarnessIn(t, auditedProject)
	live := &liveRecorder{t: t, h: w.interruptHarness}
	signals := &ExecutionInterruptSignals{Live: live}
	w.repo.SetSignals(signals)
	w.jobs.SetInterruptSignals(signals)
	response := w.newResponse()
	w.parkable(response)
	ask := w.raise(response, "fanout-interrupt-card-v1.map-ask-user.json")
	guard := w.raise(response, "fanout-interrupt-card-v1.json")
	if _, err := w.park(response, 0); err != nil {
		t.Fatal(err)
	}
	const answer = "the private answer text"
	if _, err := w.decide(interruptOwner, response, ask, "live-a", "answer", answer); err != nil {
		t.Fatal(err)
	}
	if _, err := w.decide(interruptOwner, response, ask, "live-a", "answer", answer); err != nil { // replay
		t.Fatal(err)
	}
	events := live.take()
	if len(events) != 1 {
		t.Fatalf("events after a decision and its replay = %v", events)
	}
	event := events[0]
	if event["type"] != "agent_hitl_resolved" || event["committed"] != 1 || fmt.Sprint(event["project"]) != w.project.String() ||
		event["conversation_id"] != w.conversation || event["root_response_id"] != response ||
		event["interrupt_key"] != ask || event["state"] != "DECIDED" || event["action"] != "answer" ||
		fmt.Sprint(event["audience"]) != "[00000000-0000-0000-0000-000000000007 00000000-0000-0000-0000-000000000008 00000000-0000-0000-0000-000000000011]" {
		t.Fatalf("resolved event = %v", event)
	}
	if strings.Contains(fmt.Sprint(event), answer) {
		t.Fatalf("the live event carries the decision value: %v", event)
	}

	// The wake for this response (queued by the decision) is admitted.
	if created := w.sweep(); created != 1 {
		t.Fatalf("created %d", created)
	}
	events = live.take()
	var wakeExecution string
	if err := w.pool.QueryRow(t.Context(), `SELECT wake_execution_id FROM elitea_runtime.execution_interrupt_wakes
WHERE root_response_id = $1::uuid AND state = 'ADMITTED'`, response).Scan(&wakeExecution); err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0]["type"] != LiveFanoutWakeAdmittedEventType || events[0]["committed"] != 1 ||
		events[0]["execution_id"] != wakeExecution || events[0]["generation"] != uint64(1) ||
		events[0]["conversation_id"] != w.conversation || events[0]["root_response_id"] != response ||
		fmt.Sprint(events[0]["audience"]) != "[00000000-0000-0000-0000-000000000007 00000000-0000-0000-0000-000000000008 00000000-0000-0000-0000-000000000011]" {
		t.Fatalf("wake admitted events = %v", events)
	}

	// A reader who leaves the conversation is no longer addressed.
	w.exec(`DELETE FROM p_00000000000040008000000000000001.chat_participant_mapping WHERE conversation_id = $1 AND participant_id IN (
  SELECT id FROM p_00000000000040008000000000000001.chat_participants WHERE entity_name = 'user' AND entity_meta->>'id' = '00000000-0000-0000-0000-000000000011')`, w.conversationID)
	if _, err := w.decide(interruptOwner, response, guard, "live-b", "approve", ""); err != nil {
		t.Fatal(err)
	}
	events = live.take()
	if len(events) != 1 || fmt.Sprint(events[0]["audience"]) != "[00000000-0000-0000-0000-000000000007 00000000-0000-0000-0000-000000000008]" || events[0]["committed"] != 1 {
		t.Fatalf("events after a reader left = %v", events)
	}
	// A refused decision publishes nothing.
	if _, err := w.decide(interruptOwner, response, guard, "live-c", "approve", ""); !errors.Is(err, domain.ErrAlreadyResolved) {
		t.Fatalf("second decision: %v", err)
	}
	if events := live.take(); len(events) != 0 {
		t.Fatalf("a refused decision published %v", events)
	}
}
