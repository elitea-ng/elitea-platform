package securitysignal

// The signed epoch link (issue 2332) and idle rotation against the real
// ledger. Runs when ELITEA_TEST_DATABASE_URL is set. No test sleeps: the
// rotation rule takes an injected clock, and old rows are made old by
// moving recorded_at back with the triggers off (an append cannot write a
// row older than the 30-day floor).

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// linkKey is the signing key of these tests.
var linkKey = newTestLinkKey("test-key-1", 3)

// linkedAppend appends entry n of projectID with signer and the epoch clock
// at now.
func linkedAppend(t *testing.T, pool *pgxpool.Pool, signer LinkSigner, projectID int64, n int, now time.Time) Row {
	t.Helper()
	ctx := context.Background()
	appender := NewAppenderWith(AppenderConfig{Now: func() time.Time { return now }, Signer: signer})
	var row Row
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = appender.Append(ctx, tx, testEntry(projectID, n))
		return err
	}); err != nil {
		t.Fatalf("append: %v", err)
	}
	return row
}

// threeEpochs fills partition of projectID with three epochs: 3 signals,
// then a link and 2 signals, then a link and 1 signal. It returns the first
// rows' recorded_at of epochs 2 and 3.
func threeEpochs(t *testing.T, pool *pgxpool.Pool, signer LinkSigner, projectID int64) {
	t.Helper()
	partition := PartitionFor(objectids.ProjectIDFromTestNumber(uint64(projectID)))
	first := linkedAppend(t, pool, signer, projectID, 0, time.Now())
	linkedAppend(t, pool, signer, projectID, 1, time.Now())
	linkedAppend(t, pool, signer, projectID, 2, time.Now())
	at := EpochBoundary(partition, first.RecordedAt)
	second := linkedAppend(t, pool, signer, projectID, 3, at)
	if second.Epoch != 2 || second.PartitionSeq != 2 {
		t.Fatalf("second epoch's first signal at %d/%d", second.Epoch, second.PartitionSeq)
	}
	linkedAppend(t, pool, signer, projectID, 4, at)
	link := linkRowOf(t, pool, partition, 2)
	third := linkedAppend(t, pool, signer, projectID, 5, EpochBoundary(partition, link.recordedAt))
	if third.Epoch != 3 || third.PartitionSeq != 2 {
		t.Fatalf("third epoch's first signal at %d/%d", third.Epoch, third.PartitionSeq)
	}
}

type storedLink struct {
	id         int64
	recordedAt time.Time
	canonical  LinkCanonical
}

func linkRowOf(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) storedLink {
	partition = part(partition)
	t.Helper()
	var (
		l   storedLink
		raw []byte
	)
	if err := pool.QueryRow(context.Background(), `
SELECT id, recorded_at, canonical FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND partition_seq = 1 AND signal_type = 'chain.epoch_link'`,
		partition, epoch).Scan(&l.id, &l.recordedAt, &raw); err != nil {
		t.Fatalf("link of %s/%d: %v", partition, epoch, err)
	}
	if err := json.Unmarshal(raw, &l.canonical); err != nil {
		t.Fatal(err)
	}
	return l
}

func countLinks(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) int {
	partition = part(partition)
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 AND signal_type = 'chain.epoch_link'`, partition, epoch).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func verifyPartition(t *testing.T, pool *pgxpool.Pool, partition string, keys LinkKeySource) PartitionReport {
	partition = part(partition)
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := VerifyPartition(ctx, tx, partition, keys)
	if err != nil {
		t.Fatalf("VerifyPartition: %v", err)
	}
	return report
}

func starts(p PartitionReport) []EpochStart {
	out := make([]EpochStart, len(p.Epochs))
	for i, r := range p.Epochs {
		out[i] = r.Start
	}
	return out
}

func sameStarts(got []EpochStart, want ...EpochStart) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// backdate moves recorded_at of an epoch back by days, with the triggers
// off: recorded_at is outside the chained form, so the chain is unchanged.
func backdate(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, days int) {
	partition = part(partition)
	t.Helper()
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals
   SET recorded_at = recorded_at - make_interval(days => $3)
 WHERE partition = $1 AND epoch = $2`, partition, epoch, days)
}

