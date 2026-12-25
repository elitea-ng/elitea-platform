// Package inventoryrefresh is the outbound poller that keeps an Inventory
// graph on the head of its branch (#4213, setting #4214, epic #4209).
//
// An Inventory source whose `source_configs` entry says `auto_refresh: true`
// is polled outbound (a conditional GitHub read of the branch head, the
// per-credential rate budget of the CI poller). When the head is not the
// commit the graph was last indexed at, ONE `run_ingestion` is admitted
// through the route the web app uses, as a person, with every gate of that
// route (project permission, the invoke permission, the credential the source
// resolves for that person) read again at each run. Nothing here is a second
// way to start an ingestion.
//
// Default off, per source, and nothing turns it on: the cost of the first
// build and of a delta is measured by #4215 before an operator does.
//
// ONE RUN PER SOURCE. The Inventory engine takes one lease per graph, so two
// admissions race to one run whatever this package does; this package adds
// the durable state (the head and ETag last seen, the run it admitted, the
// time of its last admission) so a poll is skipped, a deferred admission is
// not lost, and a server that stops between "admitted" and "recorded" is
// caught by the indexed-commit check of the next pass.
package inventoryrefresh

import (
	"context"
	"errors"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
)

// The job on elitea-main's platform scheduler.
const (
	JobID          = "inventory.refresh.poll.v1"
	JobRevision    = "inventory-refresh-poll-r1"
	JobCadence     = "* * * * *"
	JobTimeout     = 50 * time.Second
	JobDescription = "Polls GitHub, outbound only, for the Inventory sources that follow their branch, and admits one ingestion when the branch moved."
)

// Limits, all constants of this build.
const (
	// SourcesPerPass bounds the sources one pass works on; the rest stay due.
	// A pass claims them round the projects (one source of each project
	// before a second of any), so one project cannot delay the others.
	SourcesPerPass = 16
	// MaxSourcesPerProject bounds the sources one project may have switched
	// on. A project over it has its first ones (by toolkit, then source id)
	// followed; the rest wait for room. With a pass every minute and a poll
	// of a source every PollEvery, one deployment follows about
	// SourcesPerPass * PollEvery/1m = 80 sources at their poll rate.
	MaxSourcesPerProject = 20
	// NoteEvery is how often the toolkit's row is told the time of the last
	// check when the decision did not change.
	NoteEvery = 30 * time.Minute
	// StuckAfter is how long a graph may stay "running" before the source
	// shows that a run is stuck. The engine has no deadline on a run, so a
	// hung run would otherwise hold the graph and the source silently.
	StuckAfter = 12 * time.Hour
	// ScanEvery is how often a scan of the projects for sources that were
	// switched on starts. A scan keeps a cursor, so it goes on from where the
	// last pass stopped (also past a project that failed) and ends when it
	// has been round every project. A source switched OFF is not waited for:
	// it is read again before every poll.
	ScanEvery = 5 * time.Minute
	// ScanProjectsPerPage bounds one page of a scan.
	ScanProjectsPerPage = 128
	// PollEvery is how often a source's branch head is read. The read is
	// conditional, and a 304 costs none of the credential's rate limit.
	PollEvery = 5 * time.Minute
	// RunWatchEvery is how often a run this poller admitted is looked at.
	RunWatchEvery = time.Minute
	// ClaimLease keeps a claimed source from a second replica's pass; a
	// server that stops mid-pass gives the source back when it ends.
	ClaimLease = 2 * time.Minute
	// DefaultMinInterval, MinMinInterval and MaxMinInterval bound the minimum
	// time between two admitted runs of one source (a setting per source).
	DefaultMinInterval = 60 * time.Minute
	MinMinInterval     = 15 * time.Minute
	MaxMinInterval     = 24 * time.Hour
	// MaxAttempts is how many runs of one head are admitted before the
	// poller waits for the branch to move again.
	MaxAttempts = 3
	// sourceTimeout bounds the work of one source inside a pass.
	sourceTimeout = 20 * time.Second
)

