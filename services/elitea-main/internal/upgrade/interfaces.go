package upgrade

import (
	"context"
	"io"
	"log/slog"
	"time"
)

// This file is the contract between the orchestrator (this package) and the
// parts that other work packages write. Each interface has fakes in
// upgradetest. A part may rely on:
//
//   - every method gets an Env with a snapshot of the run and the Ledger;
//   - every method may be called twice (resume after a kill) and must do the
//     same work once;
//   - the context ends at the bound that the orchestrator sets for the step,
//     at the end of the window, or when the process is told to stop;
//   - an error that needs a person is wrapped with Refuse.

// Env is what the orchestrator hands to a part.
type Env struct {
	// Run is a snapshot taken when the call starts.
	Run Run
	// Ledger saves values before they are changed, and reads them back.
	Ledger Ledger
	Log    *slog.Logger
	Clock  Clock
	Bounds Bounds
	// WindowEnd is when the window bound ends. Zero before the window starts.
	WindowEnd time.Time
	// ProveFence checks the whole fence at once: no writer, the databases
	// guarded. A part calls it before an act that a late writer would spoil.
	ProveFence func(ctx context.Context) error
}

// Wave is the order in which writers stop. Wave one leaves elitea-main, the
// scheduler and PgBouncer, because main still runs the audit relay while the
// job settles (B3). Wave two stops the rest.
type Wave int

const (
	WaveOne Wave = 1
	WaveTwo Wave = 2
)

// ProofFunc is one proof of the fence.
type ProofFunc func(ctx context.Context) error

// Fence stops the old servers from outside and proves that nothing can write.
// It is written by work package 2 (fence_k8s.go, fence_engine.go,
// fence_process.go, proof.go, watcher.go).
type Fence interface {
	// Probe tests every right that the fence needs on throw-away objects, and
	// changes nothing that matters (A1b).
	Probe(ctx context.Context, env Env) error
	// Record saves the replica counts, the suspend values and the KEDA
	// annotations of every writer through env.Ledger.SaveOnce. It never
	// overwrites a saved value from a live read. It acts on nothing (B1).
	Record(ctx context.Context, env Env) error
	// Stop stops the writers of the wave and returns when they are proven gone,
	// terminating ones included. The context carries the bound (B2, B4).
	Stop(ctx context.Context, env Env, wave Wave) error
	// Prove checks once that no writer exists. It does not wait.
	Prove(ctx context.Context, env Env) error
	// Watch proves the fence every Bounds.WatchEvery, with extra as well, until
	// stop is called or ctx ends. The first failure goes to alarm once.
	Watch(ctx context.Context, env Env, extra ProofFunc, alarm func(error)) (stop func())
	// Restore puts back what Record saved: the replica counts, the KEDA pause,
	// the CronJobs. The saved record wins over any live read. With nothing
	// saved it does nothing (the return).
	Restore(ctx context.Context, env Env) error
}

// DBCopier copies, guards, swaps and returns the databases. It is written by
// work package 3 (dbcopy.go, dbguard.go). PlanSwap is the rule for the swap.
type DBCopier interface {
	// Probe makes a scratch database, a second one from it with TEMPLATE, sets
	// ALLOW_CONNECTIONS on it, renames it and drops both. It tests every right
	// of the window on the real server (A1a).
	Probe(ctx context.Context, env Env) error
	// Guard records the ACL and the role settings of each original through
	// env.Ledger, sets ALLOW_CONNECTIONS false on it and ends every session but
	// the job's own (B4).
	Guard(ctx context.Context, env Env) error
	// ProveGuard checks that each original refuses connections and has no
	// session but the job's own. It does not wait.
	ProveGuard(ctx context.Context, env Env) error
	// Copy makes <name>_guid_new from each original with CREATE DATABASE ...
	// TEMPLATE and replays the ACL and the settings. A complete copy that exists
	// is kept; a partial one is dropped and made again (B5).
	Copy(ctx context.Context, env Env) error
	// Swap renames the originals to <name>_pre_guid and the copies to <name>, in
	// the order of env.Run.Intent. It decides each rename by PlanSwap and opens
	// the new database as its last act (B7).
	Swap(ctx context.Context, env Env) error
	// SwapState says what the names look like now, by PlanSwap.
	SwapState(ctx context.Context, env Env) (SwapState, error)
	// Allow sets ALLOW_CONNECTIONS true on the originals (the return, step 1).
	Allow(ctx context.Context, env Env) error
	// DropCopies drops the copies. A copy that cannot be dropped is renamed
	// <name>_failed_<run id> for the cleanup (the return, step 5).
	DropCopies(ctx context.Context, env Env) error
}

