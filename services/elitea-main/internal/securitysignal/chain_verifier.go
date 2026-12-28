package securitysignal

// The scheduled chain verifier (ADR-0058 §2 platform.chain_broken and
// decision 6, story E3.12, issue 2386).
//
// The platform keeps three tamper-evident chains: the signal ledger
// (elitea_runtime.security_signals, per partition and epoch), the security
// audit chain (elitea_identity.security_audit_events, per tenant partition)
// and the audit trail chain (elitea_runtime.audit_events_chain over
// centry.audit_events, one partition). They prove integrity only when they
// are checked, so the Main routine main.security_chain_verifier checks them
// on a schedule (every 15 minutes by default, one replica per pass through
// the routine lease, skipped in maintenance).
//
// Each pass checks every partition of every chain:
//
//   - the signal ledger: the partition's open epoch from its start (the
//     whole open epoch, by design: the rotation bounds it); a partition due
//     for a full check is verified in full (every stored epoch,
//     VerifyPartition);
//   - the security audit chain: the newest ChainTailRows rows of the
//     partition; a partition due for a full check from its first row;
//   - the audit trail chain: its newest ChainTailRows rows; when due, in
//     full, in steps of audit.MaxChainVerifyRows rows. A row whose email was
//     erased through the recorded exception is not a break.
//
// A partition's slice is the UTC hour its name hashes to (InChainSlice). It
// is due for a full check from the start of that hour until a full check of
// it completes, recorded in elitea_runtime.security_chain_verifications
// (shared 0364, ChainVerificationState): an hour missed to maintenance, an
// error, a longer schedule or the pass budget is made up by the next pass,
// so every partition is verified in full at least once a day while passes
// run. Without the table the verifier keeps the stateless rule (in full in
// the slice hour only).
//
// A pass stops starting checks once it has run for its budget
// (ChainVerifierDefaultBudget); the checks it did not start are counted as
// deferred, and the next pass starts from where this one stopped, so no
// partition is starved.
//
// Every check runs in its own read-only REPEATABLE READ transaction, so it
// takes no lock a writer waits for, and reads in the verifiers' bounded
// pages. A check that cannot run (a database error) is counted in the pass
// result and logged; it is never reported as a break.
//
// A break raises one platform.chain_broken per chain and partition per pass,
// in the platform partition, with the labels chain, partition, the first
// broken sequence (and the epoch, for the signal ledger) and a fixed reason
// code; never row content. Its event id is new for every pass, so the
// signal counter keeps counting while the chain stays broken (and its alert
// keeps firing); the type's coalescing window keeps the repeats out of the
// ledger. The break's position (chain, partition, epoch, sequence and
// reason) is in the type's dedup key (Type.DedupLabels), so the window
// folds only repeats of one break: two chains, partitions or positions that
// break within the hour are two ledger rows. When the broken chain is the signal ledger's own platform
// partition, ingest still appends to it: the break stays visible in the
// counter, the log and the next passes until it is re-anchored.
//
// A re-anchored break (ADR-0058 E4.15a/b) raises nothing: every check asks
// package chainlink, as the verify routes do, and a break whose signed link
// verifies with the checkpoint public keys (Keys, the same signing key) is
// acknowledged; the check resumes after the acknowledged position, so a
// second break after it still raises. A link that does not verify, or that
// cannot be checked because no key is held, leaves the break raising.

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// The routine of the verifier.
const (
	// ChainVerifierRoutineID is the registry row of the routine.
	ChainVerifierRoutineID = "main.security_chain_verifier"
	// ChainVerifierDefaultSchedule is the routine's default schedule.
	ChainVerifierDefaultSchedule = "15m"
	// ChainVerifierDefaultBudget is how long a pass starts checks for.
	ChainVerifierDefaultBudget = 10 * time.Minute
)

// The chains the verifier checks: the values of the chain label.
const (
	ChainSignalLedger  = "signal_ledger"
	ChainSecurityAudit = "security_audit"
	ChainAuditTrail    = "audit_trail"
)

// LabelChain names the chain of a scheduled verifier's break.
const LabelChain = "chain:"

// ReasonChainVerifyFailed is the reason of a break the verifier finds that is
// not a missing row: a row whose content, hash or link does not verify.
const ReasonChainVerifyFailed = "verify_failed"

