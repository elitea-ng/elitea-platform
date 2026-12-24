package securitysignal

// Ingest (ADR-0058 decision 4, story E0.4a, issue #2328).
//
// Every producer ends at one door: Ingester.Ingest for a direct call inside
// the caller's transaction, and Ingester.IngestBatch for the drain loops.
// Ingest checks a signal against the registry (type, disposition, severity),
// decides which partition owns it, resolves the run's release and
// conversation from its execution id, replaces every person by a subject
// surrogate, builds the keyed digests with the deployment key and appends
// through the ledger. It is idempotent on the event id.
//
// Which project owns a signal (ADR-0058 decision 4):
//   - the project whose control fired (Input.ProjectID), never the actor's
//     project; an actor from another project appears there only as a
//     surrogate, and no user id is ever written to any partition;
//   - the platform partition (project 0) for a signal with no project (a
//     failed sign-in), a derived signal that spans projects
//     (Input.SpansProjects) and every platform.* signal.
//
// A person pending erasure (policy decided by the owner on 2026-12-02 for
// #2328, reversible): SurrogateFor refuses a deleted user whose mapping is
// kept only for a legal hold (ErrSubjectErasurePending), and that mapping
// serves the hold and nothing else (ADR-0058 decision 7). A new signal that
// names such a person is stored, never dropped, but with the person
// withheld: the actor becomes {type: unknown, id: erased-subject} with its
// role kept, provenance.author is left empty, and the dedup key is built with
// no subject. The signal stays in its owning partition and never links to the
// held person. It is counted with the result "subject_withheld".
//
// A missing deployment key (ErrNoDigestKey) rejects the signal before any
// write, counted with the reason "key_missing": ADR-0058 "Key bootstrap"
// turns the feature off while the key is missing. The drops of one episode
// are raised as one platform.signal_dropped (RaiseDroppedSignals,
// dropped.go, E0.14a).
//
// A request or a run never fails because of ingest: a caller counts and drops
// the error. Every error leaves the caller's transaction usable, because the
// writes run under a savepoint that is rolled back on failure.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel/metric"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
)

// Attribution values of signal.attribution.
const (
	AttributionResolved   = "resolved"
	AttributionUnresolved = "unresolved"
	AttributionStaleLease = "stale_lease"
	AttributionReconciled = "reconciled"
)

// Origins of signal.origin.
const (
	OriginServer         = "server"
	OriginClient         = "client"
	OriginClientAttested = "client_attested"
)

// WithheldActorID is the actor id of a signal whose person is pending
// erasure: a fixed reference with no link to the person.
const WithheldActorID = "erased-subject"

// maxLabels bounds signal.labels (the label grammar is Name, grammar.go);
// maxFolded bounds signal.folded.
const (
	maxLabels = 16
	maxFolded = 20
)

// ErrRejected marks every refusal of a signal by ingest; the specific cause
// (ErrUnknownType, ErrUnknownDisposition, ErrUnknownSeverity, ErrNoDigestKey,
// ErrInvalidEntry, ...) is joined to it, so errors.Is matches both.
var ErrRejected = errors.New("security signal rejected")

// ErrUnknownSeverity refuses a severity that is neither the registry value
// nor the deployment's override for the event.
var ErrUnknownSeverity = errors.New("security signal severity is neither the registry value nor an override")

// ErrUnknownDetector refuses a detector the registry has not declared
// (ADR-0058 decision 1: confidence is declared per detector, never a runtime
// default).
var ErrUnknownDetector = errors.New("security signal detector is not declared")

// RejectError is a refusal: Reason is a bounded label for the counter.
type RejectError struct {
	Reason string
	Err    error
}

func (e *RejectError) Error() string {
	return fmt.Sprintf("%s (%s): %v", ErrRejected, e.Reason, e.Err)
}

// Unwrap gives errors.Is both ErrRejected and the cause.
func (e *RejectError) Unwrap() []error { return []error{ErrRejected, e.Err} }

func reject(reason string, err error) error { return &RejectError{Reason: reason, Err: err} }

// InputActor is who the signal is about, as the producer knows it. A person
// (type user or principal) is named by UserID only; ingest replaces it by
// the surrogate. Any other type is named by ID (an agent's application id, a
// system reference such as "scheduler"; never a number for system or
// unknown, never an email).
type InputActor struct {
	Type   string
	UserID int64
	ID     string
	// Role is "subject", "affected" or empty.
	Role string
}

// InputProvenance is where the content came from. AuthorUserID is replaced
// by the author's surrogate. A digest is either made by the producer with
// its own key (Digest, the gateway's content key) or made here from Content
// with the deployment key; Content is never stored.
//
// SourceRecordID is the source record id of the envelope header (the
// attachment, skill version or message row, a decimal row id of the owning
// project's tenant schema). On a signal with origin server ingest resolves
// it to the author from Main's own records (author.go): the resolved author
// replaces AuthorUserID and decides SelfSupplied, and a record Main does not
// know leaves both empty. It is never stored. On any other origin the
// provenance is claimed: the record is not resolved, and AuthorUserID and
// SelfSupplied are dropped.
type InputProvenance struct {
	Kind           string
	Toolkit        string
	MCPServer      string
	DocumentID     string
	URLHost        string
	SourceRecordID string
	AuthorUserID   int64
	SelfSupplied   *bool
	Digest         string
	Content        []byte
	Claimed        *bool
}