// DrainBounds are the bounds of the waits of B3.
type DrainBounds struct {
	// AuditBound is how long to wait for the audit outbox (900 s).
	AuditBound time.Duration
	// AuditQuiet is how long the outbox must stay empty in a row (30 s).
	AuditQuiet time.Duration
	// CountersBound is how long to wait for the budget counters (300 s).
	CountersBound time.Duration
}

// Drainer waits for work to finish and keeps the platform's own settings. It
// is written by work package 4 (drain.go, runtime.go, audit.go, counters.go).
type Drainer interface {
	// EnterMaintenance sets the maintenance setting on the original and saves
	// the old value through env.Ledger. When the oldest release has no such
	// setting it does nothing (B1).
	EnterMaintenance(ctx context.Context, env Env) error
	// WaitRuns waits until no execution is PENDING, DISPATCHED, CLAIMED, RUNNING
	// or SETTLING, or until bound. A bound that runs out is not an error: the
	// runs that are left are ended on the copy (B1).
	WaitRuns(ctx context.Context, env Env, bound time.Duration) (left int, err error)
	// Settle waits, with main still up, for the security audit outbox and the
	// export cursors, and for each budget counter to equal its ledger row. A
	// bound that runs out is an error (B3).
	Settle(ctx context.Context, env Env, bounds DrainBounds) error
	// LeaveMaintenance puts the saved maintenance value back on the database
	// that the main name points to now (the return and the open step).
	LeaveMaintenance(ctx context.Context, env Env) error
	// PurgeStreams removes every pending command from the command streams. Each
	// belongs to a run that B6 ended (B8).
	PurgeStreams(ctx context.Context, env Env) error
	// PurgeCounters removes every budget counter subject of the new form. It is
	// the first act of every retry and a step of the return.
	PurgeCounters(ctx context.Context, env Env) error
}

// Converter works on the databases. The copy is the place in the window; a
// fresh install and a converted database are InPlace. It is written by work
// package 5 (switch_*.go, internal/guidswitch).
type Converter interface {
	// Migrate runs every migration of this release: shared, tenant and
	// agent-state, then guids.Finish (B6.1). InPlace it is the ordinary
	// migration of a converted database, or the first step of a fresh install.
	Migrate(ctx context.Context, env Env, place Place) error
	// Prepare puts back the GUIDs of projects and teams that an earlier attempt
	// recorded through env.Ledger (scope stable), runs the preflight and ends
	// open and paused runs (B6.2 to B6.4).
	Prepare(ctx context.Context, env Env, place Place) error
	// Convert runs the conversion steps and writes the kept mapping table
	// (B6.6, B6.7). InPlace it also converts the empty database of a fresh
	// install.
	Convert(ctx context.Context, env Env, place Place) error
	// Verify runs verify on all schemas, the row counts against the original,
	// the comparison with a fresh install, and the release guard (B6.8).
	Verify(ctx context.Context, env Env) error
}

// StoredObjectsInput is what the pass needs besides the Env.
type StoredObjectsInput struct {
	// LastWriterStopped is when the last old server was proven stopped. The
	// pass that proves the two names equal must start after it. The step does
	// not wait for the upload addresses that old servers gave out: see the
	// head of package stored.
	LastWriterStopped time.Time
}

// StoredObjects copies the stored files to the GUID names and stamps the GUID
// keys on the vector points, in parallel (B6.5). It is written by work package
// 6 (internal/infra/storage/guidnames, internal/infra/vectorguids).
type StoredObjects interface {
	// Run does both passes against the copy and returns when each project is
	// equal. It calls env.ProveFence before it reads the proof. It logs the
	// objects and points per second at every minute.
	Run(ctx context.Context, env Env, in StoredObjectsInput) error
}

// SettingsTranslator turns an old number in a setting (ELITEA_AI_PROJECT_ID and
// every setting that names a project or an object) into the GUID, with the
// mapping, and stores the result in the copy. It is written by work package 5.
type SettingsTranslator interface {
	Translate(ctx context.Context, env Env) error
}

