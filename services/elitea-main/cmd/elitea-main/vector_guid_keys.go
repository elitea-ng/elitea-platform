package main

// `elitea-main vector-guid-keys`: the state of the GUID keys in the vector store
// (#4472), as JSON. With --run it first runs one pass, the work of the
// background routine, in this process: an operator uses it when the servers are
// stopped, or to look at once.
//
// It reads DATABASE_URL and the elitea-vector client settings the service reads
// (ELITEA_VECTOR_GRPC_*), so it runs where the service runs.
//
// Exit code 0 on its own proves that every project was compared completely
// once, and no more: a server of the previous release may still write points
// without keys. With --since <time the last such server stopped> it proves that
// every project was compared after that time. 3: it is not so. 1: failure.
// 2: usage.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorguids"
)

const (
	vectorGUIDKeysCommand   = "vector-guid-keys"
	vectorGUIDKeysRoutineID = "main.vector_guid_keys"

	vectorGUIDKeysExitEqual    = 0
	vectorGUIDKeysExitFailure  = 1
	vectorGUIDKeysExitUsage    = 2
	vectorGUIDKeysExitNotEqual = 3
)

// startVectorGUIDKeys starts the background pass, one replica at a time. It
// starts nothing without an elitea-vector client. It does not stop for a
// maintenance window: the switch to GUIDs happens in one, and needs the last
// comparison.
//
// There is no setting. The pass adds two short strings to a point and nothing
// else: about 150 bytes of payload and index per point, 150 MB per million
// points (docs: Operations, "Check the GUID keys of the vector store"), and it
// is written in batches with a pause between them.
func startVectorGUIDKeys(ctx context.Context, pool *pgxpool.Pool, client *vectorclient.Client, logger *slog.Logger) {
	if pool == nil || client == nil {
		return
	}
	job := vectorguids.New(pool, client.Vectors(), logger)
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              vectorGUIDKeysRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Adds the GUIDs of the project and of the toolkit or agent to every point in the vector store and compares what is left.",
			DefaultSchedule: "1h",
			MinInterval:     5 * time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		if err := job.Pass(ctx); err != nil {
			if errors.Is(err, vectorguids.ErrPassRunning) {
				return routines.OutcomeOK, nil // an operator's pass is running
			}
			return routines.OutcomeError, fmt.Errorf("vector guid keys: %w", err)
		}
		return routines.OutcomeOK, nil
	})
}

func runVectorGUIDKeys(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	fail := func(what string, err error) int {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", what, err)
		return vectorGUIDKeysExitFailure
	}
	flags := flag.NewFlagSet(vectorGUIDKeysCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	run := flags.Bool("run", false, "run one pass before the status is printed (needs the ELITEA_VECTOR_GRPC_* settings)")
	sinceText := flags.String("since", "", "the time (RFC 3339) the last server of the previous release stopped writing: exit 0 only for a comparison of every project that started after it; with --run, the pass compares again every project last compared before it")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return vectorGUIDKeysExitUsage
	}
	var since time.Time
	if *sinceText != "" {
		parsed, err := time.Parse(time.RFC3339, *sinceText)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "--since: %v\n", err)
			return vectorGUIDKeysExitUsage
		}
		since = parsed
	}
	dsn, _ := lookup("DATABASE_URL")
	if dsn == "" {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is required")
		return vectorGUIDKeysExitUsage
	}
	pool, err := openDatabasePool(ctx, dsn, lookup)
	if err != nil {
		// The driver's error can quote the DSN.
		_, _ = fmt.Fprintln(stderr, "connect to the platform database (DATABASE_URL) failed")
		return vectorGUIDKeysExitFailure
	}
	defer pool.Close()

	if *run {
		cfg, err := vectorClientConfig(lookup)
		if err != nil {
			return fail("--run needs the elitea-vector client settings", err)
		}
		client, err := vectorclient.New(cfg, slog.New(slog.NewTextHandler(stderr, nil)))
		if err != nil {
			return fail("open the elitea-vector client", err)
		}
		defer func() { _ = client.Close() }()
		if err := vectorguids.New(pool, client.Vectors(), slog.New(slog.NewTextHandler(stderr, nil))).PassWith(ctx, vectorguids.Options{Since: since}); err != nil {
			return fail("pass", err)
		}
	}
	status, err := vectorguids.ReadStatus(ctx, pool)
	if err != nil {
		return fail("read the status", err)
	}
	complete := status.Equal
	if !since.IsZero() {
		complete = status.Ask(since)
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(status); err != nil {
		return fail("print the status", err)
	}
	if !complete {
		return vectorGUIDKeysExitNotEqual
	}
	return vectorGUIDKeysExitEqual
}