// InputEvidence is a whole stored artifact: its keyed digest (Digest, or
// made here from Content) and its reference.
type InputEvidence struct {
	Digest  string
	Content []byte
	Ref     string
}

// Summary carries the coalescing fields of a summary signal (E0.5a).
type Summary struct {
	Count     int64
	FirstSeen time.Time
	LastSeen  time.Time
	Folded    []string
}

// Input is one signal as a producer reports it.
type Input struct {
	// crossTenant is the check the buffer's drain makes before an
	// access.cross_tenant candidate is ingested (cross_tenant_signals.go);
	// nil for every other signal. Never stored.
	crossTenant *crossTenantCheck

	// EventID is the producer's event id (a uuid); redelivery of the same id
	// is harmless.
	EventID string
	Time    time.Time
	// ProjectID is the project whose control fired; 0 when there is none.
	ProjectID objectids.ProjectID
	// SpansProjects marks a derived signal over several projects.
	SpansProjects bool
	Actor         InputActor
	// Target is the agent; its release is filled from the execution. A
	// producer never names a person here: a person target is TargetUserID.
	Target *Target
	// TargetUserID is the account the signal is about, when that is a
	// person (the account that received a membership, ADR-0059 R1.11): a
	// user id, never stored. Ingest replaces it by the person's surrogate in
	// target {type user, id <surrogate>}, in the caller's transaction. A
	// person pending erasure is withheld: the target is left out and the
	// outcome says so; the signal is still stored. 0 when there is none; not
	// together with Target.
	TargetUserID int64
	// ExecutionID is the run (correlation.correlation_id).
	ExecutionID string
	// ConversationID is used when the execution does not name one.
	ConversationID string
	TraceID        string
	// Attribution is empty (ingest decides resolved or unresolved), or a
	// value the caller already knows (unresolved, stale_lease, reconciled),
	// which is stored and never upgraded.
	Attribution string

	Type        string
	Disposition Disposition
	// AttributeValue is the value of the type's severity attribute, if any.
	AttributeValue string
	// Severity, when set, must be the registry value or the override; the
	// stored severity is always the effective one (override, else registry).
	Severity   Severity
	Detector   *SignalDetector
	Provenance *InputProvenance
	Locator    *SignalLocator
	Labels     []string
	// Origin is server (the default), client or client_attested.
	Origin   string
	Evidence *InputEvidence
	// AccountIdentifier is the identifier a sign-in attempt named (an
	// email), for an actor ingest does not know (type unknown). It is never
	// stored: when it matches exactly one existing account the actor becomes
	// that person (their surrogate); otherwise it is dropped and counted
	// (FieldAccount), and the signal names no account.
	AccountIdentifier string
	// AccountIsTarget makes a matched AccountIdentifier the person target
	// (the affected account, target {type user, id <surrogate>}) instead
	// of the actor: a failed sign-in that typed a known login names the
	// person it was ABOUT, who did not act (anyone can type their login).
	// The actor stays unknown and the client key identifies the caller, so
	// a flood naming one person never reads as that person acting.
	AccountIsTarget bool
	// ClientKey is the client key: the trusted-proxy-resolved client
	// address for IPv4 and its /64 for IPv6 (browserauth.AttemptClientKey).
	// It is chained as a keyed digest, and kept in clear in the side column
	// for an access.* signal only, with or without a person; erasure nulls
	// it on the person's rows (Delete). It is never logged.
	ClientKey string
	// Summary marks a summary signal of a closed window (the sweeper,
	// E0.5b): it is never coalesced and the rule counters do not see it.
	Summary *Summary
	// API is the route template or the operation the refused call named
	// (signal.api): the Name grammar; a value that fails is dropped and
	// counted (FieldAPI).
	API string
	// SourceService is the calling workload of an internal call
	// (signal.src_endpoint.svc_name), one of SourceServices; any other value
	// is dropped and counted (FieldSourceService), never stored.
	SourceService string
	// NoticeReference is the blocked notice's support reference (E6.8,
	// reference.go): 16 random bytes as 32 lower-case hex characters
	// (NewReference), never the event id. It resolves to the ledger row, or
	// to the window when the signal is folded (ResolveReference). Empty
	// when the producer minted none: ingest then mints one for a refusal of
	// a notice type (NoticeKindOf). It is stored only in
	// security_signal_references, never on the row or in the export.
	NoticeReference string
	// referenceMinted is set when ingest minted NoticeReference (no person
	// was shown it): a folded signal then stores it only while its window
	// has no reference, so a flood adds at most one row per window
	// (writeFoldedReference).
	referenceMinted bool

	// gatewayAPI is set by DecodeGatewaySignal only (gateway_wire.go): API
	// holds a route template of the gateway's router
	// (guardrailoutcome.GatewayRoutes), which Main's own route table does
	// not hold.
	gatewayAPI bool

	// derived is set by WriteDerived only (derived.go): a producer cannot
	// name a surrogate or skip the rule counters.
	derived *derivedFacts
	// summaryOf is set by the window sweeper only (sweeper.go): the summary
	// repeats the facts of the window's first ledger row, which hold
	// surrogates and keyed digests already.
	summaryOf *summaryFacts
	// fallback is set by RaiseDroppedSignals only (dropped.go): the reason
	// of a dropped episode, whose raise gets an unkeyed dedup marker while
	// the deployment key is missing.
	fallback string
	// aggregated is set by the pre-authentication aggregation table
	// (preauth.go), the gateway decoder for a folded refusal (gateway_wire.go,
	// ADR-0058 E1.20b) and reconcile for the refused rows of one fold bucket
	// (reconcile.go): the entry stands for count equal signals, written as
	// signal.count, first_seen and last_seen when count is above 1. A
	// producer of Main cannot claim a count.
	aggregated *aggregate
	// preAuth is set by the request-path buffer only (Buffer.Offer with
	// BudgetPreAuth): the ledger row caps apply to it (rowcap.go).
	preAuth bool
	// producer is the workload that sent the signal when it is not Main:
	// set by DecodeGatewaySignal only ("gateway"). The component label of
	// the signal counter (metrics_export.go); never stored.
	producer string
	// authorClaim is set by the gateway decoder only (gateway_wire.go): a
	// server content.jailbreak whose type rests on the envelope's
	// author_is_actor mark (found_in:self_supplied and not the typed turn;
	// ADR-0058 E1.18b, #2652). Ingest verifies it against the source record
	// (author_claim.go) before anything reads the type.
	authorClaim bool
}