// sweepDelete runs the delete statement of the elitea-scheduler epoch
// sweeper (internal/securitysignalretention, deleteBatchSQL) with the
// triggers ON: the delete function of shared 0304 and 0308 decides. Like
// the sweeper it keeps an epoch's link while the epoch before it still
// holds a signal (a legal hold keeps it).
func sweepDelete(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, batch int) int64 {
	partition = part(partition)
	t.Helper()
	tag, err := pool.Exec(context.Background(), `
	WITH doomed AS (
	    SELECT id
	      FROM elitea_runtime.security_signals
	     WHERE partition = $1 AND epoch = $2
	       AND elitea_runtime.security_signal_row_deletable($1, $2)
	       AND NOT (partition_seq = 1 AND signal_type = 'chain.epoch_link'
	            AND EXISTS (SELECT 1 FROM elitea_runtime.security_signals AS p
	                         WHERE p.partition = $1 AND p.epoch = $2 - 1
	                           AND NOT (p.partition_seq = 1 AND p.signal_type = 'chain.epoch_link')))
	     ORDER BY partition_seq DESC
	     LIMIT $3
	)
	DELETE FROM elitea_runtime.security_signals AS victim
	 USING doomed
	 WHERE victim.id = doomed.id`, partition, epoch, batch)
	if err != nil {
		t.Fatalf("sweep delete: %v", err)
	}
	return tag.RowsAffected()
}

// rechain recomputes prev_hash and hash of every row of an epoch from the
// stored chained forms, and the head's hash when the epoch is the head's,
// with the triggers off: what a party holding the database credential who
// rewrites a whole epoch consistently does.
func rechain(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64) {
	partition = part(partition)
	t.Helper()
	ctx := context.Background()
	rows, err := pool.Query(ctx, `SELECT id, canonical FROM elitea_runtime.security_signals
 WHERE partition = $1 AND epoch = $2 ORDER BY partition_seq`, partition, epoch)
	if err != nil {
		t.Fatal(err)
	}
	type r struct {
		id        int64
		canonical []byte
	}
	var all []r
	for rows.Next() {
		var x r
		if err := rows.Scan(&x.id, &x.canonical); err != nil {
			t.Fatal(err)
		}
		all = append(all, x)
	}
	rows.Close()
	prev := securityaudit.ZeroHash
	for _, x := range all {
		hash := securityaudit.ChainHash(prev, x.canonical)
		asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET prev_hash = $2, hash = $3 WHERE id = $1`, x.id, prev[:], hash[:])
		prev = hash
	}
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signal_heads SET last_hash = $3 WHERE partition = $1 AND epoch = $2`,
		partition, epoch, prev[:])
}

