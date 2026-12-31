package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"github.com/elitea-ng/elitea-platform/libs/go/faults/logx"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

// Environment variable of the admin DSN: a role that may CREATE DATABASE. It is
// the secret of dbInit. The state database is made with it, and so are the
// copies. PGURL is the name that the dbInit Job reads, and is accepted too.
const (
	envUpgradeAdminURL = "ELITEA_UPGRADE_ADMIN_DATABASE_URL"
	envUpgradeAdminAlt = "PGURL"
)

const upgradeUsage = `usage: elitea-migrate upgrade [command]

  (none)          convert the deployment to GUIDs, or finish what an instance that died left
  start <wave>    bring up the servers of one wave of the sync (0, then 1) once they carry the new version
  open            the post step: open the platform on the converted database
  return          put a run that is stuck before the swap back to the old state
  watchdog        what a CronJob runs every five minutes: return a run that nobody holds
  cleanup         after the keep time, drop the old databases, names, keys and counters
  mapping-export  write the kept mapping of old numbers to GUIDs to the standard output

Exit codes: 0 finished, fresh install or already converted; 1 failed, may be tried again;
2 usage; 3 refused, a person must act; 6 returned to the old state; 7 swapped, held,
goes forward only.
`

// runUpgrade is "elitea-migrate upgrade". The settings come from the
// environment, because the same command is the migrate job of every platform.
func runUpgrade(args []string, stdout, stderr io.Writer) int {
	command := "upgrade"
	if len(args) > 0 {
		switch args[0] {
		case "open", "return", "watchdog", "cleanup", "mapping-export", "start":
			command, args = args[0], args[1:]
		case "-h", "-help", "--help", "help":
			_, _ = fmt.Fprint(stderr, upgradeUsage)
			return upgrade.ExitOK
		}
	}
	wave := 0
	if command == "start" {
		n, ok := parseWave(args)
		if !ok {
			_, _ = fmt.Fprintf(stderr, "start takes one argument, the number of the wave (0, 1, ...)\n%s", upgradeUsage)
			return upgrade.ExitUsage
		}
		wave, args = n, nil
	}
	if len(args) > 0 {
		_, _ = fmt.Fprintf(stderr, "unexpected argument %q: the upgrade takes its settings from the environment\n%s", args[0], upgradeUsage)
		return upgrade.ExitUsage
	}
	logger := slog.New(logx.Wrap(slog.NewJSONHandler(logWriter(command, stdout, stderr), nil), nil))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	err := runUpgradeWith(ctx, command, logger, stdout, os.LookupEnv, wave)
	if err != nil {
		// The error text of a part never holds a DSN (the rule of every part), and
		// the log handler adds the typed-fault fields.
		logger.ErrorContext(ctx, "the upgrade command ended with an error", "command", command, "exit", upgrade.ExitCode(err), "err", err)
	}
	return upgrade.ExitCode(err)
}

// logWriter keeps the output of "mapping-export" clean: the file goes to the
// standard output and the log to the error output.
func logWriter(command string, stdout, stderr io.Writer) io.Writer {
	if command == "mapping-export" {
		return stderr
	}
	return stdout
}

// newUpgradeStore makes the state store. Tests replace it.
var newUpgradeStore = func(adminDSN, state string) upgrade.StateStore { return upgrade.NewPgStoreIn(adminDSN, state) }

// parseWave reads the one argument of "start": a whole number, 0 or more.
func parseWave(args []string) (int, bool) {
	if len(args) != 1 {
		return 0, false
	}
	n, err := strconv.Atoi(args[0])
	return n, err == nil && n >= 0
}

// runUpgradeWith runs one command. The wave is the number of "start" and is
// ignored by the others.
func runUpgradeWith(ctx context.Context, command string, logger *slog.Logger, stdout io.Writer, lookup func(string) (string, bool), wave ...int) error {
	bounds, err := upgrade.BoundsFromEnv(lookup)
	if err != nil {
		return err
	}
	dbs, err := upgrade.DatabasesFromEnv(lookup)
	if err != nil {
		return err
	}
	env := &upgradeEnv{Lookup: lookup, Log: logger, Databases: dbs, Bounds: bounds}
	defer env.close()

	adminDSN, _ := lookup(envUpgradeAdminURL)
	if adminDSN == "" {
		adminDSN, _ = lookup(envUpgradeAdminAlt)
	}
	store := newUpgradeStore(adminDSN, upgrade.StateDatabaseFor(dbs))
	defer func() { _ = store.Close() }()

	deps, err := buildDeps(env, command, store)
	if err != nil {
		return err
	}
	deps.Out = stdout
	deps.Hints = upgrade.HintsFromEnv(lookup)
	deps.Notice = writeTerminationMessage
	if command == "mapping-export" {
		deps.Out = io.Discard
	}
	orch, err := upgrade.New(deps)
	if err != nil {
		return err
	}
	switch command {
	case "start":
		n := 0
		if len(wave) > 0 {
			n = wave[0]
		}
		return orch.Start(ctx, n)
	case "open":
		return orch.Open(ctx)
	case "return":
		return orch.Return(ctx)
	case "watchdog":
		return orch.Watchdog(ctx)
	case "cleanup":
		return orch.Cleanup(ctx)
	case "mapping-export":
		return orch.MappingExport(ctx, stdout)
	}
	return orch.Upgrade(ctx)
}

// terminationLogPath is where Kubernetes reads the last words of a container. It
// shows in "kubectl describe pod" and in the pod page of Argo CD, so a person who
// finds a failed upgrade Job there reads what to type. It does not exist outside a
// pod, and then nothing is written. Tests replace it.
var terminationLogPath = "/dev/termination-log"

// writeTerminationMessage keeps the note of a run that stopped (at most 4 KiB, the
// limit of Kubernetes). A file that cannot be written is not an error: the note is
// in the log too.
func writeTerminationMessage(note string) {
	if len(note) > 4000 {
		note = note[:4000]
	}
	f, err := os.OpenFile(terminationLogPath, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return
	}
	_, _ = f.WriteString(note)
	_ = f.Close()
}