// SeverityOverrides gives the deployment's and the project's severity
// overrides (ADR-0058 decision 2; the store is decision 8's). ok false means
// no override.
type SeverityOverrides interface {
	SeverityOverride(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, signalType string, disposition Disposition, value string) (severity Severity, ok bool, err error)
}

// CachedSeverityOverrides is an optional SeverityOverrides that answers
// from memory: hit false means the caller reads through SeverityOverride.
type CachedSeverityOverrides interface {
	CachedSeverityOverride(projectID objectids.ProjectID, signalType string, disposition Disposition, value string) (severity Severity, ok, hit bool)
}

// SectionSettings is an optional SeverityOverrides that also answers the
// security_signals section keys ingest applies besides the severities
// (ADR-0058 decision 8, E0.15a #2561): the categories switched off and the
// coalescing window. Its answer comes from the same read as the override
// set, so a signal sees one version of the section.
type SectionSettings interface {
	// RecordingSettings answers the held section; held false when no set
	// was ever read (then nothing is switched off and the window is the
	// registry's).
	RecordingSettings() (settings RecordingSettings, held bool)
}

// RecordingSettings is what ingest applies of the section.
type RecordingSettings struct {
	// DisabledCategories are the categories the section switched off. A
	// floor type is recorded whatever this says.
	DisabledCategories []string
	// Window is the coalescing window of a type that sets none; 0 is
	// DefaultWindow. A value outside the section bounds is ignored.
	Window time.Duration
}

// ReasonCategoryDisabled is the refusal reason of a signal whose category
// the section switched off. The switch-off itself raised
// platform.control_disabled (category_disabled).
const ReasonCategoryDisabled = "category_disabled"

// ErrCategoryDisabled is the cause of a ReasonCategoryDisabled refusal.
var ErrCategoryDisabled = errors.New("the signal's category is switched off in the security_signals section")

// ReasonStoreDisabled is the refusal reason of a non-floor signal while the
// store switch (main.securitySignals.enabled, ELITEA_SECURITY_SIGNALS_ENABLED)
// is off. Turning the switch off raised platform.control_disabled
// (store_disabled) at the start that saw it (boot_digest.go).
const ReasonStoreDisabled = "store_disabled"

// ErrStoreDisabled is the cause of a ReasonStoreDisabled refusal.
var ErrStoreDisabled = errors.New("the security signal store is switched off (main.securitySignals.enabled is false)")

// sectionWindow is w when it is inside the section bounds, else 0.
func sectionWindow(w time.Duration) time.Duration {
	if w < MinCoalescingWindowSeconds*time.Second || w > MaxCoalescingWindowSeconds*time.Second {
		return 0
	}
	return w
}

// ErrSeverityOverridesUnavailable reports that no override set was ever
// read (signalconfig.SeverityOverrideCache before its first good read).
var ErrSeverityOverridesUnavailable = errors.New("security signal severity overrides are not available")

// ReasonSeverityOverrides is the refusal reason of a signal ingested while
// the severity overrides were never read, on the ingest counter.
const ReasonSeverityOverrides = "severity_overrides"

