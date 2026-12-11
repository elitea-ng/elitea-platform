package main

import (
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialchange"
)

// newCredentialChangeNotifier builds the credential change publisher (issue
// #3515) on the live-update plane's connection. It returns a nil interface,
// never a typed nil, when there is no connection: the write paths then
// announce nothing and the gateway's cache TTL applies.
func newCredentialChangeNotifier(conn *nats.Conn, logger *slog.Logger) credentialchange.Notifier {
	if logger == nil {
		logger = slog.Default()
	}
	if conn == nil {
		logger.Warn("credential change events disabled: " + eventsNATSURLEnv + " is unset, so a changed " +
			"provider secret reaches the LLM gateway only when its cache entry expires (GATEWAY_CREDENTIAL_CACHE_TTL)")
		return nil
	}
	publisher, err := credentialchange.NewPublisher(conn, logger, nil)
	if err != nil {
		logger.Warn("credential change events disabled", "error", err)
		return nil
	}
	// The server reports a denied publish asynchronously: Publish returned
	// nil. Chain the publisher in front of the connection's own handler, so
	// the denial counts as refused and the existing log line stays.
	observeCredentialChangeErrors(conn, publisher)
	return publisher
}

// observeCredentialChangeErrors chains publisher.ObserveAsyncError in front
// of the connection's error handler.
func observeCredentialChangeErrors(conn *nats.Conn, publisher *credentialchange.Publisher) {
	next := conn.ErrorHandler()
	conn.SetErrorHandler(func(c *nats.Conn, sub *nats.Subscription, err error) {
		publisher.ObserveAsyncError(err)
		if next != nil {
			next(c, sub, err)
		}
	})
}
