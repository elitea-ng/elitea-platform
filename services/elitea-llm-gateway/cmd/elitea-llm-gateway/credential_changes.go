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

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-llm-gateway/internal/account"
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

// credentialChanges applies the events to one cache.
type credentialChanges struct {
	cache  credentialChangeCache
	logger *slog.Logger
}

// onChange applies one payload. A payload that does not decode drops
// nothing; it is counted and logged by class, never by content.
func (c credentialChanges) onChange(data []byte) {
	change, err := natsconn.DecodeCredentialChange(data)
	if err != nil {
		metrics.CredentialChangeEvents.Inc("malformed")
		c.logger.Warn("credential change event refused; the credential cache TTL applies", "error_class", decodeErrorClass(err))
		return
	}
	c.cache.ApplyCredentialChange(change)
	metrics.CredentialChangeEvents.Inc("applied")
}

// flush drops the whole cache: the connection was down, so an event can have
// been lost.
func (c credentialChanges) flush() {
	dropped := c.cache.FlushCredentialCache()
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
func (c credentialChanges) subscribe(nc server.NATSClient) bool {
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
	c.cache.FlushCredentialCache()
	c.logger.Info("credential change events subscribed: a credential change in elitea-main drops the cached secret",
		"subject", natsconn.CredentialChangeSubject)
	return true
}

// consumer is the natsConsumer the single NATS loop calls until the
// subscription is in place.
func (c credentialChanges) consumer(srv natsRedialer) natsConsumer {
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
// concrete resolver, not credentialChangeCache: a nil *RemoteResolver in the
// interface would pass a nil check, and the gateway would subscribe and log
// "subscribed" with no cache behind it.
func startCredentialChanges(hub *rateLimitMonitor, srv natsRedialer, resolver *account.RemoteResolver,
	natsConfigured bool, logger *slog.Logger,
) {
	if resolver == nil {
		return
	}
	if !natsConfigured {
		logger.Warn("CREDENTIAL CHANGE EVENTS OFF: GATEWAY_NATS_URL is unset, so a credential change in elitea-main " +
			"applies only when the cached entry expires (GATEWAY_CREDENTIAL_CACHE_TTL)")
		return
	}
	hub.subscribe(credentialChanges{cache: resolver, logger: logger}.consumer(srv))
}
