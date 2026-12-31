package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
)

// ErrNotConfirmed refuses a run that was not started with the confirmation.
var ErrNotConfirmed = errors.New("guidswitch: the switch changes every id in the database and was not confirmed; start it with -confirm-switch after the snapshot and with the servers stopped")

// ErrBusy refuses a second command while one runs.
var ErrBusy = errors.New("guidswitch: another switch command holds the lock")

const (
	lockTimeoutSQL = "5s"
	lockAttempts   = 5
	defaultLockFor = 15 * time.Second
	defaultWorkers = 8
)

// AdvisoryKey is the advisory lock that one switch command holds for its run.
const AdvisoryKey int64 = 0x6775696473776974 // "guidswit"

// Env is what a unit may use.
type Env struct {
	Pool    *pgxpool.Pool
	Plan    *Plan
	Options Options
	Log     *slog.Logger
}

// Unit is the smallest piece of work: it runs in one transaction that also
// records it as done.
type Unit struct {
	Key string
	// Group orders the units of a step: all units of group 0 finish before group
	// 1 starts. Units of one group run in parallel.
	Group int
	Run   func(ctx context.Context, tx pgx.Tx) (detail map[string]any, err error)
}

// Step is a part of the switch.
type Step interface {
	Name() string
	Units(ctx context.Context, env *Env) ([]Unit, error)
}

// Options are the settings of one run.
type Options struct {
	// Confirm must be true to change anything.
	Confirm bool
	// Parallel is the number of units that run at once. 0 means 8.
	Parallel int
	// ProgressEvery is how often a step logs "done of total". 0 means one minute.
	ProgressEvery time.Duration
	// LockWait is how long to wait for the advisory lock. 0 means 15 s.
	LockWait time.Duration
	// Preflight runs before the first change, after the list was checked. It does
	// not run when the run goes on after a stop, because the database is then
	// partly converted. The command sets it to the GUID check of internal/guids.
	Preflight func(ctx context.Context, pool *pgxpool.Pool) error
	// AllowDeferred lets the run go on although some columns of the list are left
	// to plug-in steps that are not there (keep-number columns, columns with
	// several kinds and no rule, the agent-state database). Without it the run
	// refuses, because those numbers would stay. It is for a rehearsal of the
	// core only.
	AllowDeferred bool
	// Rules say what the list cannot say.
	Rules Rules
	// TenantRow turns a row of the tenant ledger into the form of the running
	// binary (migrate.CanonicalRow): a project that holds the released text of a
	// rewritten migration and one that holds the current text have the same
	// history. Nil compares the rows as they are.
	TenantRow CanonicalRow
	// PublicProject is the number of the public project, which holds the catalogue
	// twins of the Marketplace listings. 0 asks the command to find it from the
	// data; it refuses when two projects fit equally well.
	PublicProject int64
	// Replacements give the definition of a constraint, index, trigger or view
	// that cannot be created again as it was. The key is "kind:table:name" and
	// the text may contain {schema}.
	Replacements map[string]string
	// MappingFile is the path of the file with the old numbers and the GUIDs of all
	// objects, for auditors (decision 10 of the ADR). It is written, with a file of
	// its SHA-256 beside it, before the helper tables are dropped, because after
	// that the numbers are gone. A run without it is refused, unless
	// NoMappingFile says that no one needs the numbers.
	MappingFile string
	// NoMappingFile lets a run finish without the file. For tests and rehearsals.
	NoMappingFile bool
	// MappingTable keeps the mapping in the table elitea_audit.guid_number_map of the
	// converted database instead of a file (the upgrade does). The SHA-256 of its
	// rows goes into the closing events of the old audit chains. A run with the
	// table needs no file.
	MappingTable bool
	// MappingTableRevoke names the roles that lose every right on that table: the
	// app role, the gateway role and the scheduler role. PUBLIC always does.
	MappingTableRevoke []string
	// RunID is written into every row of the mapping table.
	RunID string
	// Before and After are the plug-in steps of other stories. They run before the
	// file is written and the helper tables go, so they may read elitea_switch.guid_map.
	Before, After []Step
	// Last runs after the file of numbers is written and before the helper tables
	// go. A step here may read the SHA-256 of the file (MappingSHA256) and the map.
	Last []Step
	// BeforeCommit is called inside a unit, after its work and before the
	// commit. A test uses it to stop the process at that point.
	BeforeCommit func(step, unit string)
	Log          *slog.Logger
}