// ChainSliceCount is the number of slices: one per UTC hour of the day.
const ChainSliceCount = 24

// ChainTailRows is how many of the newest rows of a partition every pass
// checks outside its slice.
const ChainTailRows = 1000

var chainVerifierNamespace = uuid.MustParse("6a3e9d51-0c27-5b84-8f19-d47b2e6c8a03")

// ChainSlice is the slice of a pass at now: its UTC hour.
func ChainSlice(now time.Time) int { return now.UTC().Hour() }

// InChainSlice reports whether partition of chain is verified in full in
// slice (0 to ChainSliceCount-1). Each partition is in exactly one slice.
func InChainSlice(chain, partition string, slice int) bool {
	return chainSliceOf(chain, partition) == ((slice%ChainSliceCount)+ChainSliceCount)%ChainSliceCount
}

func chainSliceOf(chain, partition string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(chain))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(partition))
	return int(h.Sum32() % ChainSliceCount)
}

// ChainFault is the first place a check found the chain broken.
type ChainFault struct {
	// Epoch is the ledger epoch (signal ledger only), else 0.
	Epoch int64
	// Sequence is the partition sequence of the first row outside the chain.
	Sequence int64
	// Reason is ReasonChainRowMissing or ReasonChainVerifyFailed.
	Reason string
}

// ChainCheck is one chain the verifier checks.
type ChainCheck struct {
	// Chain is the chain label value.
	Chain string
	// Partitions lists the chain's partitions.
	Partitions func(ctx context.Context) ([]string, error)
	// Verify checks one partition, in full when full and otherwise its
	// newest rows (its open epoch, for the signal ledger), and answers the
	// first break or nil.
	Verify func(ctx context.Context, partition string, full bool) (*ChainFault, error)
}

// ChainPass is the result of one pass.
type ChainPass struct {
	// Checked counts the partition checks that ran; Full those in full.
	Checked, Full int
	// Broken counts the checks that found a break; Raised the signals
	// stored for them.
	Broken, Raised int
	// Errors counts the checks (and partition listings) that could not run,
	// the breaks whose signal could not be stored, and the full checks whose
	// completion could not be recorded.
	Errors int
	// Deferred counts the checks the pass did not start because its budget
	// ran out; the next pass starts with them.
	Deferred int
}

func (p ChainPass) String() string {
	return fmt.Sprintf("checked=%d full=%d broken=%d raised=%d errors=%d deferred=%d",
		p.Checked, p.Full, p.Broken, p.Raised, p.Errors, p.Deferred)
}

// ChainVerifier runs the passes. Build it with NewChainVerifier; tests may
// set Checks and Raise directly.
type ChainVerifier struct {
	Checks []ChainCheck
	// Raise stores the signal of one break.
	Raise func(ctx context.Context, in Input) error
	Now   func() time.Time
	// State records the last full check of each partition; nil keeps the
	// stateless slice rule.
	State ChainVerificationState
	// Budget is how long a pass starts checks for; 0 is no limit.
	Budget time.Duration
	// Logger receives a line per break and per check that could not run.
	Logger *slog.Logger

	// next is where the next pass starts in its list of checks.
	next int
}

// ChainVerifierConfig builds a ChainVerifier over the database.
type ChainVerifierConfig struct {
	DB TxBeginner
	// Keys holds the epoch link public keys; nil reports a signed link as
	// unverified (not a break).
	Keys     LinkKeySource
	Ingester *Ingester
	Now      func() time.Time
	// Budget is a pass's budget; 0 is ChainVerifierDefaultBudget.
	Budget time.Duration
	Logger *slog.Logger
}

// NewChainVerifier builds the verifier of the three chains.
func NewChainVerifier(cfg ChainVerifierConfig) (*ChainVerifier, error) {
	if cfg.DB == nil || cfg.Ingester == nil {
		return nil, errors.New("the chain verifier needs a database and an ingester")
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Budget <= 0 {
		cfg.Budget = ChainVerifierDefaultBudget
	}
	db, ingester := cfg.DB, cfg.Ingester
	return &ChainVerifier{
		Checks: ChainChecks(db, cfg.Keys),
		Raise: func(ctx context.Context, in Input) error {
			return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
				_, err := ingester.Ingest(ctx, tx, in)
				return err
			})
		},
		Now:    cfg.Now,
		State:  dbChainVerificationState{db: db},
		Budget: cfg.Budget,
		Logger: cfg.Logger,
	}, nil
}