// The reasons a source shows (registered fault codes), and the one word of a
// source that is simply up to date.
const (
	OutcomeUpToDate = "up_to_date"
	OutcomeRunning  = "running"
	OutcomeAdmitted = "admitted"
	// OutcomeOff: auto-refresh is switched off. The row is kept, so the
	// minimum interval and the attempts per commit survive switching it off
	// and on.
	OutcomeOff = "off"
)

// Reason is a registered refusal the sources page shows.
type Reason = faults.Code

var (
	ErrToolkitNotFound = errors.New("inventory refresh: the source toolkit is gone")
	// ErrCredentialUnavailable: the credential does not resolve for the person.
	ErrCredentialUnavailable = errors.New("inventory refresh: the source credential is not usable by the person")
	// ErrActorLostAccess: the route refused the person (inactive, no project
	// access, no permission to run Inventory).
	ErrActorLostAccess = errors.New("inventory refresh: the person may no longer run Inventory here")
	// ErrHostNotAllowed: the deployment's fail-closed Inventory git allowlist
	// (or its source types) refuses the source. Checked before the
	// credential is read.
	ErrHostNotAllowed = errors.New("inventory refresh: the repository host is not allowed here")
	// ErrSourceChanged: the source toolkit reads from somewhere else than it
	// did when a person switched refresh on.
	ErrNotConfirmed = errors.New("inventory refresh: the source entry changed after refresh was confirmed")
	// ErrSourceChanged: see below.
	ErrSourceChanged = errors.New("inventory refresh: the source toolkit changed after refresh was confirmed")
	// ErrBusy: the engine holds the graph's lease for another run.
	ErrBusy = errors.New("inventory refresh: another ingestion of this toolkit is running")
	// ErrUnavailable is any failure that is not an answer: retried later.
	ErrUnavailable = errors.New("inventory refresh: the call could not be completed")
)

// Key names one source of one Inventory toolkit.
type Key struct {
	ProjectID objectids.ProjectID
	// ToolkitID is the Inventory toolkit; SourceID is the toolkit it reads from.
	ToolkitID objectids.ToolkitID
	SourceID  objectids.ToolkitID
}

// Source is what the Inventory toolkit says now about one source.
type Source struct {
	Key Key
	// Enabled is `auto_refresh` of the source's `source_configs` entry.
	Enabled bool
	// ActorUserID is the person the refresh runs as: the person who switched
	// it on, as the server recorded it on the toolkit's write path
	// (inventory_refresh_grants). Never a field of the settings, which a
	// client writes. 0 when nobody confirmed the source as it is now.
	ActorUserID objectids.UserID
	// Confirmed: a person's confirmation is recorded and the scope it was
	// given for (branch, patterns, interval, the switch) is the scope now.
	Confirmed bool
	// ScopeHash is the digest of the source's entry as the person confirmed
	// it; the facade compares it with the entry it reads for the run.
	ScopeHash string
	// Fingerprint is what the source toolkit read when the person confirmed.
	Fingerprint string
	// Branch is the source's configured branch, "" for the source toolkit's
	// own.
	Branch      string
	MinInterval time.Duration
	// Settings are the Inventory toolkit's settings, as the web app sends
	// them with a run.
	Settings map[string]any
}

// ScanClaim is what a replica got of the scan.
type ScanClaim struct {
	Due bool
	// Cursor is the project the scan goes on after; 0 starts a round.
	Cursor objectids.ProjectID
}

// State is the durable record of one source (inventory_refresh_sources).
type State struct {
	Key Key
	// ETag and HeadSHA are the last branch head read and the ETag it came with.
	ETag    string
	HeadSHA string
	// Pending: the head differs from the indexed commit as far as the poller
	// knows, so an admission is still owed (it may be deferred).
	Pending bool
	// BlockedHead is a head a refusal was recorded for (a run above the size
	// threshold, or MaxAttempts runs that failed): not run again until the
	// branch moves.
	BlockedHead string
	// InvocationID is the run this poller admitted and has not seen end.
	InvocationID string
	AdmittedHead string
	AdmittedAt   time.Time
	Attempts     int
	NextPollAt   time.Time
	LastPolledAt time.Time
	// Outcome is a registered fault code, or one of the Outcome words.
	Outcome   string
	OutcomeAt time.Time
	// BusySince is when the graph was first seen held by a run, 0 when free.
	BusySince time.Time
	// NotedAt is when the toolkit's row was last told the decision.
	NotedAt time.Time
	// Charged is the polls of this pass to add to the credential's budget;
	// not stored.
	Charged int
	Budget  externalwait.Budget
	// CredentialKey names the budget; not stored.
	CredentialKey string
}