// SelfCheck starts the real composition root of the new elitea-main against the
// copy and calls a fixed list of handlers with a test identity. It is written
// by work package 9.
type SelfCheck interface {
	Run(ctx context.Context, env Env) error
}

// Opener is the post step: it restores every writer to the replica count that
// the new manifest renders, lifts the KEDA pause, unsuspends the CronJobs and
// waits for ready. It is written by work package 2 (the platform side) and
// wired by 7 and 8.
type Opener interface {
	// Open restores the writers and waits until they are ready. It is
	// idempotent.
	Open(ctx context.Context, env Env) error
	// Health is the light check of the real pods: ready, one admin list call,
	// one chat turn with the test identity, and an old trigger address gives 401.
	Health(ctx context.Context, env Env) error
}

// Starter is the part of an Opener that brings up the servers of one wave of the
// sync before the open step (issue 4982). An Opener that has no start step does
// not implement it, and the open step starts everything.
type Starter interface {
	// Start waits until the Deployments of the wave carry the new version,
	// scales them to what the new manifest renders, lifts the KEDA pause of
	// their ScaledObjects and waits for ready. It starts nothing of another
	// wave, and it is safe to repeat.
	Start(ctx context.Context, env Env, wave int) error
}

// VersionChecker is the part of an Opener that refuses to start a server that
// is still the old version. It changes nothing.
type VersionChecker interface {
	CheckVersions(ctx context.Context, env Env) error
}

// Surveyor looks before anything changes (A1c, A2).
type Surveyor interface {
	// CheckInputs checks that each input exists: the key ring, the NATS client
	// files of both identities, the bucket, the vector store, the admin secret.
	// A component that is enabled and has no input is a refusal. A component
	// that the old release did not have is skipped and logged.
	CheckInputs(ctx context.Context, env Env) error
	// Survey reads sizes: the ledger head, the database sizes, the projects, the
	// largest units, the objects and the points.
	Survey(ctx context.Context, env Env) (Survey, error)
}

// EarlyChecker is what a part gives when it has a check that reads the
// environment and nothing else: no database, no converted data, and the same
// answer in the maintenance window as before it (issue 4693). The orchestrator
// asks the Settings and the Converter in the probe phase (A1), where a refusal
// costs no outage, with the other probes, so one run names every problem. The
// part keeps the check where it acts too, so a run that resumes inside the
// window, and never passes A1 again, is still held to it.
type EarlyChecker interface {
	CheckBeforeWindow(ctx context.Context, env Env) error
}

// Cleaner is "upgrade cleanup": after the keep time it drops the old databases
// and the old copies of names, keys and counters. It is written by work
// package 12 (cleanup.go).
type Cleaner interface {
	Cleanup(ctx context.Context, env Env) error
}

// MappingExporter is "upgrade mapping-export": it writes the kept mapping table
// as a file for people who want one. It is not part of the upgrade.
type MappingExporter interface {
	Export(ctx context.Context, w io.Writer) error
}

// ModeDetector reads what kind of database this is (A3).
type ModeDetector interface {
	Detect(ctx context.Context) (Mode, error)
}

// Mode is the kind of database an upgrade finds.
type Mode string

const (
	// ModeFresh: no migration history. There are no old servers and no data.
	ModeFresh Mode = "fresh"
	// ModeConverted: the finished marker is there. The ordinary migrations run.
	ModeConverted Mode = "converted"
	// ModeLegacy: a database of an older release. The window is needed.
	ModeLegacy Mode = "legacy"
	// ModeMissing: the main database does not exist under its name, or refuses
	// connections (the guard of an open window). It happens in the middle of a
	// run, and only a run record can explain it.
	ModeMissing Mode = "missing"
)

// Survey is what A2 reads.
type Survey struct {
	LedgerHead int64
	// DatabaseBytes is the size of each original, by name.
	DatabaseBytes map[string]int64
	Projects      int
	// LargestUnits are the sizes of the largest units (a unit is one project: all
	// its tables with their indexes), largest first.
	LargestUnits []int64
	Objects      int64
	Points       int64
}

// Clock is the time of the orchestrator. Tests set their own.
type Clock interface {
	Now() time.Time
}