// chainItem is one partition check of a pass.
type chainItem struct {
	check     *ChainCheck
	partition string
	full      bool
}

// Pass checks every partition of every chain once (within its budget) and
// raises a signal for each break. It returns an error only when ctx ends; a
// check that could not run is counted in Errors. Passes do not overlap (the
// routine runs them one after another).
func (v *ChainVerifier) Pass(ctx context.Context) (ChainPass, error) {
	var out ChainPass
	logger := v.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := time.Now
	if v.Now != nil {
		now = v.Now
	}
	started := now().UTC()
	items, err := v.plan(ctx, started, logger, &out)
	if err != nil {
		return out, err
	}
	first := 0
	if len(items) > 0 {
		first = v.next % len(items)
	}
	for n := range items {
		if v.Budget > 0 && now().Sub(started) >= v.Budget {
			out.Deferred = len(items) - n
			v.next = first + n
			logger.Warn("security chain verifier: pass budget spent, checks deferred to the next pass",
				"budget", v.Budget, "deferred", out.Deferred)
			return out, nil
		}
		if err := v.run(ctx, items[(first+n)%len(items)], started, logger, &out); err != nil {
			return out, err
		}
	}
	v.next = 0
	return out, nil
}

// plan lists the pass's checks: every partition of every chain, and whether
// each is due in full.
func (v *ChainVerifier) plan(ctx context.Context, started time.Time, logger *slog.Logger, out *ChainPass) ([]chainItem, error) {
	var items []chainItem
	for i := range v.Checks {
		check := &v.Checks[i]
		partitions, err := check.Partitions(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			out.Errors++
			logger.Error("security chain verifier: partitions unreadable", "chain", check.Chain, "err", err)
			continue
		}
		last, stateful := v.lastFull(ctx, check.Chain, logger, out)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		for _, partition := range partitions {
			due, seed := fullDue(check.Chain, partition, started, last, stateful)
			if seed != nil {
				if err := v.State.Seed(ctx, check.Chain, partition, *seed); err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					out.Errors++
					logger.Error("security chain verifier: partition not recorded",
						"chain", check.Chain, "partition", partition, "err", err)
				}
			}
			items = append(items, chainItem{check: check, partition: partition, full: due})
		}
	}
	return items, nil
}

// lastFull reads the record of chain; without a usable one the pass keeps
// the stateless rule for it.
func (v *ChainVerifier) lastFull(ctx context.Context, chain string, logger *slog.Logger, out *ChainPass) (map[string]time.Time, bool) {
	if v.State == nil {
		return nil, false
	}
	last, present, err := v.State.LastFull(ctx, chain)
	if err != nil {
		if ctx.Err() == nil {
			out.Errors++
			logger.Error("security chain verifier: verification record unreadable", "chain", chain, "err", err)
		}
		return nil, false
	}
	return last, present
}

// run runs one check and raises its break.
func (v *ChainVerifier) run(ctx context.Context, item chainItem, started time.Time, logger *slog.Logger, out *ChainPass) error {
	check, partition, full := item.check, item.partition, item.full
	fault, err := check.Verify(ctx, partition, full)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		out.Errors++
		logger.Error("security chain verifier: check could not run",
			"chain", check.Chain, "partition", partition, "full", full, "err", err)
		return nil
	}
	out.Checked++
	if full {
		out.Full++
		if v.State != nil {
			if err := v.State.RecordFull(ctx, check.Chain, partition, started); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				out.Errors++
				logger.Error("security chain verifier: full check not recorded",
					"chain", check.Chain, "partition", partition, "err", err)
			}
		}
	}
	if fault == nil {
		return nil
	}
	out.Broken++
	logger.Error("security chain broken", "chain", check.Chain, "partition", partition,
		"epoch", fault.Epoch, "sequence", fault.Sequence, "reason", fault.Reason)
	in := DeriveVerifiedChainBreak(check.Chain, partition, *fault, started)
	if v.Raise == nil {
		out.Errors++
		return nil
	}
	if err := v.Raise(ctx, in); err != nil {
		out.Errors++
		logger.Error("security chain verifier: break signal not stored",
			"chain", check.Chain, "partition", partition, "err", err)
		return nil
	}
	out.Raised++
	return nil
}