// Rules cover what one line of the list leaves open.
type Rules struct {
	// Kind picks the object for a column that lists several ("agent|toolkit").
	// The key is Entry.Key(); the value is a SQL expression that gives the kind
	// of the row, so it may read other columns.
	Kind map[string]string
	// Scope gives the project number of a row, for a table that has no
	// project_id column. The key is Entry.Key().
	Scope map[string]string
	// Via gives the project of a row from another table (see ScopeVia). The key
	// is Entry.Key().
	Via map[string]ScopeVia
	// Text rewrites a text column that holds more than a number.
	Text map[string]TextRewriter
	// TextScoped is a Text rewriter that also gets the project number of the row,
	// for a key that names an object by its number inside that project and has no
	// project of its own. hasProject is false when the row has none.
	TextScoped map[string]ScopedTextRewriter
	// Later names the story that converts a column that no rule here settles. The
	// check still lists the column as not ready, with this reason.
	Later map[string]string
}

// TextRewriter rewrites a composed text value ("project-7", an object key). It
// returns the new value, or the same value when nothing is in it to change. It
// returns ErrNoObject when a number in the key names no object.
type TextRewriter func(old string, resolve Resolver) (string, error)

// ScopedTextRewriter is a TextRewriter that is told the project of the row.
type ScopedTextRewriter func(old string, project int64, hasProject bool, resolve Resolver) (string, error)

// Run converts the database. It returns when every step is done, or at the
// first error; running it again continues.
func Run(ctx context.Context, pool *pgxpool.Pool, rawList []byte, options Options) error {
	_, err := RunWithSummary(ctx, pool, rawList, options)
	return err
}

// Summary says how a run that returned without an error ended.
type Summary struct {
	// Finished is true when the last step ran: the helper tables are gone, and the
	// file of old numbers is written (when one was asked for).
	Finished bool
	// HelpersKept is true when the helper tables (the map of numbers to GUIDs, the
	// saved definitions) are still in the database. They are the only record of
	// the old numbers besides the file, so the run does not drop them while a
	// column is still a number.
	HelpersKept bool
	// Columns are the keys of the columns that are still numbers, and the reason
	// of each, when HelpersKept.
	Columns []Finding
	// MappingFile is the file of old numbers that the run wrote, if it did.
	MappingFile string
	// Notes are things the person should read that did not stop the run, for
	// example listing versions that lost the link to their agent.
	Notes []string
}

// RunWithSummary is Run, and it says on return whether the switch is finished
// and, if the helper tables were kept, which columns are the reason.
func RunWithSummary(ctx context.Context, pool *pgxpool.Pool, rawList []byte, options Options) (Summary, error) {
	var summary Summary
	if !options.Confirm {
		return summary, ErrNotConfirmed
	}
	if options.Log == nil {
		options.Log = slog.Default()
	}
	if options.Parallel <= 0 {
		options.Parallel = defaultWorkers
	}
	if options.MappingFile == "" && !options.NoMappingFile && !options.MappingTable {
		return summary, ErrNoMappingFile
	}
	if options.MappingFile != "" {
		// Find a path that cannot be written now, and not after hours of work.
		if err := checkWritable(options.MappingFile); err != nil {
			return summary, err
		}
	}
	entries, err := LoadList(rawList)
	if err != nil {
		return summary, err
	}
	if finished, err := Finished(ctx, pool); err != nil {
		return summary, err
	} else if finished {
		if err := sameList(ctx, pool, ListHash(rawList)); err != nil {
			return summary, err
		}
		options.Log.InfoContext(ctx, "guidswitch: the switch was finished before; nothing to do")
		summary.Finished = true
		return summary, nil
	}
	plan, report, err := BuildPlan(ctx, pool, entries, options.Rules)
	if err != nil {
		return summary, err
	}
	if !report.OK() {
		return summary, fmt.Errorf("guidswitch: the check found %d problems; run it with -check to read them: %w", len(report.Problems), ErrBlocked)
	}
	// A column that a plug-in step converts (Converter) is not left over.
	if left := remainingDeferred(plan, options.Before, options.After); len(left) > 0 && !options.AllowDeferred {
		return summary, fmt.Errorf("%w: %d columns are left to other steps, the first is %s: %s", ErrDeferred, len(left), left[0].Key(), left[0].Defer)
	}
	lock, err := acquireLock(ctx, pool, options.LockWait)
	if err != nil {
		return summary, err
	}
	defer lock()
	// The preflight asks whether the database is ready for a start. After the
	// first unit it is not (the columns are converted), so a run that goes on
	// after a stop must not ask again.
	started, err := Started(ctx, pool)
	if err != nil {
		return summary, err
	}
	if options.Preflight != nil && !started {
		if err := options.Preflight(ctx, pool); err != nil {
			return summary, err
		}
	}
	if err := ensureState(ctx, pool, ListHash(rawList)); err != nil {
		return summary, err
	}
	env := &Env{Pool: pool, Plan: plan, Options: options, Log: options.Log}
	kept := remainingDeferred(plan, options.Before, options.After)
	if len(kept) > 0 {
		options.Log.WarnContext(ctx, "guidswitch: columns are still numbers, so the helper tables stay and the switch is not finished",
			"columns", len(kept), "first", kept[0].Key())
	}
	for _, step := range orderSteps(options.Before, options.After, options.Last, len(kept) == 0) {
		if err := runStep(ctx, env, step); err != nil {
			if errors.Is(err, ErrNotRestored) {
				// Restore is repeated on the next run, now with the replacements
				// that the person gives. It only touches what is not back yet.
				if _, resetErr := env.Pool.Exec(context.WithoutCancel(ctx), `DELETE FROM elitea_switch.progress WHERE step IN ('restore', 'verify')`); resetErr != nil {
					err = errors.Join(err, resetErr)
				}
			}
			return summary, fmt.Errorf("step %s: %w", step.Name(), err)
		}
	}
	summary.Finished = len(kept) == 0
	summary.HelpersKept = len(kept) > 0
	for _, c := range kept {
		summary.Columns = append(summary.Columns, Finding{Column: c.Key(), Problem: c.Defer})
	}
	if options.MappingFile != "" {
		summary.MappingFile = options.MappingFile
	}
	summary.Notes = marketplaceNotes(ctx, pool)
	return summary, nil
}

