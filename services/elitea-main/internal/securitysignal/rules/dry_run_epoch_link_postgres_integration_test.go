package rules_test

// An epoch link row is never counted by the rule dry run (ADR-0058 E5.15,
// issue 2417): the ledger holds a `chain.epoch_link` row between two epochs
// of a partition, and the dry run's read leaves it out even when it is asked
// for that type, so the link can never reach the replay and be counted as a
// signal. Runs when ELITEA_TEST_DATABASE_URL is set; skips otherwise.

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// platformEntry is one platform-partition signal of a stored type.
func platformEntry(at time.Time) securitysignal.Entry {
	return securitysignal.Entry{
		EventID: uuid.NewString(),
		Time:    at,
		Actor:   securitysignal.Actor{Type: "system", ID: "elitea-main", Role: "subject"},
		Signal: securitysignal.Signal{
			Type: "platform.sink_changed", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "platform",
			Severity: securitysignal.SeverityLow, DefaultSeverity: securitysignal.SeverityLow,
			Disposition: securitysignal.DispositionObserved, Attribution: "resolved", Origin: "server",
		},
	}
}

func TestTheDryRunNeverCountsAnEpochLinkRow(t *testing.T) {
	pool := newPool(t, 4)
	ctx := context.Background()
	first := time.Now().UTC().Add(-10 * 24 * time.Hour)
	appendAt := func(now time.Time) securitysignal.Row {
		t.Helper()
		appender := securitysignal.NewAppenderWith(securitysignal.AppenderConfig{Now: func() time.Time { return now }})
		var row securitysignal.Row
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var err error
			row, err = appender.Append(ctx, tx, platformEntry(now))
			return err
		}); err != nil {
			t.Fatalf("append: %v", err)
		}
		return row
	}
	opened := appendAt(first)
	// A write at the boundary opens the next epoch, behind a link row.
	appendAt(securitysignal.EpochBoundary(securitysignal.PlatformPartition, opened.RecordedAt))

	var links int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signals WHERE signal_type = $1`,
		securitysignal.EpochLinkType).Scan(&links); err != nil {
		t.Fatal(err)
	}
	if links == 0 {
		t.Fatal("the fixture wrote no epoch link row")
	}

	types := []string{securitysignal.EpochLinkType, "platform.sink_changed"}
	rows, err := pool.Query(ctx, rules.DryRunScanSQL, types,
		first.Add(-24*time.Hour), time.Now().UTC().Add(30*24*time.Hour), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	read := 0
	for rows.Next() {
		var (
			eventID    string
			recordedAt time.Time
			canonical  []byte
		)
		if err := rows.Scan(&eventID, &recordedAt, &canonical); err != nil {
			t.Fatal(err)
		}
		read++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if read != 2 {
		t.Fatalf("the dry run read %d rows; want the 2 signals and never the %d link row(s)", read, links)
	}
}