// IngesterConfig builds an Ingester.
type IngesterConfig struct {
	// Registry defaults to Builtin().
	Registry *Registry
	// Keys is the deployment key source (E0.14). Nil means no key: every
	// signal is rejected with ErrNoDigestKey.
	Keys KeySource
	// Overrides may be nil: registry severities only.
	Overrides SeverityOverrides
	// Meter may be nil for the global meter.
	Meter  metric.Meter
	Logger *slog.Logger
	// Counters is the rule counter hook (E1.14); nil means none.
	Counters RuleCounters
	// Now is the ingest clock that picks a signal's coalescing window;
	// nil means time.Now. Tests set it.
	Now func() time.Time
	// EpochNow replaces the database clock in epoch rotation (epoch.go),
	// compared with the first row's recorded_at of the partition's open
	// epoch; nil, the production default, uses the database clock. Separate
	// from Now so a test that moves the window clock does not rotate epochs.
	EpochNow func() time.Time
	// Signer signs the epoch link written at a rotation (E0.7b); nil writes
	// every link unsigned (counted, never a refusal). keys.Set implements it.
	Signer LinkSigner
	// Authors resolves source records to authors, by provenance kind; nil
	// means BuiltinAuthorResolvers().
	Authors map[string]AuthorResolver
	// Accounts resolves an account identifier; nil means
	// BuiltinAccountResolver().
	Accounts AccountResolver
	// Metrics are the signal metrics Main serves (E0.11a); nil builds a
	// set for Registry. The buffer and the gateway drain built over this
	// ingester count into the same set (Metrics()).
	Metrics *SignalMetrics
	// RowCaps are the ledger row caps of pre-authentication signals
	// (rowcap.go); the zero value is the defaults.
	RowCaps RowCaps
	// ContactMail queues the security contact mail of every new floor-type
	// ledger row (contact_mail.go, E0.15b): set when
	// main.securitySignals.securityContact names an address.
	ContactMail bool
	// StoreDisabled is the store switch turned off
	// (main.securitySignals.enabled: false; ADR-0058 decisions 2 and 8):
	// every signal that is not a floor type is refused before any read or
	// write, counted with ReasonStoreDisabled. A floor type is recorded,
	// and mailed to the security contact, as with the switch on. The zero
	// value records every signal.
	StoreDisabled bool
}

// Ingester is the one door into the ledger.
type Ingester struct {
	registry  *Registry
	keys      KeySource
	overrides SeverityOverrides
	appender  *Appender
	metrics   ingestMetrics
	logger    *slog.Logger
	counters  RuleCounters
	now       func() time.Time
	authors   map[string]AuthorResolver
	accounts  AccountResolver
	drops     fieldDropMetrics
	// dropped counts the derived signals a database failure lost
	// (elitea_security_signals_dropped_total, reason ingest_error).
	dropped droppedCounter
	// lost is the episode of signals dropped for a missing deployment key
	// (dropped.go).
	lost lostEpisode
	// routes is the router's route table (SetRoutes): the only route
	// templates signal.api may hold. Nil until set: every route is dropped.
	routes atomic.Pointer[RouteTable]
	// signals is the exported signal metrics (metrics_export.go).
	signals *SignalMetrics
	// caps are the ledger row caps of pre-authentication signals
	// (rowcap.go).
	caps *rowCapper
	// contactMail: IngesterConfig.ContactMail.
	contactMail bool
	// storeDisabled: IngesterConfig.StoreDisabled.
	storeDisabled bool
	// feed is the live feed (SetFeed, feed.go): nil offers nothing.
	feed atomic.Pointer[Feed]
}

// SetRoutes gives ingest the route table of the router Main serves, built
// once at start-up (NewRouteTable). A signal.api that starts with "/" is a
// route template and is kept only when the table holds it (ADR-0058
// decision 7, "a route template from the router's own table"); before the
// table is set, every route is dropped and counted.
func (i *Ingester) SetRoutes(t *RouteTable) {
	if i != nil {
		i.routes.Store(t)
	}
}

