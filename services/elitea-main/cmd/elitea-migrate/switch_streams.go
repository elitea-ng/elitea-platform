package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/commandbus"
)

const (
	switchNATSURLEnv = "ELITEA_RUNTIME_NATS_URL"
	switchNATSPrefix = "ELITEA_RUNTIME"
)

// errStreamsUnchecked refuses a start that could lose commands that wait in the
// streams: a command carries numbers, and nothing reads them after the switch.
var errStreamsUnchecked = errors.New("the command streams are not checked: set " + switchNATSURLEnv +
	" (with the NATS client files the runtime uses) so the switch can read them, or give -streams-empty when no command stream is in use")

// switchStreams is the reader of the command streams for the start check. It is
// nil when the operator says that none is in use. The returned close function
// is always safe to call.
func switchStreams(attestEmpty bool) (guidswitch.CommandStreams, func(), error) {
	url := os.Getenv(switchNATSURLEnv)
	if url == "" {
		if attestEmpty {
			return nil, func() {}, nil
		}
		return nil, func() {}, errStreamsUnchecked
	}
	material, err := natsconn.FromEnv(switchNATSPrefix, os.LookupEnv)
	if err != nil {
		return nil, func() {}, err
	}
	conn, err := runtimecomposition.NewRuntimeNATSConn(runtimecomposition.NATSConnConfig{
		URL: url, Material: material, Name: "elitea-main-runtime/elitea-migrate-switch",
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return nil, func() {}, err
	}
	js, err := runtimecomposition.NewRuntimeJetStream(conn)
	if err != nil {
		conn.Close()
		return nil, func() {}, err
	}
	return natsStreams{js: js}, conn.Close, nil
}

type natsStreams struct{ js jetstream.JetStream }

func (s natsStreams) Pending(ctx context.Context) (int64, error) {
	return commandbus.PendingCommands(ctx, s.js)
}

// Purge removes every command from the command streams (the upgrade does it after
// the swap, before the new servers start).
func (s natsStreams) Purge(ctx context.Context) (int64, error) {
	return commandbus.PurgeCommands(ctx, s.js)
}
