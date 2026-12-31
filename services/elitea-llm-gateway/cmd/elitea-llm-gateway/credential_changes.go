package main

// credential_changes.go — the gateway applies elitea-main's credential change
// events to its credential cache (issue #3515).
//
// elitea-main publishes one content-free event after it commits a change of a
// provider credential row or of a project vault. The gateway drops the cache
// entries the event names, so the change applies on the next request and not
// at the end of GATEWAY_CREDENTIAL_CACHE_TTL. The events are core NATS and at
// most once: the TTL stays the backstop. When the NATS connection comes back
// after a loss, the gateway drops the whole cache, because an event can have
// been lost while it was down. Without NATS only the TTL applies.

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/llmproxy"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/metrics"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/server"
)

// credentialChangeSource is the part of the NATS client that delivers the
// events; *natsinfra.Client implements it.
type credentialChangeSource interface {
	SubscribeCredentialChanges(onChange func(data []byte), onReconnect func()) error
}

// credentialChangeCache is the part of the resolver the events change.
type credentialChangeCache interface {
	ApplyCredentialChange(change natsconn.CredentialChange) int
	FlushCredentialCache() int
}

var _ credentialChangeCache = (*account.RemoteResolver)(nil)

// modelListCache is the per-project model list the events also change
// (issue #4851): a model row or a credential row of any project can change
// which row a wire name resolves to, in the project itself and, through the
// public project, in others.
type modelListCache interface {
	Flush() int
}

var _ modelListCache = (*llmproxy.ModelResolver)(nil)

// credentialChanges applies the events to the caches. Either cache can be
// nil: a gateway with no database has no model list, and one with no
// credential service has no credential cache.
type credentialChanges struct {
	cache  credentialChangeCache
	models modelListCache
	logger *slog.Logger
	// now is the clock of the reconnect throttle; nil is time.Now.
	now func() time.Time

	mu        sync.Mutex
	lastFlush time.Time
}

// reconnectFlushInterval is the shortest time between two reconnect flushes of
// the model lists. A connection that flaps would otherwise empty the lists at
// every reconnect and send every request to the database at once. The 60 s
// list lifetime bounds a missed event anyway.
const reconnectFlushInterval = 30 * time.Second

// flushModelsOnReconnect flushes the model lists unless one reconnect flush
// ran within reconnectFlushInterval.
func (c *credentialChanges) flushModelsOnReconnect() int {
	if c.models == nil {
		return 0
	}
	now := time.Now
	if c.now != nil {
		now = c.now
	}
	c.mu.Lock()
	t := now()
	if !c.lastFlush.IsZero() && t.Sub(c.lastFlush) < reconnectFlushInterval {
		c.mu.Unlock()
		return 0
	}
	c.lastFlush = t
	c.mu.Unlock()
	return c.models.Flush()
}

// onChange applies one payload. A payload that does not decode drops
// nothing; it is counted and logged by class, never by content.
func (c *credentialChanges) onChange(data []byte) {
	change, err := natsconn.DecodeCredentialChange(data)
	if err != nil {
		metrics.CredentialChangeEvents.Inc("malformed")
		c.logger.Warn("credential change event refused; the credential cache TTL applies", "error_class", decodeErrorClass(err))
		return
	}
	if c.cache != nil {
		c.cache.ApplyCredentialChange(change)
	}
	// A vault change decides no model list; a model, a routing rule or a
	// credential row does. The whole list is dropped, not one project's: a
	// published model reaches every project, and a refill is one query per
	// project.
	if c.models != nil && (change.Models || change.ConfigurationID != "") {
		c.models.Flush()
	}
	metrics.CredentialChangeEvents.Inc("applied")
}

// flush drops the whole cache: the connection was down, so an event can have
// been lost.
func (c *credentialChanges) flush() {
	dropped := 0
	if c.cache != nil {
		dropped = c.cache.FlushCredentialCache()
	}
	dropped += c.flushModelsOnReconnect()
	metrics.CredentialChangeEvents.Inc("flushed")
	c.logger.Info("credential cache flushed: the NATS connection came back and credential change events can have been lost",
		"dropped", dropped)
}

func decodeErrorClass(err error) string {
	switch {
	case errors.Is(err, natsconn.ErrCredentialChangeTooLarge):
		return "too_large"
	case errors.Is(err, natsconn.ErrCredentialChangeVersion):
		return "version"
	default:
		return "malformed"
	}
}

// subscribe subscribes on nc and flushes the cache once, because entries
// cached before the subscription can be stale. It reports whether the
// subscription is in place.
func (c *credentialChanges) subscribe(nc server.NATSClient) bool {
	source, ok := nc.(credentialChangeSource)
	if !ok {
		c.logger.Error("credential change events: the NATS client cannot subscribe; only the credential cache TTL applies")
		return true
	}
	if err := source.SubscribeCredentialChanges(c.onChange, c.flush); err != nil {
		c.logger.Warn("credential change events: subscription failed; retried, the credential cache TTL applies meanwhile",
			"err", err)
		return false
	}
	if c.cache != nil {
		c.cache.FlushCredentialCache()
	}
	c.flushModelsOnReconnect()
	c.logger.Info("credential change events subscribed: a credential change in elitea-main drops the cached secret",
		"subject", natsconn.CredentialChangeSubject)
	return true
}

// consumer is the natsConsumer the single NATS loop calls until the
// subscription is in place.
func (c *credentialChanges) consumer(srv natsRedialer) natsConsumer {
	return func(ctx context.Context) bool {
		nc, err := srv.RedialNATS(ctx)
		if err != nil {
			return errors.Is(err, server.ErrNATSNotConfigured) || errors.Is(err, server.ErrServerClosed)
		}
		return c.subscribe(nc)
	}
}

// startCredentialChanges registers the subscription on the NATS loop hub.
// Without NATS it logs once that only the TTL applies. It takes the
// concrete resolvers, not the interfaces: a nil *RemoteResolver in the
// interface would pass a nil check, and the gateway would subscribe and log
// "subscribed" with no cache behind it.
func startCredentialChanges(hub *rateLimitMonitor, srv natsRedialer, resolver *account.RemoteResolver,
	models *llmproxy.ModelResolver, natsConfigured bool, logger *slog.Logger,
) {
	if resolver == nil && models == nil {
		return
	}
	if !natsConfigured {
		logger.Warn("CREDENTIAL CHANGE EVENTS OFF: GATEWAY_NATS_URL is unset, so a credential change in elitea-main " +
			"applies only when the cached entry expires (GATEWAY_CREDENTIAL_CACHE_TTL)")
		return
	}
	changes := &credentialChanges{logger: logger}
	if resolver != nil {
		changes.cache = resolver
	}
	if models != nil {
		changes.models = models
	}
	hub.subscribe(changes.consumer(srv))
}
