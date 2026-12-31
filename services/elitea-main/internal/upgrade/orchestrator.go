package upgrade

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// Hooks let a test stop the upgrade at an exact point, like a kill would. A
// hook that panics ends the run with nothing written after it: the lock
// session is the only thing that the test then releases. They are never set in
// production.
type Hooks struct {
	// BeforeStep runs after the record of the step is written and before the
	// step acts ("record, then act").
	BeforeStep func(step string)
	// AfterStep runs after the step acted and before the next record.
	AfterStep func(step string)
}

// Deps are the parts of an upgrade. A part that is nil is found by require
// before anything changes.
type Deps struct {
	Store     StateStore
	Mode      ModeDetector
	Surveyor  Surveyor
	Fence     Fence
	DB        DBCopier
	Drain     Drainer
	Converter Converter
	Stored    StoredObjects
	Settings  SettingsTranslator
	Check     SelfCheck
	Opener    Opener
	// Cleaner and Exporter are the parts of "upgrade cleanup" and "upgrade
	// mapping-export"; the upgrade itself does not use them.
	Cleaner  Cleaner
	Exporter MappingExporter

	// Databases are the databases in scope, the main one first.
	Databases []Database
	Bounds    Bounds
	Clock     Clock
	Log       *slog.Logger
	// Out receives the window table and the note of a run that stopped. Default: discard.
	Out io.Writer
	// Hints say how this deployment is operated, for the commands in the note of
	// a run that stopped (HintsFromEnv).
	Hints Hints
	// Notice, when set, also receives that note (the command writes it to the
	// termination message of the pod).
	Notice func(string)
	// NewRunID makes the id of a run: 12 hexadecimal digits, because it is part
	// of a database name. Default: random.
	NewRunID func() string
	Hooks    Hooks
}

// Orchestrator runs the commands of "elitea-migrate upgrade".
type Orchestrator struct {
	d Deps
}

// New checks what can be checked without a part and fills the defaults.
func New(d Deps) (*Orchestrator, error) {
	if d.Clock == nil {
		d.Clock = SystemClock{}
	}
	if d.Log == nil {
		d.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	if d.Out == nil {
		d.Out = io.Discard
	}
	if d.NewRunID == nil {
		d.NewRunID = randomRunID
	}
	if d.Bounds == (Bounds{}) {
		d.Bounds = DefaultBounds()
	}
	if len(d.Databases) == 0 {
		return nil, fmt.Errorf("%w: no database is in scope", ErrUsage)
	}
	mains := 0
	seen := map[string]bool{}
	for _, db := range d.Databases {
		if err := db.Validate(); err != nil {
			return nil, err
		}
		if seen[db.Name] {
			return nil, fmt.Errorf("%w: the database %q is listed twice", ErrUsage, db.Name)
		}
		seen[db.Name] = true
		if db.Role == RoleMain {
			mains++
		}
	}
	if mains != 1 {
		return nil, fmt.Errorf("%w: exactly one database must have the role %q", ErrUsage, RoleMain)
	}
	return &Orchestrator{d: d}, nil
}

func randomRunID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the operating system has no randomness: nothing else can work either
	}
	return hex.EncodeToString(b[:])
}

