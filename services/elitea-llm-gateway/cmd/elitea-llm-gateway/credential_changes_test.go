package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/server"
)

type fakeChangeCache struct {
	mu      sync.Mutex
	applied []natsconn.CredentialChange
	flushes int
}

func (f *fakeChangeCache) ApplyCredentialChange(c natsconn.CredentialChange) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, c)
	return 1
}

func (f *fakeChangeCache) FlushCredentialCache() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushes++
	return 0
}

// changeNATS is a NATSClient that delivers credential change events.
type changeNATS struct {
	server.NATSClient
	err         error
	onChange    func([]byte)
	onReconnect func()
}

func (c *changeNATS) SubscribeCredentialChanges(onChange func([]byte), onReconnect func()) error {
	if c.err != nil {
		return c.err
	}
	c.onChange, c.onReconnect = onChange, onReconnect
	return nil
}

type changeRedialer struct {
	nc  server.NATSClient
	err error
}

func (r changeRedialer) RedialNATS(context.Context) (server.NATSClient, error) { return r.nc, r.err }

// The consumer subscribes once NATS is up, flushes the cache it could not
// watch, applies a valid event, counts a malformed one, and flushes on every
// reconnect (issue #3515).
func TestCredentialChangesSubscribeApplyAndFlush(t *testing.T) {
	cache := &fakeChangeCache{}
	c := &credentialChanges{cache: cache, logger: quiet()}

	// NATS down: retried.
	if c.consumer(changeRedialer{err: errors.New("connection refused")})(context.Background()) {
		t.Fatal("an unreachable NATS ended the consumer")
	}
	// The subscription fails: retried.
	if c.consumer(changeRedialer{nc: &changeNATS{err: errors.New("permissions violation")}})(context.Background()) {
		t.Fatal("a failed subscription ended the consumer")
	}
	nc := &changeNATS{}
	if !c.consumer(changeRedialer{nc: nc})(context.Background()) {
		t.Fatal("the consumer did not finish after the subscription")
	}
	if cache.flushes != 1 {
		t.Fatalf("flushes = %d after the subscription, want 1", cache.flushes)
	}

	applied := metrics.CredentialChangeEvents.Value("applied")
	malformed := metrics.CredentialChangeEvents.Value("malformed")
	nc.onChange([]byte(`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","configuration_id":"00000000-0000-4000-8000-000000000042"}`))
	nc.onChange([]byte(`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","api_key":"sk-x"}`))
	nc.onChange([]byte(`{"v":2,"owner_project_id":"00000000-0000-0000-0000-000000000007"}`))
	if len(cache.applied) != 1 || cache.applied[0].ConfigurationID != "00000000-0000-4000-8000-000000000042" {
		t.Fatalf("applied %v", cache.applied)
	}
	if got := metrics.CredentialChangeEvents.Value("applied") - applied; got != 1 {
		t.Fatalf("applied counter +%d, want +1", got)
	}
	if got := metrics.CredentialChangeEvents.Value("malformed") - malformed; got != 2 {
		t.Fatalf("malformed counter +%d, want +2", got)
	}

	nc.onReconnect()
	if cache.flushes != 2 {
		t.Fatalf("flushes = %d after a reconnect, want 2", cache.flushes)
	}
}

// A refused payload is logged by class, never by content.
func TestCredentialChangesNeverLogThePayload(t *testing.T) {
	var buf bytes.Buffer
	c := &credentialChanges{cache: &fakeChangeCache{}, logger: slog.New(slog.NewTextHandler(&buf, nil))}
	c.onChange([]byte(`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","secret":"sk-leak"}`))
	if strings.Contains(buf.String(), "sk-leak") || !strings.Contains(buf.String(), "error_class=malformed") {
		t.Fatalf("log = %s", buf.String())
	}
}