// NewIngester builds the ingester.
func NewIngester(cfg IngesterConfig) *Ingester {
	if cfg.Registry == nil {
		cfg.Registry = Builtin()
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Authors == nil {
		cfg.Authors = BuiltinAuthorResolvers()
	}
	if cfg.Accounts == nil {
		cfg.Accounts = BuiltinAccountResolver()
	}
	if cfg.Metrics == nil {
		cfg.Metrics = NewSignalMetrics(cfg.Registry)
	}
	return &Ingester{
		signals:  cfg.Metrics,
		registry: cfg.Registry, keys: cfg.Keys, overrides: cfg.Overrides,
		appender: NewAppenderWith(AppenderConfig{Meter: cfg.Meter, Now: cfg.EpochNow, Signer: cfg.Signer}), metrics: newIngestMetrics(cfg.Meter), logger: cfg.Logger,
		counters: cfg.Counters, now: cfg.Now, authors: cfg.Authors, accounts: cfg.Accounts,
		drops: newFieldDropMetrics(cfg.Meter), dropped: newDroppedCounter(cfg.Meter),
		caps: newRowCapper(cfg.RowCaps), contactMail: cfg.ContactMail, storeDisabled: cfg.StoreDisabled,
	}
}

// Metrics are the signal metrics this ingester counts into; the composition
// root serves them on the metrics listener.
func (i *Ingester) Metrics() *SignalMetrics {
	if i == nil {
		return nil
	}
	return i.signals
}

// DigestKeyReady reports whether the deployment key is held: without it
// every signal is refused with ReasonKeyMissing, so the gateway drain
// pauses instead of offering signals (E1.8, #2349). It writes nothing and
// counts nothing.
func (i *Ingester) DigestKeyReady() bool {
	_, err := currentDigestKey(i.keys)
	return err == nil
}

// Results of the ingest counter.
const (
	resultIngested        = "ingested"
	resultSubjectWithheld = "subject_withheld"
	resultDuplicate       = "duplicate"
	resultCoalesced       = "coalesced"
	resultCapped          = "capped"
	resultRejected        = "rejected"
	resultFailed          = "failed"
)

// Outcome says what one ingest did.
type Outcome struct {
	// Duplicate: the event id was already stored; Row is the stored row.
	// With Coalesced, the signal was already folded into WindowID (a
	// redelivery) and Row is empty.
	Duplicate bool
	// Withheld: a person pending erasure was withheld from the signal.
	Withheld bool
	// Coalesced: the signal was folded into the open window WindowID and
	// wrote no ledger row; Row is empty.
	Coalesced bool
	// Capped: a pre-authentication signal the ledger row cap refused
	// (rowcap.go): the reason (RowCapKey, RowCapPrefix). It wrote no row
	// and no window; the rule counters saw it and the counters count it.
	Capped string
	// WindowID is the window the signal opened (a first row) or was folded
	// into; 0 for a summary signal and for a late signal of a closed window.
	WindowID int64
	// Dropped lists the values ingest dropped because they failed their
	// grammar or matched no account (field and reason, never the value).
	// Empty for a duplicate.
	Dropped []FieldDrop
}

// Ingest stores one signal inside the caller's transaction and returns its
// row. The transaction must be READ COMMITTED (the default): SurrogateFor and
// the duplicate-race re-read need each statement to see what other
// transactions committed; under REPEATABLE READ or SERIALIZABLE a concurrent
// redelivery fails with ErrAppendFailed instead of returning the stored row. A second
// ingest of an event id returns the first row and writes nothing. On error
// nothing is written and the transaction is still usable.
func (i *Ingester) Ingest(ctx context.Context, tx pgx.Tx, in Input) (Row, error) {
	row, _, err := i.IngestWithOutcome(ctx, tx, in)
	return row, err
}

// IngestWithOutcome is Ingest that also says whether the row was a
// duplicate or had its person withheld.
func (i *Ingester) IngestWithOutcome(ctx context.Context, tx pgx.Tx, in Input) (Row, Outcome, error) {
	p, err := i.prepare(ctx, tx, in)
	if err != nil {
		i.countErr(ctx, err)
		return Row{}, Outcome{}, err
	}
	row, out, err := i.store(ctx, tx, p)
	if err != nil {
		i.countErr(ctx, err)
		return Row{}, Outcome{}, err
	}
	i.countOutcome(ctx, p, out)
	i.offerFeed(p, row, out)
	return row, out, nil
}

// BatchResult is the result of one input of a batch.
type BatchResult struct {
	Row     Row
	Outcome Outcome
	// Err is the refusal of this input (ErrRejected); nothing of it is
	// written.
	Err error
}

// IngestBatch stores several signals in the caller's transaction (READ
// COMMITTED, as for Ingest), for the drain loops. A refused input gets its own Err and does not stop the
// others. The returned error is a database failure: then nothing of the
// batch is written. The new rows are appended with AppendAll, which locks
// the partitions in ascending order.
func (i *Ingester) IngestBatch(ctx context.Context, tx pgx.Tx, inputs []Input) ([]BatchResult, error) {
	results := make([]BatchResult, len(inputs))
	if tx == nil {
		return nil, ErrNoTransaction
	}
	var ready []int
	prepared := make([]prepared, len(inputs))
	for n, in := range inputs {
		p, err := i.prepare(ctx, tx, in)
		if err != nil {
			if !errors.Is(err, ErrRejected) {
				// Count what this batch was offered before failing it.
				i.countErrN(ctx, err, weight(in))
				for m, r := range results[:n] {
					if r.Err != nil {
						i.countErrN(ctx, r.Err, weight(inputs[m]))
					}
				}
				return nil, err
			}
			results[n].Err = err
			continue
		}
		prepared[n] = p
		ready = append(ready, n)
	}
	if len(ready) == 0 {
		for n, r := range results {
			i.countErrN(ctx, r.Err, weight(inputs[n]))
		}
		return results, nil
	}
	rows, outs, errs, err := i.storeAll(ctx, tx, prepared, ready)
	if err != nil {
		i.countErr(ctx, err)
		return nil, err
	}
	for k, n := range ready {
		results[n].Row, results[n].Outcome, results[n].Err = rows[k], outs[k], errs[k]
	}
	for n, r := range results {
		if r.Err != nil {
			i.countErrN(ctx, r.Err, weight(inputs[n]))
		} else {
			i.countOutcome(ctx, prepared[n], r.Outcome)
			i.offerFeed(prepared[n], r.Row, r.Outcome)
		}
	}
	return results, nil
}

// prepared is an input that passed every check that needs no write.
type prepared struct {
	in              Input
	projectID       objectids.ProjectID
	severity        Severity
	defaultSeverity Severity
	confidence      Confidence
	origin          string
	// drops are the values sanitize removed.
	drops []FieldDrop
	// authorClaim is the outcome of the author claim check to count (a
	// reason of AuthorClaimReasons; "" for none), and author the author
	// it read (author_claim.go); nil when no record was read in prepare.
	authorClaim string
	author      *resolvedAuthor
	// window is the section's coalescing window for a type that sets none
	// (0: DefaultWindow).
	window time.Duration
}

// ProvenanceKindEgress is the provenance kind of an egress.* signal: the
// refused destination in url_host and nothing else (ADR-0058 E3.5b #2374,
// E3.5d #2376). The egress endpoint field planned by E3.4 (#2372) replaces
// it.
const ProvenanceKindEgress = "egress"

var (
	roles           = []string{"", "subject", "affected"}
	origins         = []string{OriginServer, OriginClient, OriginClientAttested}
	provenanceKinds = []string{"user_turn", "tool_result", "retrieval", "attachment", "skill", "participant_message", "subagent_brief", ProvenanceKindEgress}
	callerAttrib    = []string{"", AttributionResolved, AttributionUnresolved, AttributionStaleLease, AttributionReconciled}
)

// prepare runs every check that writes nothing: the store switch, the
// registry, the input's shape, the severity and the deployment key.
func (i *Ingester) prepare(ctx context.Context, tx pgx.Tx, in Input) (prepared, error) {
	if err := i.storeRefusal(in); err != nil {
		return prepared{}, err
	}
	if in.summaryOf != nil {
		return i.prepareSummary(tx, in)
	}
	// The author claim (author_claim.go), before the type is read: a
	// refused claim changes it.
	var (
		claim  string
		author *resolvedAuthor
	)
	switch {
	case in.authorClaim:
		// Before the nil-transaction case: a claim nothing can verify is
		// refused, never kept.
		in, claim, author = i.verifyAuthorClaim(ctx, tx, in)
	case tx == nil:
	case in.producer == "gateway" && in.Type == TypePromptInjection && (in.Origin == "" || in.Origin == OriginServer) &&
		in.Provenance != nil && in.Provenance.SourceRecordID != "":
		ref, failed := i.recordAuthor(ctx, tx, in)
		author = &resolvedAuthor{ref: ref, lookupFailed: failed}
		if markMissing(in, author) {
			claim = AuthorClaimMarkMissing
		}
	}
	t, ok := i.registry.Lookup(in.Type)
	if !ok {
		return prepared{}, reject("type", fmt.Errorf("%w: %s", ErrUnknownType, in.Type))
	}
	def, err := t.DefaultSeverity(in.Disposition, in.AttributeValue)
	if err != nil {
		if errors.Is(err, ErrUnknownDisposition) {
			return prepared{}, reject("disposition", err)
		}
		return prepared{}, reject("attribute", err)
	}
	if err := checkInputShape(in); err != nil {
		return prepared{}, err
	}
	route, routeDrops := i.routeOf(in.API)
	if in.gatewayAPI && guardrailoutcome.IsGatewayRoute(in.API) {
		// A gateway refusal names a route of the gateway's router, not of
		// Main's (DecodeGatewaySignal): the one list both modules test.
		route, routeDrops = in.API, nil
	}
	if route != "" || len(routeDrops) > 0 {
		in.API = ""
	}
	if in.TraceID == "" {
		// ADR-0058 E8.24: a producer that named no trace id gets the
		// request's, when ctx carries a valid span; never a made-up one.
		in.TraceID = spanTraceID(ctx)
	}
	in, drops := sanitize(in)
	if route != "" {
		in.API = route
	}
	drops = append(routeDrops, drops...)
	if in.Origin != "" && in.Origin != OriginServer && in.AccountIdentifier != "" {
		// A client never names the person a signal is about.
		in.AccountIdentifier = ""
		in.AccountIsTarget = false
		drops = append(drops, FieldDrop{Field: FieldAccount, Reason: DropUntrustedOrigin})
	}
	if in.Origin != "" && in.Origin != OriginServer && in.Provenance != nil {
		// Provenance a client gave is claimed: never resolved to an author,
		// never naming one (author.go).
		c := *in.Provenance
		claimed := true
		c.Claimed, c.SourceRecordID, c.AuthorUserID, c.SelfSupplied = &claimed, "", 0, nil
		in.Provenance = &c
	}
	var confidence Confidence
	if d := in.Detector; d != nil {
		c, ok := i.registry.Confidence(d.Component, d.Name)
		if !ok {
			return prepared{}, reject("detector", ErrUnknownDetector)
		}
		confidence = c
	}
	projectID := owningProject(in, t)
	if tx == nil {
		return prepared{}, ErrNoTransaction
	}
	// The key before the severity: a signal refused for a missing key reads
	// no override, so key_missing wins over the severity reason when both
	// apply. The key counts as back only for a signal that passes every
	// check (keyBack below).
	_, keyErr := currentDigestKey(i.keys)
	if keyErr != nil && in.fallback == "" {
		return prepared{}, reject(ReasonKeyMissing, keyErr)
	}
	effective := def
	if i.overrides != nil {
		var (
			o   Severity
			ok  bool
			hit bool
			err error
		)
		// From memory when the source holds a fresh answer: no statement.
		if cached, isCached := i.overrides.(CachedSeverityOverrides); isCached {
			o, ok, hit = cached.CachedSeverityOverride(objectids.ProjectIDFromInt64(projectID), t.Name, in.Disposition, in.AttributeValue)
		}
		if !hit {
			// Under a savepoint: a failing override read leaves the
			// caller's transaction usable.
			err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
				var err error
				o, ok, err = i.overrides.SeverityOverride(ctx, sp, objectids.ProjectIDFromInt64(projectID), t.Name, in.Disposition, in.AttributeValue)
				return err
			})
		}
		if errors.Is(err, ErrSeverityOverridesUnavailable) {
			// No override set was ever read: refused and counted, never
			// silently given the registry severity.
			return prepared{}, reject(ReasonSeverityOverrides, err)
		}
		if err != nil {
			return prepared{}, fmt.Errorf("%w: severity override: %w", ErrAppendFailed, err)
		}
		// A floor type's severity cannot be set below its registry value
		// (ADR-0058 decision 2); such an override is ignored.
		if ok && o.Valid() && (!IsFloorType(t.Name) || o.Rank() >= def.Rank()) {
			effective = o
		}
	}
	var window time.Duration
	if section, isSection := i.overrides.(SectionSettings); isSection {
		if rec, held := section.RecordingSettings(); held {
			// A floor type is never dropped by the category switch
			// (ADR-0058 decision 2): the rule is code, not configuration.
			if slices.Contains(rec.DisabledCategories, t.Category()) && !IsFloorType(t.Name) {
				return prepared{}, reject(ReasonCategoryDisabled, ErrCategoryDisabled)
			}
			window = sectionWindow(rec.Window)
		}
	}
	if in.Severity != "" && in.Severity != def && in.Severity != effective {
		return prepared{}, reject("severity", fmt.Errorf("%w: %q", ErrUnknownSeverity, in.Severity))
	}
	if keyErr == nil {
		i.lost.keyBack()
	}
	// The one form the database stores, so no statement can refuse a value
	// that the checks above accepted (uuid.Parse also takes urn and brace
	// forms that a ::uuid cast does not).
	in.EventID = uuid.MustParse(in.EventID).String()
	if in.ConversationID != "" {
		in.ConversationID = uuid.MustParse(in.ConversationID).String()
	}
	if mintsReference(in) {
		// A refusal a person can be shown always has a reference an
		// administrator can look up (E6.8), even from a producer before it.
		in.NoticeReference = NewReference()
		in.referenceMinted = true
	}
	origin := in.Origin
	if origin == "" {
		origin = OriginServer
	}
	return prepared{in: in, projectID: objectids.ProjectIDFromInt64(projectID), severity: effective, defaultSeverity: def, confidence: confidence, origin: origin, drops: drops, window: window,
		authorClaim: claim, author: author}, nil
}