// Catalog reads the Inventory toolkits, which live in the tenant schemas.
type Catalog interface {
	// Projects lists project ids after one, in order.
	Projects(ctx context.Context, after objectids.ProjectID, limit int) ([]objectids.ProjectID, error)
	// Enabled lists the sources of one project whose auto_refresh is on.
	Enabled(ctx context.Context, project objectids.ProjectID) ([]Key, error)
	// Source reads one source's toolkit entry now.
	Source(ctx context.Context, key Key) (Source, bool, error)
	// Note writes the outcome a source's row shows (`auto_refresh_reason`,
	// `auto_refresh_checked_at`) into the Inventory toolkit's settings, as one
	// targeted update that touches no other key.
	Note(ctx context.Context, key Key, outcome string, at time.Time) error
}

// Store is the durable side (repos.InventoryRefreshRepository).
type Store interface {
	// ScanDue claims the scan for this replica when it is due or goes on, and
	// answers the project it stopped after.
	ScanDue(ctx context.Context, now time.Time, every time.Duration) (ScanClaim, error)
	// ScanAdvance records where the scan got to, and ends the round when
	// finished.
	ScanAdvance(ctx context.Context, cursor objectids.ProjectID, finished bool) error
	// Ensure creates the rows of keys that have none, due now.
	Ensure(ctx context.Context, keys []Key, now time.Time) error
	// Claim claims due rows with a lease, round the projects.
	Claim(ctx context.Context, now time.Time, limit int, lease time.Duration) ([]State, error)
	// Save writes the state, merges its budget and releases the lease.
	Save(ctx context.Context, state State) error
	// Delete drops a source's row (the source or its toolkit is gone).
	Delete(ctx context.Context, key Key) error
	// ReadBudget reads one credential's shared rate budget, fresh.
	ReadBudget(ctx context.Context, credentialKey string) (externalwait.Budget, error)
}

// SourceToolkit is a source toolkit resolved for the person.
type SourceToolkit struct {
	// Type is the toolkit type; only "github" is followed.
	Type string
	// ActiveBranch and BaseBranch are the toolkit's own, "" when it has none.
	ActiveBranch string
	BaseBranch   string
	Source       githubci.Source
}

// Toolkits resolves a source toolkit and its credential for the person, with
// the rules a run that person starts follows.
type Toolkits interface {
	// Toolkit answers ErrToolkitNotFound, ErrHostNotAllowed, ErrSourceChanged, ErrCredentialUnavailable,
	// githubci.ErrCredentialUnsupported or githubci.ErrInvalid; anything else
	// is a failure to try again.
	// fingerprint is what the source toolkit read when the person confirmed.
	Toolkit(ctx context.Context, key Key, actorUserID objectids.UserID, fingerprint string) (SourceToolkit, error)
}

// GitHub opens one poll's session.
type GitHub interface {
	Open(ctx context.Context, projectID objectids.ProjectID, source githubci.Source, repository string) (Session, error)
}

// Session is one poll's read (githubci.Session).
type Session interface {
	Head(ctx context.Context, ref, etag string) (string, githubci.Answer, error)
	Close()
}

// IndexStatus is what the graph says about one source.
type IndexStatus struct {
	// Commit is the commit of the last completed run, "" when none.
	Commit  string
	Running bool
}

// Run is what an admitted invocation is now.
type Run struct {
	Terminal bool
	OK       bool
	// Busy: refused because another run of the toolkit holds the graph.
	Busy bool
	// NeedsConfirmation: refused because the run is above the size threshold.
	NeedsConfirmation bool
}

// Inventory is the route the web app uses, called in this process as a
// person (auth.ContextWithInProcessPrincipal): every gate of the route runs.
type Inventory interface {
	Status(ctx context.Context, source Source) (IndexStatus, error)
	Admit(ctx context.Context, source Source) (string, error)
	Poll(ctx context.Context, source Source, invocationID string) (Run, error)
}