// rewriteLink replaces the chained form of a link row and rechains its
// epoch.
func rewriteLink(t *testing.T, pool *pgxpool.Pool, partition string, epoch int64, mutate func(*LinkCanonical)) storedLink {
	partition = part(partition)
	t.Helper()
	l := linkRowOf(t, pool, partition, epoch)
	mutate(&l.canonical)
	raw, err := json.Marshal(l.canonical)
	if err != nil {
		t.Fatal(err)
	}
	asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals SET canonical = $2 WHERE id = $1`, l.id, raw)
	rechain(t, pool, partition, epoch)
	return l
}

// AC 1: the verifier passes across an epoch boundary, and again after the
// previous epoch was pruned through the sweeper's delete path; a sweep
// half way through the oldest epoch is named, not failed.
func TestEpochLinkVerifiesAcrossABoundaryAndAfterAPrune(t *testing.T) {
	pool := newLedgerPool(t, 4)
	threeEpochs(t, pool, linkKey, 41)

	report := verifyPartition(t, pool, "41", linkKey)
	if !report.Verified() || !sameStarts(starts(report), StartGenesis, LinkSigned, LinkSigned) {
		t.Fatalf("across the boundaries: %+v", report)
	}
	if l := linkRowOf(t, pool, "41", 2).canonical.Link; l.PrevLength != 3 || l.Status != LinkStatusSigned || l.KeyID != linkKey.id {
		t.Fatalf("link of epoch 2: %+v", l)
	}
	if r := report.Epochs[0]; r.Length != 3 || !r.LinkedLength {
		t.Fatalf("closed epoch 1 length from the link: %+v", r)
	}

	// Epoch 1 expires (its rows made 500 days old) and the sweeper's
	// statement deletes it, triggers on.
	backdate(t, pool, "41", 1, 500)
	if n := sweepDelete(t, pool, "41", 1, 1000); n != 3 {
		t.Fatalf("swept %d rows of epoch 1, want 3", n)
	}
	report = verifyPartition(t, pool, "41", linkKey)
	if !report.Verified() || !sameStarts(starts(report), LinkSigned, LinkSigned) || report.Epochs[0].PrevPruned != PrunedWhole {
		t.Fatalf("after the prune of epoch 1: %+v", report)
	}

	// Epoch 2 expires and the sweeper deletes one row, its newest: a sweep
	// in progress.
	backdate(t, pool, "41", 2, 500)
	if n := sweepDelete(t, pool, "41", 2, 1); n != 1 {
		t.Fatalf("swept %d rows of epoch 2, want 1", n)
	}
	report = verifyPartition(t, pool, "41", linkKey)
	if !report.Verified() || report.Epochs[0].Pruned != PrunedPartial || report.Epochs[0].Checked != 2 {
		t.Fatalf("epoch 2 half swept: %+v", report)
	}
}

// Tampering and forgeries: each is a break with the place named, except an
// unsigned link, which is never verified but is no break.
func TestEpochLinkTamperingIsFound(t *testing.T) {
	other := newTestLinkKey("test-key-1", 9) // an attacker's key with the same id
	cases := map[string]struct {
		tamper     func(t *testing.T, pool *pgxpool.Pool)
		epoch, seq int64
		linkRow    bool
		reason     string
	}{
		"last row of a closed epoch removed": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000042' AND epoch = 1 AND partition_seq = 3`)
			},
			epoch: 1, seq: 3, reason: "ends at partition_seq 2",
		},
		"last row of a closed epoch rewritten consistently": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				asSuperuser(t, pool, `UPDATE elitea_runtime.security_signals
   SET canonical = convert_to(replace(convert_from(canonical, 'UTF8'), '"n:2"', '"n:9"'), 'UTF8')
 WHERE partition = '00000000-0000-0000-0000-000000000042' AND epoch = 1 AND partition_seq = 3`)
				rechain(t, pool, "42", 1)
			},
			epoch: 1, seq: 3, reason: "head hash differs",
		},
		"link count changed, signature kept": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				rewriteLink(t, pool, "42", 2, func(c *LinkCanonical) { c.Link.PrevLength = 2 })
			},
			epoch: 2, seq: 1, linkRow: true, reason: reasonLinkBadSignature,
		},
		"link signed by another key": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				rewriteLink(t, pool, "42", 2, func(c *LinkCanonical) {
					sig, _ := other.SignEpochLink(func(keyID string) []byte {
						h := testPrevHash()
						return LinkSignedBytes(part("42"), 1, 2, h, 3, keyID)
					})
					c.Link.Signature = base64.StdEncoding.EncodeToString(sig.Bytes)
				})
			},
			epoch: 2, seq: 1, linkRow: true, reason: reasonLinkBadSignature,
		},
		"link with a key id the verifier does not hold": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				rewriteLink(t, pool, "42", 2, func(c *LinkCanonical) { c.Link.KeyID = "forged" })
			},
			epoch: 2, seq: 1, linkRow: true, reason: reasonLinkUnknownKey,
		},
		"link removed": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000042' AND epoch = 2 AND partition_seq = 1`)
			},
			epoch: 2, seq: 1, reason: "row missing",
		},
		// Retention leaves a gap only above a kept link (around a held
		// epoch, hold_postgres_integration_test.go); a middle epoch gone
		// while the epoch below it holds signals is a break.
		"middle epoch deleted": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000042' AND epoch = 2`)
			},
			epoch: 2, seq: 0, reason: "missing while an earlier epoch with signals is stored",
		},
		"middle epoch cut short": {
			tamper: func(t *testing.T, pool *pgxpool.Pool) {
				asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000042' AND epoch = 2 AND partition_seq = (SELECT max(partition_seq) FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000042' AND epoch = 2)`)
			},
			epoch: 2, reason: "the link records length",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			pool := newLedgerPool(t, 4)
			threeEpochs(t, pool, linkKey, 42)
			var linkID int64
			if c.linkRow {
				linkID = linkRowOf(t, pool, "42", c.epoch).id
			}
			c.tamper(t, pool)
			report := verifyPartition(t, pool, "42", linkKey)
			b := report.Break
			if b == nil || b.Epoch != c.epoch || (c.seq != 0 && b.PartitionSeq != c.seq) || !strings.Contains(b.Reason, c.reason) {
				t.Fatalf("break %+v, want epoch %d seq %d %q", b, c.epoch, c.seq, c.reason)
			}
			if c.linkRow && b.ID != linkID {
				t.Fatalf("break names row %d, want the link row %d", b.ID, linkID)
			}
		})
	}

	// The open epoch's signed link rewritten as unsigned (and the head
	// with it) is no break, but is never verified: the downgrade is
	// visible. The same rewrite of a closed epoch's link changes that
	// epoch's hashes, which the next epoch's link records: a break.
	pool := newLedgerPool(t, 4)
	threeEpochs(t, pool, linkKey, 43)
	unsign := func(c *LinkCanonical) { c.Link.Status, c.Link.KeyID, c.Link.Signature = LinkStatusUnsigned, "", "" }
	rewriteLink(t, pool, "43", 3, unsign)
	report := verifyPartition(t, pool, "43", linkKey)
	if report.Break != nil || report.Verified() || report.Epochs[2].Start != LinkUnsigned {
		t.Fatalf("downgraded open link: %+v", report)
	}
	rewriteLink(t, pool, "43", 2, unsign)
	if b := verifyPartition(t, pool, "43", linkKey).Break; b == nil || b.Epoch != 2 || !strings.Contains(b.Reason, "head hash differs") {
		t.Fatalf("downgraded closed link: %+v", b)
	}
}

// An unsigned link (no signing key at rotation) verifies as unsigned and
// never as ok, and the rotation still happens; the count names the status.
func TestEpochLinkWithoutASigningKey(t *testing.T) {
	pool := newLedgerPool(t, 4)
	reader := sdkmetric.NewManualReader()
	meter := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test")
	ctx := context.Background()
	first := linkedAppend(t, pool, nil, 44, 0, time.Now())
	appender := NewAppenderWith(AppenderConfig{
		Meter: meter, Signer: failingSigner{},
		Now: func() time.Time { return EpochBoundary(part("44"), first.RecordedAt) },
	})
	var row Row
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		row, err = appender.Append(ctx, tx, testEntry(44, 1))
		return err
	}); err != nil {
		t.Fatalf("append with the key missing: %v", err)
	}
	if row.Epoch != 2 || row.PartitionSeq != 2 {
		t.Fatalf("rotation with the key missing: %d/%d", row.Epoch, row.PartitionSeq)
	}
	report := verifyPartition(t, pool, "44", linkKey)
	if report.Break != nil || report.Verified() || !sameStarts(starts(report), StartGenesis, LinkUnsigned) {
		t.Fatalf("unsigned link: %+v", report)
	}
	if got := linkCounts(t, reader); got["project/unsigned"] != 1 || len(got) != 1 {
		t.Fatalf("link counts %v", got)
	}
}

func linkCounts(t *testing.T, reader *sdkmetric.ManualReader) map[string]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != metricEpochLinks {
				continue
			}
			for _, dp := range m.Data.(metricdata.Sum[int64]).DataPoints {
				p, _ := dp.Attributes.Value("partition")
				s, _ := dp.Attributes.Value("status")
				out[p.AsString()+"/"+s.AsString()] += dp.Value
			}
		}
	}
	return out
}

// Epochs written before the link verify as legacy, but an epoch after a
// linked epoch must start with a link.
func TestLegacyEpochsVerify(t *testing.T) {
	pool := newLedgerPool(t, 4)
	appendMany(t, pool, 45, 3, 3)
	rotateEpoch(t, pool, "00000000-0000-0000-0000-000000000045") // a rotation before E0.7b: no link
	appendMany(t, pool, 45, 2, 2)
	linkedAppend(t, pool, linkKey, 45, 9, time.Now())
	var start time.Time
	if err := pool.QueryRow(context.Background(), `SELECT recorded_at FROM elitea_runtime.security_signals
 WHERE partition = '00000000-0000-0000-0000-000000000045' AND epoch = 2 AND partition_seq = 1`).Scan(&start); err != nil {
		t.Fatal(err)
	}
	linkedAppend(t, pool, linkKey, 45, 10, EpochBoundary(part("45"), start))
	report := verifyPartition(t, pool, "45", linkKey)
	if !report.Verified() || !sameStarts(starts(report), StartGenesis, StartLegacy, LinkSigned) {
		t.Fatalf("legacy then linked: %+v", report)
	}
	// The legacy epoch pruned: the linked epoch still verifies.
	asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000045' AND epoch = 1`)
	if report := verifyPartition(t, pool, "45", linkKey); !report.Verified() {
		t.Fatalf("legacy epoch 1 pruned: %+v", report)
	}

	// An epoch with no link after a linked epoch is a break.
	rotateEpoch(t, pool, "00000000-0000-0000-0000-000000000045")
	appendMany(t, pool, 45, 1, 1)
	report = verifyPartition(t, pool, "45", linkKey)
	if b := report.Break; b == nil || b.Epoch != 4 || b.PartitionSeq != 1 || !strings.Contains(b.Reason, "does not start with an epoch link") {
		t.Fatalf("unlinked epoch after a linked one: %+v", report)
	}
}

