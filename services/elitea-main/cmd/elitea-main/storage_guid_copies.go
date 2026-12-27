package main

// `elitea-main storage-guid-copies`: the state of the storage copies under names
// with project GUIDs (#4471), as JSON. With --run it first runs one pass, the
// work of the background routine, in this process: an operator uses it when the
// servers are stopped.
//
// It reads DATABASE_URL and the storage settings the service reads, so it runs
// where the service runs (kubectl exec, or a one-off Job from the same image and
// Secret). Exit code 0: every store has two equal lists. 3: not equal.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage/guidnames"
)

const (
	storageGUIDCopiesCommand   = "storage-guid-copies"
	storageGUIDCopiesRoutineID = "main.storage_guid_copies"

	storageGUIDCopiesExitEqual    = 0
	storageGUIDCopiesExitFailure  = 1
	storageGUIDCopiesExitUsage    = 2
	storageGUIDCopiesExitNotEqual = 3
)

// startStorageGUIDCopies starts the background copy, one replica at a time. It
// starts nothing while the setting is off. It does not stop for a maintenance
// window: the switch to GUIDs happens in one, and needs the last comparison.
func startStorageGUIDCopies(ctx context.Context, pool *pgxpool.Pool, copies *guidnames.Set, logger *slog.Logger) {
	if pool == nil || copies == nil || copies.Mode() == guidnames.ModeOff {
		return // after the switch Wrap has set the mode to off
	}
	if converted, err := guidnames.Converted(ctx, pool); err == nil && converted {
		return
	}
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              storageGUIDCopiesRoutineID,
			Owner:           routines.OwnerMain,
			Description:     "Keeps a copy of every project object under a name with the project's GUID and compares both lists, or removes the copies (STORAGE_GUID_COPIES).",
			DefaultSchedule: "1h",
			MinInterval:     5 * time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		if err := copies.Pass(ctx); err != nil {
			return routines.OutcomeError, fmt.Errorf("storage guid copies: %w", err)
		}
		return routines.OutcomeOK, nil
	})
}

func runStorageGUIDCopies(ctx context.Context, args []string, lookup func(string) (string, bool), stdout, stderr io.Writer) int {
	fail := func(what string, err error) int {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", what, err)
		return storageGUIDCopiesExitFailure
	}
	flags := flag.NewFlagSet(storageGUIDCopiesCommand, flag.ContinueOnError)
	flags.SetOutput(stderr)
	run := flags.Bool("run", false, "run one pass before the status is printed ("+guidnames.ModeEnv+" must be copy or remove)")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		return storageGUIDCopiesExitUsage
	}
	dsn, _ := lookup("DATABASE_URL")
	if dsn == "" {
		_, _ = fmt.Fprintln(stderr, "DATABASE_URL is required")
		return storageGUIDCopiesExitUsage
	}
	pool, err := openDatabasePool(ctx, dsn, lookup)
	if err != nil {
		// The driver's error can quote the DSN.
		_, _ = fmt.Fprintln(stderr, "connect to the platform database (DATABASE_URL) failed")
		return storageGUIDCopiesExitFailure
	}
	defer pool.Close()

	if *run {
		if converted, err := guidnames.Converted(ctx, pool); err != nil {
			return fail("read the project table", err)
		} else if converted {
			_, _ = fmt.Fprintln(stderr, "--run is refused: the database has been switched to GUIDs, there is nothing to copy or remove. Remove "+guidnames.ModeEnv+" and run the command without --run to read the status")
			return storageGUIDCopiesExitUsage
		}
		mode, err := guidnames.ModeFromEnv(lookup)
		if err != nil || mode == guidnames.ModeOff {
			_, _ = fmt.Fprintf(stderr, "--run needs %s=copy or remove\n", guidnames.ModeEnv)
			return storageGUIDCopiesExitUsage
		}
		cfg, err := storage.ConfigFromEnv(lookup)
		if err != nil {
			return fail("load storage configuration", err)
		}
		copies := guidnames.NewSet(pool, mode, slog.New(slog.NewTextHandler(stderr, nil)))
		if _, err := workspaceStorageFromEnv(ctx, cfg, lookup, copies); err != nil {
			return fail("open the workspace store", err)
		}
		if _, err := newObjectStore(ctx, cfg, copies); err != nil {
			return fail("open the object store", err)
		}
		if err := copies.Pass(ctx); err != nil {
			return fail("pass", err)
		}
	}
	status, err := guidnames.ReadStatus(ctx, pool)
	if err != nil {
		return fail("read the status", err)
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(status); err != nil {
		return fail("print the status", err)
	}
	if !status.Equal && !status.Converted {
		return storageGUIDCopiesExitNotEqual
	}
	return storageGUIDCopiesExitEqual
}