// storeRefusal is the store switch (IngesterConfig.StoreDisabled), checked
// first in prepare, for summaries too, so a refused signal runs no statement
// (no author lookup, no override read, no row, no rule count). The checks
// that need no statement run before it, so a signal the registry does not
// know, or of a bad shape, keeps its own reason (type, disposition,
// attribute, entry), which alerts, instead of hiding under store_disabled. A
// floor type is never refused for the switch (ADR-0058 decision 2): the
// rule is code, not configuration.
func (i *Ingester) storeRefusal(in Input) error {
	if !i.storeDisabled || IsFloorType(in.Type) {
		return nil
	}
	t, ok := i.registry.Lookup(in.Type)
	if !ok {
		return reject("type", fmt.Errorf("%w: %s", ErrUnknownType, in.Type))
	}
	if _, err := t.DefaultSeverity(in.Disposition, in.AttributeValue); err != nil {
		if errors.Is(err, ErrUnknownDisposition) {
			return reject("disposition", err)
		}
		return reject("attribute", err)
	}
	if in.summaryOf == nil {
		if err := checkInputShape(in); err != nil {
			return err
		}
	}
	return reject(ReasonStoreDisabled, ErrStoreDisabled)
}

// StoreDisabled reports whether the store switch is off: every signal but a
// floor type is refused. The reconcile routine and the window sweeper read
// it to skip work that could only be refused.
func (i *Ingester) StoreDisabled() bool { return i != nil && i.storeDisabled }