// Two replicas appending past the boundary at once: the head lock decides,
// exactly one link is written, and the chain verifies.
func TestConcurrentAppendsRotateOnce(t *testing.T) {
	pool := newLedgerPool(t, 8)
	first := linkedAppend(t, pool, linkKey, 46, 0, time.Now())
	at := EpochBoundary(part("46"), first.RecordedAt)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx := context.Background()
			appender := NewAppenderWith(AppenderConfig{Now: func() time.Time { return at }, Signer: linkKey})
			errs <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := appender.Append(ctx, tx, testEntry(46, i+1))
				return err
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := countLinks(t, pool, "46", 2); n != 1 {
		t.Fatalf("%d links in epoch 2, want 1", n)
	}
	if n := countLinks(t, pool, "46", 3); n != 0 {
		t.Fatalf("a second rotation: %d links in epoch 3", n)
	}
	if report := verifyPartition(t, pool, "46", linkKey); !report.Verified() || len(report.Epochs) != 2 || report.Epochs[1].Checked != 9 {
		t.Fatalf("after concurrent rotation: %+v", report)
	}
}

// After retention deleted every linked epoch, an epoch with no link is
// still a break: the cutover of shared 0306 says where links begin. The
// cutover table is frozen.
func TestUnlinkedEpochAfterPrunedLinksIsABreak(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	threeEpochs(t, pool, linkKey, 47)
	// A credential holder moves the head on with no link and writes a
	// signal, then removes the linked epochs, as if retention had.
	if _, err := pool.Exec(ctx, `UPDATE elitea_runtime.security_signal_heads
   SET epoch = epoch + 1, last_seq = 0, last_hash = decode(repeat('00', 32), 'hex') WHERE partition = '00000000-0000-0000-0000-000000000047'`); err != nil {
		t.Fatal(err)
	}
	appendMany(t, pool, 47, 1, 1)
	asSuperuser(t, pool, `DELETE FROM elitea_runtime.security_signals WHERE partition = '00000000-0000-0000-0000-000000000047' AND epoch < 4`)
	report := verifyPartition(t, pool, "47", linkKey)
	if b := report.Break; b == nil || b.Epoch != 4 || b.PartitionSeq != 1 || !strings.Contains(b.Reason, "links begin at epoch 2") {
		t.Fatalf("unlinked epoch after pruned links: %+v", report)
	}
	for name, sql := range map[string]string{
		"insert":   `INSERT INTO elitea_runtime.security_signal_link_cutover (partition, first_linked_epoch) VALUES ('47', 9)`,
		"update":   `UPDATE elitea_runtime.security_signal_link_cutover SET first_linked_epoch = 9`,
		"delete":   `DELETE FROM elitea_runtime.security_signal_link_cutover`,
		"truncate": `TRUNCATE elitea_runtime.security_signal_link_cutover`,
	} {
		if name == "update" || name == "delete" {
			// Give the table a row to act on.
			asSuperuser(t, pool, `INSERT INTO elitea_runtime.security_signal_link_cutover (partition, first_linked_epoch) VALUES ('48', 3) ON CONFLICT DO NOTHING`)
		}
		if _, err := pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "written once") {
			t.Fatalf("%s of the cutover: %v", name, err)
		}
	}
}

// Shared 0306 records, for each partition already past epoch 1, the next
// epoch as its first linked one; a partition in epoch 1 gets no row.
func TestLinkCutoverMigrationSeedsExistingPartitions(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ctx := context.Background()
	body, err := fs.ReadFile(platformmigrations.Files, "shared/0306_security_signal_link_cutover.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DROP TABLE elitea_runtime.security_signal_link_cutover;
INSERT INTO elitea_runtime.security_signal_heads (partition, epoch) VALUES ('5', 3), ('6', 1)`); err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		if _, err := pool.Exec(ctx, string(body)); err != nil {
			t.Fatalf("apply 0306: %v", err)
		}
	}
	got := map[string]int64{}
	rows, err := pool.Query(ctx, `SELECT partition, first_linked_epoch FROM elitea_runtime.security_signal_link_cutover`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		var e int64
		if err := rows.Scan(&p, &e); err != nil {
			t.Fatal(err)
		}
		got[p] = e
	}
	rows.Close()
	if len(got) != 1 || got["5"] != 4 {
		t.Fatalf("cutover rows %v, want partition 5 at epoch 4 only", got)
	}
}
