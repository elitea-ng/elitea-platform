package repos

import (
	"context"
	"errors"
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

// unclaimedOutbox hides ClaimAgentExecutionOutbox: the publisher then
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

// slowAppender offers each command to the broker after a delay, and can be
// told to refuse the first offers.
type slowAppender struct {
	delay time.Duration
	mu    sync.Mutex
	fail  int
	calls int
}

func (a *slowAppender) Append(ctx context.Context, _, deliveryID string, _ []byte) (string, error) {
	select {
	case <-time.After(a.delay):
	case <-ctx.Done():
		return "", ctx.Err()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	if a.fail > 0 {
		a.fail--
		return "", errors.New("test broker refused")
	}
	return fmt.Sprintf("%s-%d", deliveryID, a.calls), nil
}

func (a *slowAppender) offers() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func pendingIDs(t *testing.T, ctx context.Context, r *AgentExecutionJobsRepository) []string {
	t.Helper()
	ids, err := r.ListPendingAgentExecutionIDs(ctx, 64, 30*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

// The lease of one command: the holder keeps the others off it, a holder that
// dies after its claim holds it only until the lease ends, and a publish that
// failed is offered again after that, once.
func TestPostgresAgentOutboxLeaseIsPerCommandAndExpires(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(10)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for n := 0; n < 3; n++ {
		if _, err := submitNumbered(ctx, pool, policy, n); err != nil {
			t.Fatal(err)
		}
	}
	a, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
	if err != nil {
		t.Fatal(err)
	}
	if got := len(pendingIDs(t, ctx, b)); got != 3 {
		t.Fatalf("%d commands listed, want 3", got)
	}
	const lease = 400 * time.Millisecond
	held, err := a.ClaimAgentExecutionOutbox(ctx, "outbox-0000", lease)
	if err != nil || !held {
		t.Fatalf("first claim: %v %v", held, err)
	}
	// The lease covers one command, not the batch: the other two stay listed.
	if got := pendingIDs(t, ctx, b); len(got) != 2 {
		t.Fatalf("listed %v while one command is leased, want the other two", got)
	}
	if held, _ := b.ClaimAgentExecutionOutbox(ctx, "outbox-0000", lease); held {
		t.Fatal("a second replica took a leased command")
	}
	// Replica A dies here: it never publishes. After the lease B takes it.
	time.Sleep(lease + 150*time.Millisecond)
	if got := pendingIDs(t, ctx, b); len(got) != 3 {
		t.Fatalf("listed %v after the lease ended, want all three", got)
	}
	if held, err := b.ClaimAgentExecutionOutbox(ctx, "outbox-0000", lease); err != nil || !held {
		t.Fatalf("claim after the lease: %v %v", held, err)
	}

	// A failed publish is retried: the first offer is refused, the row stays
	// unpublished, and after its lease it is offered again and marked once.
	broker := &slowAppender{fail: 1}
	dispatcher, err := agentexecutionapp.NewDispatcher(a, newPostgresAgentProducer(t, policy, &postgresIndexDispatchSigner{keyID: "k"}, broker))
	if err != nil {
		t.Fatal(err)
	}
	if held, _ := a.ClaimAgentExecutionOutbox(ctx, "outbox-0001", lease); !held {
		t.Fatal("claim before the failing publish")
	}
	if err := dispatcher.Dispatch(ctx, "outbox-0001"); err == nil {
		t.Fatal("the refused offer did not fail the dispatch")
	}
	time.Sleep(lease + 150*time.Millisecond)
	found := false
	for _, id := range pendingIDs(t, ctx, a) {
		found = found || id == "outbox-0001"
	}
	if !found {
		t.Fatal("the failed command is not listed again after its lease")
	}
	if err := dispatcher.Dispatch(ctx, "outbox-0001"); err != nil {
		t.Fatal(err)
	}
	var published int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.command_outbox WHERE outbox_id = 'outbox-0001' AND published_at IS NOT NULL`).Scan(&published); err != nil || published != 1 {
		t.Fatalf("published rows = %d, %v", published, err)
	}
}

// A broker slower than the lease: replica A is still offering when its lease
// ends and replica B takes the command and offers it too. Both offers reach
// the broker (its duplicate window stores one), and the row is marked
// published and dispatched once, with no error from either replica.
func TestPostgresAgentOutboxBrokerSlowerThanTheLeaseStaysOnce(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	policy := admissionLimitPolicy(10)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := submitNumbered(ctx, pool, policy, 0); err != nil {
		t.Fatal(err)
	}
	broker := &slowAppender{delay: 900 * time.Millisecond}
	signer := &postgresIndexDispatchSigner{keyID: "k"}
	const lease = 300 * time.Millisecond
	errs := make(chan error, 2)
	for replica := 0; replica < 2; replica++ {
		repository, err := NewAgentExecutionJobsRepository(pool, policy, objectids.ProjectIDFromTestNumber(1))
		if err != nil {
			t.Fatal(err)
		}
		dispatcher, err := agentexecutionapp.NewDispatcher(repository, newPostgresAgentProducer(t, policy, signer, broker))
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			time.Sleep(time.Duration(replica) * (lease + 100*time.Millisecond))
			held, err := repository.ClaimAgentExecutionOutbox(ctx, "outbox-0000", lease)
			if err != nil || !held {
				errs <- fmt.Errorf("replica %d claim: held=%v err=%v", replica, held, err)
				return
			}
			errs <- dispatcher.Dispatch(ctx, "outbox-0000")
		}()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if broker.offers() != 2 {
		t.Fatalf("the broker saw %d offers, want 2 (one from each replica)", broker.offers())
	}
	var published, dispatched int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FILTER (WHERE o.published_at IS NOT NULL), count(*) FILTER (WHERE j.state = 'DISPATCHED')
FROM elitea_runtime.command_outbox o JOIN elitea_runtime.execution_jobs j ON j.execution_id = o.execution_id AND j.generation = o.generation`).Scan(&published, &dispatched); err != nil {
		t.Fatal(err)
	}
	if published != 1 || dispatched != 1 {
		t.Fatalf("published %d, dispatched %d, want 1 and 1", published, dispatched)
	}
}