// VerifiedChainBreakEventID is the event id of the signal of a break the
// pass that started at passStart found: new for every pass.
func VerifiedChainBreakEventID(chain, partition string, f ChainFault, passStart time.Time) string {
	key := "verifier\x00" + chain + "\x00" + partition + "\x00" + strconv.FormatInt(f.Epoch, 10) + "\x00" +
		strconv.FormatInt(f.Sequence, 10) + "\x00" + strconv.FormatInt(passStart.UnixNano(), 10)
	return uuid.NewSHA1(chainVerifierNamespace, []byte(key)).String()
}

// DeriveVerifiedChainBreak is the platform.chain_broken of a break the
// scheduled verifier found: the platform partition, the labels chain,
// partition, sequence, epoch (when set) and reason; no row content.
func DeriveVerifiedChainBreak(chain, partition string, f ChainFault, passStart time.Time) Input {
	labels := []string{
		LabelChain + chain, LabelReason + f.Reason, LabelPartition + partition,
		LabelSequence + strconv.FormatInt(f.Sequence, 10),
	}
	if f.Epoch > 0 {
		labels = append(labels, LabelEpoch+strconv.FormatInt(f.Epoch, 10))
	}
	return Input{
		EventID:     VerifiedChainBreakEventID(chain, partition, f, passStart),
		Time:        passStart,
		Actor:       InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		Type:        TypeChainBroken,
		Disposition: DispositionObserved,
		Labels:      grammarLabels(labels),
	}
}

// faultReason maps a verifier's break text to a fixed reason code.
func faultReason(text string) string {
	if strings.Contains(text, "missing") {
		return ReasonChainRowMissing
	}
	return ReasonChainVerifyFailed
}

// ChainChecks are the checks of the three chains over db.
func ChainChecks(db TxBeginner, keys LinkKeySource) []ChainCheck {
	return []ChainCheck{
		{
			Chain:      ChainSignalLedger,
			Partitions: listPartitions(db, `SELECT partition FROM elitea_runtime.security_signal_heads UNION SELECT partition FROM elitea_runtime.security_signals ORDER BY partition`),
			Verify: func(ctx context.Context, partition string, full bool) (*ChainFault, error) {
				return verifySignalLedger(ctx, db, keys, partition, full)
			},
		},
		{
			Chain:      ChainSecurityAudit,
			Partitions: listPartitions(db, `SELECT partition_key FROM elitea_runtime.security_audit_heads ORDER BY partition_key`),
			Verify: func(ctx context.Context, partition string, full bool) (*ChainFault, error) {
				return verifySecurityAudit(ctx, db, keys, partition, full)
			},
		},
		{
			Chain:      ChainAuditTrail,
			Partitions: auditTrailPartitions(db),
			Verify: func(ctx context.Context, partition string, full bool) (*ChainFault, error) {
				return verifyAuditTrail(ctx, db, keys, partition, full)
			},
		},
	}
}

// linkKeys is keys as the re-anchor verifiers take them: nil stays nil.
func linkKeys(keys LinkKeySource) chainlink.KeySource {
	if keys == nil {
		return nil
	}
	return keys
}