// ErrDeferred refuses a run that would leave columns of the list unconverted.
var ErrDeferred = errors.New("guidswitch: the list has columns that this command does not convert yet")

// ErrBlocked says that the check found problems.
var ErrBlocked = errors.New("blocked")

// orderSteps puts the plug-ins around the built-in steps: Before steps run
// after the map and before orphans and drop, After steps run after rename, the functions
// step and the tenant baseline, and before the file and the clean-up.
func orderSteps(before, after, last []Step, cleanup bool) []Step {
	var all []Step
	all = append(all, mapStep{}, marketplaceDigestsBefore{})
	all = append(all, before...)
	all = append(all, orphansStep{}, dropStep{}, convertStep{}, restoreStep{}, verifyStep{}, renameStep{}, functionsStep{}, tenantBaselineStep{}, mediaURLsStep{}, teamMemberVersionsStep{}, marketplaceDigestsAfter{}, webhookDirectoryStep{})
	all = append(all, after...)
	all = append(all, exportStep{})
	all = append(all, last...)
	if cleanup {
		all = append(all, cleanupStep{})
	}
	return all
}

// Converter is a plug-in step that converts columns the core leaves deferred.
// The helper tables, and with them the only map of numbers to GUIDs, go only
// when every deferred column is named by a step.
type Converter interface {
	// Converts lists the keys (Entry.Key()) of the columns the step converts.
	Converts() []string
}

// remainingDeferred lists the deferred columns that no plug-in step converts.
func remainingDeferred(plan *Plan, before, after []Step) []*Column {
	covered := map[string]bool{}
	for _, step := range append(append([]Step{}, before...), after...) {
		if c, ok := step.(Converter); ok {
			for _, key := range c.Converts() {
				covered[key] = true
			}
		}
	}
	var left []*Column
	for _, c := range plan.Deferred {
		if !covered[c.Key()] {
			left = append(left, c)
		}
	}
	return left
}

// checkWritable proves that a file can be made next to the mapping path.
func checkWritable(path string) error {
	probe, err := os.CreateTemp(filepath.Dir(path), ".guid-mapping-probe-*")
	if err != nil {
		return fmt.Errorf("guidswitch: the file for the old numbers cannot be written at %s: %w", path, err)
	}
	name := probe.Name()
	_ = probe.Close()
	return os.Remove(name)
}

// sameList refuses a finished switch that another list is asked about.
func sameList(ctx context.Context, pool *pgxpool.Pool, hash string) error {
	var have string
	if err := pool.QueryRow(ctx, `SELECT list_sha256 FROM elitea_switch.run`).Scan(&have); err != nil {
		return err
	}
	if have != hash {
		return ErrListChanged
	}
	return nil
}