// owningProject is the ownership rule: the control's project, or the
// platform partition (0) for no project, a derived signal over several
// projects and every platform.* signal. It never looks at the actor.
func owningProject(in Input, t Type) int64 {
	if t.Category() == "platform" || in.SpansProjects || in.ProjectID <= 0 {
		return 0
	}
	return in.ProjectID.Int64()
}

func checkInputShape(in Input) error {
	bad := func(field string) error { return reject("entry", fmt.Errorf("%w: %s", ErrInvalidEntry, field)) }
	if _, err := uuid.Parse(in.EventID); err != nil {
		return bad("event_id")
	}
	if in.Time.IsZero() {
		return bad("time")
	}
	if in.ProjectID < 0 {
		return bad("project_id")
	}
	a := in.Actor
	if !actorTypes[a.Type] || !slices.Contains(roles, a.Role) {
		return bad("actor")
	}
	if personActor(a.Type) {
		if a.UserID <= 0 || a.ID != "" {
			return bad("actor (a person is named by its user id only)")
		}
	} else if a.UserID != 0 {
		return bad("actor.user_id (only a person has one)")
	} else if a.ID != "" && !notAPersonsIdentity(a.Type, a.ID) {
		return bad("actor.id")
	}
	if err := checkTargetShape(in); err != nil {
		return bad(err.Error())
	}
	if in.Time.Year() < 2000 || in.Time.Year() > 9999 {
		return bad("time")
	}
	if len(in.ExecutionID) > 128 || !plainText(in.ExecutionID) {
		return bad("execution_id")
	}
	if len(in.ClientKey) > 64 || !plainText(in.ClientKey) {
		return bad("client_key")
	}
	if in.ConversationID != "" {
		if _, err := uuid.Parse(in.ConversationID); err != nil {
			return bad("conversation_id")
		}
	}
	if !slices.Contains(callerAttrib, in.Attribution) {
		return bad("attribution")
	}
	if in.Origin != "" && !slices.Contains(origins, in.Origin) {
		return bad("origin")
	}
	if in.AccountIsTarget && (in.Target != nil || in.TargetUserID != 0) {
		return bad("account_is_target (no other target)")
	}
	if in.AccountIdentifier != "" && a.Type != "unknown" {
		// Only an actor ingest does not know is resolved from the identifier
		// a sign-in named.
		return bad("account_identifier (only for an unknown actor)")
	}
	if p := in.Provenance; p != nil {
		if !slices.Contains(provenanceKinds, p.Kind) || p.AuthorUserID < 0 {
			return bad("provenance")
		}
		if p.Kind == ProvenanceKindEgress && !strings.HasPrefix(in.Type, "egress.") {
			return bad("provenance (kind egress only on an egress.* type)")
		}
		if p.Kind == ProvenanceKindEgress && !egressProvenanceOnly(p) {
			return bad("provenance (kind egress holds url_host only)")
		}
		if p.Digest != "" && p.Content != nil {
			return bad("provenance (a digest or content, not both)")
		}
	}
	if ev := in.Evidence; ev != nil && ev.Digest != "" && ev.Content != nil {
		return bad("evidence (a digest or content, not both)")
	}
	if in.Severity != "" && !in.Severity.Valid() {
		return reject("severity", fmt.Errorf("%w: %q", ErrUnknownSeverity, in.Severity))
	}
	if s := in.Summary; s != nil && (s.Count < 1 || len(s.Folded) > maxFolded) {
		return bad("summary")
	}
	if in.NoticeReference != "" {
		ref, err := referenceUUID(in.NoticeReference)
		if err != nil {
			return reject("entry", fmt.Errorf("%w: notice_reference", ErrInvalidReference))
		}
		// A summary has no notice; a reference is never the event id.
		if ev, _ := uuid.Parse(in.EventID); ref == ev || in.Summary != nil {
			return bad("notice_reference")
		}
	}
	return nil
}

