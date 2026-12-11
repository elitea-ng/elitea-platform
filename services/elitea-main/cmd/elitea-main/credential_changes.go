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
	return publisher
}