// acquireLock takes the advisory lock on its own connection, which stays open
// until the returned function runs. The session ends with the process, so a
// killed command never leaves the lock behind.
func acquireLock(ctx context.Context, pool *pgxpool.Pool, wait time.Duration) (func(), error) {
	if wait <= 0 {
		wait = defaultLockFor
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: take a connection: %w", err)
	}
	deadline := time.Now().Add(wait)
	for {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, AdvisoryKey).Scan(&got); err != nil {
			conn.Release()
			return nil, fmt.Errorf("guidswitch: take the lock: %w", err)
		}
		if got {
			return func() {
				_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, AdvisoryKey)
				conn.Release()
			}, nil
		}
		if time.Now().After(deadline) {
			conn.Release()
			return nil, ErrBusy
		}
		select {
		case <-ctx.Done():
			conn.Release()
			return nil, ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func runStep(ctx context.Context, env *Env, step Step) error {
	units, err := step.Units(ctx, env)
	if err != nil {
		return err
	}
	finished, err := done(ctx, env.Pool, step.Name())
	if err != nil {
		return err
	}
	// One line a minute with done and total, on the clock: a conversion of a large
	// installation runs for the better part of an hour, one project after another.
	progress := migrate.StartProgress(ctx, env.Log, "guidswitch: step progress", len(units), env.Options.ProgressEvery, "step", step.Name())
	defer progress.Stop()
	progress.Add(len(finished))
	groups := map[int][]Unit{}
	for _, unit := range units {
		if !finished[unit.Key] {
			groups[unit.Group] = append(groups[unit.Group], unit)
		}
	}
	order := make([]int, 0, len(groups))
	for group := range groups {
		order = append(order, group)
	}
	sort.Ints(order)
	for _, group := range order {
		if err := runGroup(ctx, env, step.Name(), groups[group], progress); err != nil {
			return err
		}
	}
	env.Log.InfoContext(ctx, "guidswitch: step finished", "step", step.Name(), "units", len(units), "run_now", countUnits(groups))
	return nil
}

func countUnits(groups map[int][]Unit) int {
	n := 0
	for _, g := range groups {
		n += len(g)
	}
	return n
}

func runGroup(ctx context.Context, env *Env, step string, units []Unit, progress *migrate.Progress) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	workers := min(env.Options.Parallel, max(len(units), 1), runtime.NumCPU()*4)
	queue := make(chan Unit)
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for unit := range queue {
				if err := runUnit(ctx, env, step, unit); err != nil {
					once.Do(func() { first = fmt.Errorf("unit %s: %w", unit.Key, err); cancel() })
					return
				}
				progress.Add(1)
			}
		}()
	}
feed:
	for _, unit := range units {
		select {
		case queue <- unit:
		case <-ctx.Done():
			break feed
		}
	}
	close(queue)
	wg.Wait()
	return first
}

// runUnit runs one unit in one transaction with its progress record. A lock
// timeout or a deadlock repeats the unit.
func runUnit(ctx context.Context, env *Env, step string, unit Unit) error {
	var err error
	for attempt := 1; attempt <= lockAttempts; attempt++ {
		err = pgx.BeginFunc(ctx, env.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeoutSQL+"'"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "SET LOCAL search_path = pg_catalog"); err != nil {
				return err
			}
			started := time.Now()
			detail, err := unit.Run(ctx, tx)
			if err != nil {
				return err
			}
			if detail == nil {
				detail = map[string]any{}
			}
			// How long the unit ran, so the window table and the next estimate can
			// say where the time went. A key of the unit's own is never replaced.
			if _, taken := detail["duration_ms"]; !taken {
				detail["duration_ms"] = time.Since(started).Milliseconds()
			}
			if _, err := tx.Exec(ctx, `INSERT INTO elitea_switch.progress (step, unit, detail) VALUES ($1, $2, $3)`, step, unit.Key, detail); err != nil {
				return err
			}
			if env.Options.BeforeCommit != nil {
				env.Options.BeforeCommit(step, unit.Key)
			}
			return nil
		})
		var pgErr *pgconn.PgError
		if err == nil || !errors.As(err, &pgErr) || (pgErr.Code != "55P03" && pgErr.Code != "40P01") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 300 * time.Millisecond):
		}
	}
	return err
}