// readOnly runs fn in a read-only REPEATABLE READ transaction, rolled back.
func readOnly(ctx context.Context, db TxBeginner, fn func(tx pgx.Tx) error) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY`); err != nil {
		return err
	}
	return fn(tx)
}

func listPartitions(db TxBeginner, sql string) func(ctx context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		var out []string
		err := readOnly(ctx, db, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, sql)
			if err != nil {
				return err
			}
			out, err = pgx.CollectRows(rows, pgx.RowTo[string])
			return err
		})
		return out, err
	}
}

func verifySignalLedger(ctx context.Context, db TxBeginner, keys LinkKeySource, partition string, full bool) (*ChainFault, error) {
	var b *Break
	err := readOnly(ctx, db, func(tx pgx.Tx) error {
		if full {
			report, err := VerifyPartition(ctx, tx, partition, keys)
			b = report.Break
			return err
		}
		var epoch int64
		err := tx.QueryRow(ctx, `SELECT epoch FROM elitea_runtime.security_signal_heads WHERE partition = $1`, partition).Scan(&epoch)
		if errors.Is(err, pgx.ErrNoRows) {
			// The head went with the partition between the listing and now.
			return nil
		}
		if err != nil {
			return err
		}
		report, err := VerifyEpoch(ctx, tx, partition, epoch, keys)
		b = report.Break
		return err
	})
	if err != nil || b == nil {
		return nil, err
	}
	return &ChainFault{Epoch: b.Epoch, Sequence: b.PartitionSeq, Reason: faultReason(b.Reason)}, nil
}

func verifySecurityAudit(ctx context.Context, db TxBeginner, keys LinkKeySource, partition string, full bool) (*ChainFault, error) {
	// The partition is a project number of an old chain or the GUID of one that
	// starts at the switch (ADR-0068); the verifier checks the form.
	var b *securityaudit.Break
	err := readOnly(ctx, db, func(tx pgx.Tx) error {
		from := int64(1)
		if !full {
			// The newest stored rows: the durable store trails the head
			// while the relay stores the outbox.
			var last int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(max(partition_seq), 0) FROM elitea_identity.security_audit_events WHERE partition_key = $1`,
				partition).Scan(&last); err != nil {
				return err
			}
			from = max(1, last-ChainTailRows+1)
		}
		report, err := securityaudit.VerifyPartitionAcknowledging(ctx, tx, securityaudit.SourceEvents, partition, from, linkKeys(keys))
		b = report.Break
		return err
	})
	if err != nil || b == nil {
		return nil, err
	}
	return &ChainFault{Sequence: b.PartitionSeq, Reason: faultReason(b.Reason)}, nil
}

// auditTrailPartitions are the partitions of the audit trail the verifier
// walks: '0', and the chain it is closed to once the switch closed it
// (ADR-0068). A database without the chain has only '0', which verifyAuditTrail
// answers as not installed.
func auditTrailPartitions(db TxBeginner) func(ctx context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		out := []string{audit.ChainPartition}
		err := readOnly(ctx, db, func(tx pgx.Tx) error {
			var installed bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.audit_events_chain_heads') IS NOT NULL`).Scan(&installed); err != nil || !installed {
				return err
			}
			var switched bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'elitea_runtime.audit_events_chain_heads'::regclass AND attname = 'closed_to' AND NOT attisdropped)`).Scan(&switched); err != nil || !switched {
				return err
			}
			var closedTo *string
			err := tx.QueryRow(ctx, `SELECT closed_to FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = $1`, audit.ChainPartition).Scan(&closedTo)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if closedTo != nil {
				out = append(out, *closedTo)
			}
			return nil
		})
		return out, err
	}
}

func verifyAuditTrail(ctx context.Context, db TxBeginner, keys LinkKeySource, partition string, full bool) (*ChainFault, error) {
	from := int64(0)
	if !full {
		err := readOnly(ctx, db, func(tx pgx.Tx) error {
			var installed bool
			if err := tx.QueryRow(ctx, `SELECT to_regclass('elitea_runtime.audit_events_chain_heads') IS NOT NULL`).Scan(&installed); err != nil || !installed {
				return err
			}
			var last int64
			err := tx.QueryRow(ctx, `SELECT last_seq FROM elitea_runtime.audit_events_chain_heads WHERE partition_key = $1`,
				partition).Scan(&last)
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			if err != nil {
				return err
			}
			if last > ChainTailRows {
				from = last - ChainTailRows + 1
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	// In full, in steps: each step is its own snapshot, so no transaction
	// stays open for the whole chain.
	for {
		var report audit.ChainReport
		err := readOnly(ctx, db, func(tx pgx.Tx) error {
			var err error
			report, err = audit.VerifyChainPartition(ctx, tx, partition, from, audit.MaxChainVerifyRows, linkKeys(keys))
			return err
		})
		if errors.Is(err, audit.ErrChainNotInstalled) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if b := report.Break; b != nil {
			return &ChainFault{Sequence: b.PartitionSeq, Reason: faultReason(b.Reason)}, nil
		}
		if !full || !report.Truncated {
			return nil, nil
		}
		from = report.NextFrom
	}
}
