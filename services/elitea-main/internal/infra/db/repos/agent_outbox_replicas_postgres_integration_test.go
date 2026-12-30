package repos

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	executionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/execution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
)

// countingAppender stands for the broker: it counts how often each command
// (by delivery id) was offered to it, from any replica.
type countingAppender struct {
	mu     sync.Mutex
	counts map[string]int
}

func (a *countingAppender) Append(_ context.Context, _, deliveryID string, _ []byte) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.counts == nil {
		a.counts = map[string]int{}
	}
	a.counts[deliveryID]++
	return fmt.Sprintf("%s-%d", deliveryID, a.counts[deliveryID]), nil
}

func (a *countingAppender) totals() (commands, attempts int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, n := range a.counts {
		commands++
		attempts += n
	}
	return commands, attempts
}

// unclaimedOutbox hides ClaimPendingAgentExecutionIDs: the publisher then
// lists as it did before the claim existed.
type unclaimedOutbox struct {
	agentexecutionapp.PendingOutbox
}

// Three Main replicas drain one queue of 600 admitted commands. Every command
// reaches the broker and is marked published exactly once. With the claim,
// each is also offered to the broker once; without it the replicas list the
// same rows and offer them more than once (the broker's duplicate window turns
// those into one stored command, so nothing is lost either way, but each
// repeat is a wasted signing and a wasted round trip). The test logs both
// figures, and asserts the claim brings it to one.
func TestPostgresAgentOutboxReplicasPublishEachCommandOnce(t *testing.T) {
	for _, mode := range []struct {
		name  string
		claim bool
	}{{"claim", true}, {"no claim", false}} {
		t.Run(mode.name, func(t *testing.T) {
			const queued = 600
			pool := newMigratedPostgresIntegrationPool(t)
			policy := AgentExecutionDispatchPolicy{
				CredentialProfile: profile.LegacyAdmission(false),
				StreamName:        "elitea:runtime:agent:commands",
				CapabilityVersion: "1",
				ResourceClass:     "agent",
				IsolationClass:    "project",
				Priority:          1,
				DeadlineTTL:       time.Hour,
				LimitsRevision:    "agent-limits-v1",
				MaxOutstanding:    4096,
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			for i := 0; i < queued; i++ {
				n := 0
				newID := func() (string, error) {
					n++
					return fmt.Sprintf("%s-%04d-%d", []string{"bundle", "content", "execution", "command", "outbox"}[n-1], i, n), nil
				}
				admitPostgresAgentExecutionWith(ctx, t, pool, policy, newID,
					fmt.Sprintf("10000000-0000-4000-8000-%012d", i),
					fmt.Sprintf("20000000-0000-4000-8000-%012d", i),
					fmt.Sprintf("30000000-0000-4000-8000-%012d", i))
			}

			broker := &countingAppender{}
			signer := &postgresIndexDispatchSigner{keyID: "replica-key"}
			var wg sync.WaitGroup
			runCtx, stop := context.WithCancel(ctx)
			for replica := 0; replica < 3; replica++ {
				repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
				if err != nil {
					t.Fatal(err)
				}
				dispatcher, err := agentexecutionapp.NewDispatcher(repository, newPostgresAgentProducer(t, policy, signer, broker))
				if err != nil {
					t.Fatal(err)
				}
				var outbox agentexecutionapp.PendingOutbox = repository
				if !mode.claim {
					outbox = unclaimedOutbox{repository}
				}
				publisher, err := agentexecutionapp.NewOutboxPublisher(outbox, dispatcher, executionapp.OutboxPublisherConfig{
					PollInterval:      20 * time.Millisecond,
					VisibilityTimeout: 30 * time.Second,
					BatchSize:         64,
					MaxConcurrent:     8,
					ReportFailure:     func(err error) { t.Logf("publisher reported: %v", err) },
				})
				if err != nil {
					t.Fatal(err)
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					_ = publisher.Run(runCtx)
				}()
			}
			deadline := time.Now().Add(90 * time.Second)
			for {
				var unpublished int
				if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.command_outbox WHERE published_at IS NULL`).Scan(&unpublished); err != nil {
					t.Fatal(err)
				}
				if unpublished == 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("%d of %d commands still unpublished", unpublished, queued)
				}
				time.Sleep(50 * time.Millisecond)
			}
			stop()
			wg.Wait()

			commands, attempts := broker.totals()
			var marked, dispatched int
			if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE o.published_at IS NOT NULL AND o.publish_attempts >= 1),
       count(*) FILTER (WHERE j.state = 'DISPATCHED')
FROM elitea_runtime.command_outbox AS o
JOIN elitea_runtime.execution_jobs AS j ON j.execution_id = o.execution_id AND j.generation = o.generation`).Scan(&marked, &dispatched); err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: %d queued, %d reached the broker, %d broker offers (%.2f per command), %d marked published, %d dispatched",
				mode.name, queued, commands, attempts, float64(attempts)/float64(commands), marked, dispatched)
			if commands != queued || marked != queued || dispatched != queued {
				t.Fatalf("lost or unmarked commands: broker %d, marked %d, dispatched %d of %d", commands, marked, dispatched, queued)
			}
			if mode.claim && attempts != queued {
				t.Fatalf("with the claim every command is offered once; %d offers for %d commands", attempts, queued)
			}
		})
	}
}

// One pod, the production settings (a 250 ms poll, a batch of 64, 8 at a time),
// drains 640 queued commands. The old publisher waited a poll after every
// batch, so it could not publish more than 64 commands per 250 ms (256 a
// second); the figure logged here is what it does now. The assertion is that
// every command went out, once.
func TestPostgresAgentOutboxOnePodDrainRate(t *testing.T) {
	const queued = 640
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(4096)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	for i := 0; i < queued; i++ {
		if _, err := submitNumbered(ctx, pool, policy, i); err != nil {
			t.Fatal(err)
		}
	}
	broker := &countingAppender{}
	repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := agentexecutionapp.NewDispatcher(repository, newPostgresAgentProducer(t, policy, &postgresIndexDispatchSigner{keyID: "pod-key"}, broker))
	if err != nil {
		t.Fatal(err)
	}
	publisher, err := agentexecutionapp.NewOutboxPublisher(repository, dispatcher, executionapp.OutboxPublisherConfig{
		PollInterval:      250 * time.Millisecond,
		VisibilityTimeout: 30 * time.Second,
		BatchSize:         64,
		MaxConcurrent:     8,
		ReportFailure:     func(err error) { t.Logf("publisher reported: %v", err) },
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	started := time.Now()
	go func() { defer close(done); _ = publisher.Run(runCtx) }()
	for {
		var unpublished int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.command_outbox WHERE published_at IS NULL`).Scan(&unpublished); err != nil {
			t.Fatal(err)
		}
		if unpublished == 0 {
			break
		}
		if time.Since(started) > time.Minute {
			t.Fatalf("%d of %d commands still unpublished after a minute", unpublished, queued)
		}
		time.Sleep(10 * time.Millisecond)
	}
	elapsed := time.Since(started)
	stop()
	<-done
	commands, attempts := broker.totals()
	t.Logf("one pod drained %d commands in %s: %.0f commands per second (the old ceiling was 256)", queued, elapsed.Round(time.Millisecond), float64(queued)/elapsed.Seconds())
	if commands != queued || attempts != queued {
		t.Fatalf("broker saw %d commands in %d offers, want %d once each", commands, attempts, queued)
	}
}