// checkTargetShape refuses a person named in Target by a producer: a person
// target is named by its user id (TargetUserID) only, and ingest makes its
// surrogate, so no user id or self-made value can reach target.id. A derived
// signal names its group's target, already a surrogate (Append checks that
// the subjects table issued it).
func checkTargetShape(in Input) error {
	switch {
	case in.TargetUserID < 0:
		return errors.New("target_user_id")
	case in.TargetUserID > 0 && in.Target != nil:
		return errors.New("target (a target or a target user id, not both)")
	case in.Target != nil && personActor(in.Target.Type) && in.derived == nil:
		return errors.New("target (a person is named by its user id only)")
	}
	return nil
}

// countErr counts an error as rejected (with its reason) or failed.
func (i *Ingester) countErr(ctx context.Context, err error) { i.countErrN(ctx, err, 1) }

// countErrN is countErr for an input that stands for n signals (a
// pre-authentication aggregation entry, preauth.go).
func (i *Ingester) countErrN(ctx context.Context, err error, n int64) {
	var re *RejectError
	if errors.As(err, &re) {
		i.metrics.countN(ctx, resultRejected, re.Reason, n)
		i.signals.countRejected(ctx, re.Reason, n)
		if re.Reason == ReasonKeyMissing {
			i.lost.record(i.now())
		}
		return
	}
	i.metrics.countN(ctx, resultFailed, "", n)
}

func (i *Ingester) countOutcome(ctx context.Context, p prepared, out Outcome) {
	eventID := p.in.EventID
	for _, d := range out.Dropped {
		i.drops.count(ctx, d)
		i.signals.countFieldDrop(ctx, d)
		// The field and the reason only: a value that failed is never
		// echoed.
		i.logger.DebugContext(ctx, "security signal field dropped at ingest",
			"event_id", eventID, "field", d.Field, "reason", d.Reason)
	}
	if !out.Duplicate {
		// Every raw signal accepted: a new row, a folded one, a withheld
		// one (metrics_export.go).
		i.signals.countSignal(ctx, p)
		// A redelivered duplicate's claim was counted the first time.
		i.signals.countAuthorClaim(ctx, p.authorClaim)
	}
	// An aggregation entry counts every signal it stands for (preauth.go).
	n := weight(p.in)
	switch {
	case out.Duplicate:
		i.metrics.count(ctx, resultDuplicate, "")
	case out.Withheld:
		// Before coalesced and capped: subject_withheld counts every signal
		// that named a person pending erasure, folded, capped or not.
		i.metrics.countN(ctx, resultSubjectWithheld, "", n)
	case out.Capped != "":
		// The row cap refused a row: counted by its reason (rowcap.go).
		i.metrics.countN(ctx, resultCapped, out.Capped, n)
		i.signals.countCapped(ctx, out.Capped, n)
	case out.Coalesced:
		i.metrics.countN(ctx, resultCoalesced, "", n)
	default:
		i.metrics.countN(ctx, resultIngested, "", n)
	}
}

// plainText reports valid UTF-8 with no control character: what a text
// column and the chained JSON hold without refusal or escaping surprises.
func plainText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// formatID is a positive id in decimal.
func formatID(id int64) string { return strconv.FormatInt(id, 10) }

// egressProvenanceOnly reports whether an egress provenance names its
// destination (url_host) and no content: no toolkit, MCP server, document,
// source record, author, self_supplied, digest, content or claim.
func egressProvenanceOnly(p *InputProvenance) bool {
	return p.URLHost != "" && p.Toolkit == "" && p.MCPServer == "" && p.DocumentID == "" &&
		p.SourceRecordID == "" && p.AuthorUserID == 0 && p.SelfSupplied == nil && p.Digest == "" &&
		p.Content == nil && p.Claimed == nil
}