// require names every part of the list that is nil.
func (o *Orchestrator) require(parts ...string) error {
	have := map[string]bool{
		"store": o.d.Store != nil, "mode": o.d.Mode != nil, "surveyor": o.d.Surveyor != nil,
		"fence": o.d.Fence != nil, "db": o.d.DB != nil, "drain": o.d.Drain != nil,
		"converter": o.d.Converter != nil, "stored": o.d.Stored != nil,
		"settings": o.d.Settings != nil, "check": o.d.Check != nil, "opener": o.d.Opener != nil,
		"cleaner": o.d.Cleaner != nil, "exporter": o.d.Exporter != nil,
	}
	var missing []string
	for _, p := range parts {
		if !have[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("%w: %s", ErrNotWired, strings.Join(missing, ", "))
	}
	return nil
}

var (
	upgradeParts = []string{"store", "mode", "surveyor", "fence", "db", "drain", "converter", "stored", "settings", "check", "opener"}
	returnParts  = []string{"store", "fence", "db", "drain"}
	openParts    = []string{"store", "opener", "drain"}
	startParts   = []string{"store", "opener"}
	cleanParts   = []string{"store", "cleaner"}
)

// Upgrade is "elitea-migrate upgrade". It returns nil for exit 0, else an
// *ExitError. A command that fails says where the run stands (announce).
func (o *Orchestrator) Upgrade(ctx context.Context) error {
	err := o.upgrade(ctx)
	o.announce(ctx, err)
	return err
}

func (o *Orchestrator) upgrade(ctx context.Context) error {
	if err := o.require(upgradeParts...); err != nil {
		return exit(ExitFailed, err)
	}
	mode, err := o.d.Mode.Detect(ctx)
	if err != nil {
		return exit(ExitCode(err), fmt.Errorf("read the kind of database: %w", err))
	}
	o.d.Log.InfoContext(ctx, "upgrade starts", "mode", string(mode))
	switch mode {
	case ModeFresh:
		return o.fresh(ctx)
	case ModeConverted:
		// A run that was killed after the swap is still ours to finish.
		if run, err := o.d.Store.Peek(ctx); err != nil {
			return exit(ExitFailed, fmt.Errorf("read the run record: %w", err))
		} else if run != nil && run.State.Resumable() {
			return o.window(ctx)
		}
		return o.converted(ctx)
	case ModeMissing:
		run, err := o.d.Store.Peek(ctx)
		if err != nil {
			return exit(ExitFailed, fmt.Errorf("read the run record: %w", err))
		}
		if run == nil || !run.State.Resumable() {
			return exit(ExitFailed, errors.New("the main database does not exist or refuses connections, and no run explains it"))
		}
		return o.window(ctx)
	case ModeLegacy:
		return o.window(ctx)
	}
	return exit(ExitFailed, fmt.Errorf("unknown kind of database %q", mode))
}

// plainEnv is the Env of the modes that have no run: no record is kept.
func (o *Orchestrator) plainEnv() Env {
	return Env{
		Run: Run{Databases: o.d.Databases}, Ledger: noLedger{}, Log: o.d.Log, Clock: o.d.Clock,
		Bounds: o.d.Bounds, ProveFence: func(context.Context) error { return nil },
	}
}

// fresh: no history. The migrations and the conversion run in place on the
// empty database, and that is all.
func (o *Orchestrator) fresh(ctx context.Context) error {
	env := o.plainEnv()
	// The setting of the public project names the first project (FreshInstall):
	// its check comes before anything is written.
	named, _ := o.d.Settings.(FreshInstall)
	if named != nil {
		if err := named.CheckFresh(ctx, env); err != nil {
			return exit(ExitCode(err), fmt.Errorf("fresh install, settings: %w", err))
		}
	}
	// The marker comes before the first migration. A start that is stopped after
	// the migrations and before the end of the conversion is then still a fresh
	// installation on the next start, not an old database (issue 4692).
	marker, _ := o.d.Mode.(FreshMarker)
	resume := false
	if marker != nil {
		if err := marker.MarkFresh(ctx); err != nil {
			return exit(ExitCode(err), fmt.Errorf("fresh install, mark the database: %w", err))
		}
		var err error
		if resume, err = marker.ConversionStarted(ctx); err != nil {
			return exit(ExitCode(err), fmt.Errorf("fresh install, read the conversion record: %w", err))
		}
	}
	if resume {
		// The conversion only starts after the migrations and the naming of the
		// first project finished, so a resumed one does not repeat them.
		o.d.Log.InfoContext(ctx, "fresh install: the conversion was started before; it goes on")
	} else {
		if err := o.d.Converter.Migrate(ctx, env, InPlace); err != nil {
			return exit(ExitCode(err), fmt.Errorf("fresh install, migrate: %w", err))
		}
		if named != nil {
			if err := named.NameFirstProject(ctx, env); err != nil {
				return exit(ExitCode(err), fmt.Errorf("fresh install, name the first project: %w", err))
			}
		}
	}
	if err := o.d.Converter.Convert(ctx, env, InPlace); err != nil {
		return exit(ExitCode(err), fmt.Errorf("fresh install, convert: %w", err))
	}
	if named != nil {
		if err := named.SettleFresh(ctx, env); err != nil {
			return exit(ExitCode(err), fmt.Errorf("fresh install, settings: %w", err))
		}
	}
	o.d.Log.InfoContext(ctx, "fresh install: the database is created with GUIDs; no window was needed")
	return nil
}

// converted: the ordinary migrations on the database. It needs no admin DSN and
// no Kubernetes right.
func (o *Orchestrator) converted(ctx context.Context) error {
	if err := o.d.Converter.Migrate(ctx, o.plainEnv(), InPlace); err != nil {
		return exit(ExitCode(err), fmt.Errorf("converted database, migrate: %w", err))
	}
	o.d.Log.InfoContext(ctx, "the database is converted already: the ordinary migrations ran")
	return nil
}

// noLedger is the ledger of the modes that keep no record.
type noLedger struct{}

// ErrNoLedger is the error of a part that saves a value where no run exists.
var ErrNoLedger = errors.New("upgrade: no run record exists in this mode")

func (noLedger) SaveOnce(context.Context, Scope, string, string, []byte) ([]byte, error) {
	return nil, ErrNoLedger
}

func (noLedger) Saved(context.Context, Scope, string) (map[string][]byte, error) {
	return nil, ErrNoLedger
}