// Without NATS the gateway logs once that only the TTL applies, and
// registers no consumer; a NATS that is not configured ends the consumer.
func TestCredentialChangesWithoutNATS(t *testing.T) {
	var buf bytes.Buffer
	hub := &rateLimitMonitor{}
	resolver := testResolver(t)
	startCredentialChanges(hub, changeRedialer{}, resolver, nil, false, slog.New(slog.NewTextHandler(&buf, nil)))
	if len(hub.consumers) != 0 || strings.Count(buf.String(), "CREDENTIAL CHANGE EVENTS OFF") != 1 {
		t.Fatalf("consumers=%d log=%s", len(hub.consumers), buf.String())
	}
	// No resolver (a nil pointer): nothing to drop, so no consumer and no
	// "subscribed" log.
	startCredentialChanges(hub, changeRedialer{}, nil, nil, true, quiet())
	if len(hub.consumers) != 0 {
		t.Fatalf("consumers = %d with no resolver, want 0", len(hub.consumers))
	}
	startCredentialChanges(hub, changeRedialer{}, resolver, nil, true, quiet())
	if len(hub.consumers) != 1 {
		t.Fatalf("consumers = %d, want 1", len(hub.consumers))
	}
	c := &credentialChanges{cache: &fakeChangeCache{}, logger: quiet()}
	if !c.consumer(changeRedialer{err: server.ErrNATSNotConfigured})(context.Background()) {
		t.Fatal("an unconfigured NATS did not end the consumer")
	}
}

// testResolver is a RemoteResolver with no client: it never calls out.
func testResolver(t *testing.T) *account.RemoteResolver {
	t.Helper()
	r, err := account.NewRemoteResolver(account.RemoteResolverConfig{})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// fakeModelList counts the drops of the model list.
type fakeModelList struct {
	mu      sync.Mutex
	flushes int
}

func (f *fakeModelList) Flush() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.flushes++
	return 1
}

func (f *fakeModelList) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.flushes
}

// A model row, a routing rule and a credential row drop the model list; a
// vault change does not (issue #4851). A reconnect drops it too, because an
// event can have been lost while the connection was down.
func TestCredentialChangesDropTheModelList(t *testing.T) {
	models := &fakeModelList{}
	c := &credentialChanges{cache: &fakeChangeCache{}, models: models, logger: quiet()}
	project := objectids.ProjectIDFromTestNumber(7)
	send := func(change natsconn.CredentialChange) {
		t.Helper()
		data, err := natsconn.EncodeCredentialChange(change)
		if err != nil {
			t.Fatal(err)
		}
		c.onChange(data)
	}

	send(natsconn.CredentialChange{OwnerProjectID: project, Models: true})
	if got := models.count(); got != 1 {
		t.Fatalf("model list drops after a models event = %d, want 1", got)
	}
	send(natsconn.CredentialChange{OwnerProjectID: project, ConfigurationID: objectids.ConfigurationIDFromTestNumber(3).String()})
	if got := models.count(); got != 2 {
		t.Fatalf("model list drops after a credential row event = %d, want 2", got)
	}
	send(natsconn.CredentialChange{OwnerProjectID: project})
	if got := models.count(); got != 2 {
		t.Fatalf("a vault event dropped the model list (%d drops, want 2): no model list depends on a vault", got)
	}
	c.flush()
	if got := models.count(); got != 3 {
		t.Fatalf("model list drops after a reconnect = %d, want 3", got)
	}
}

// A flapping connection flushes the model lists at most once in the interval
// (issue 4851); an event is never throttled.
func TestReconnectFlushOfTheModelListsIsThrottled(t *testing.T) {
	models := &fakeModelList{}
	clock := time.Unix(1000, 0)
	c := &credentialChanges{cache: &fakeChangeCache{}, models: models, logger: quiet(), now: func() time.Time { return clock }}
	for i := 0; i < 5; i++ {
		c.flush()
	}
	if got := models.count(); got != 1 {
		t.Fatalf("5 reconnects within the interval flushed the lists %d times, want 1", got)
	}
	clock = clock.Add(reconnectFlushInterval + time.Second)
	c.flush()
	if got := models.count(); got != 2 {
		t.Fatalf("a reconnect after the interval did not flush: %d", got)
	}
}
