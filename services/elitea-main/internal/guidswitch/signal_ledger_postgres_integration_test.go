package guidswitch_test

// The switch and the signal ledger (ADR-0068, shared 0433): the old chains
// of the partitions named by numbers are closed, the head of each says which
// GUID it is closed to, the new chain of that GUID follows the closure, and
// the verifier accepts the old and the new rows of one table.

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// writeOldSignals writes n rows of the old form (the project number in the
// canonical form and the columns) to the partition named by the number.
func writeOldSignals(t *testing.T, pool *pgxpool.Pool, project int64, n int) {
	t.Helper()
	ctx := context.Background()
	partition := fmt.Sprint(project)
	prev := securityaudit.ZeroHash
	_, err := pool.Exec(ctx, `INSERT INTO elitea_runtime.security_signal_heads (partition) VALUES ($1)`, partition)
	require.NoError(t, err)
	typ, disposition := "access.authz_denied", securitysignal.DispositionRejected
	if project == 0 {
		typ, disposition = "platform.sink_changed", securitysignal.DispositionObserved
	}
	for i := 1; i <= n; i++ {
		at := time.Date(2026, 12, 2, 9, 0, i, 0, time.UTC)
		c := securitysignal.LegacyCanonical{
			Form: securitysignal.LegacyCanonicalForm, Partition: partition, Epoch: 1, PartitionSeq: int64(i),
			EventID: uuid.NewString(), Time: at.Format("2006-01-02T15:04:05.000000Z"), ProjectID: project,
			Signal: securitysignal.Signal{Type: typ, TaxonomyVersion: securitysignal.TaxonomyVersion,
				Category: strings.SplitN(typ, ".", 2)[0], Severity: securitysignal.SeverityLow,
				DefaultSeverity: securitysignal.SeverityLow, Disposition: disposition,
				Attribution: "resolved", Origin: "server"},
		}
		raw, err := json.Marshal(c)
		require.NoError(t, err)
		hash := securityaudit.ChainHash(prev, raw)
		require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_signals (partition, epoch, partition_seq, event_id, project_id, signal_type, category, severity, occurred_at, canonical, prev_hash, hash)
VALUES ($1, 1, $2, $3::uuid, $4, $5, $6, 'low', $7, $8, $9, $10)`,
				partition, i, c.EventID, project, typ, c.Signal.Category, at, raw, prev[:], hash[:]); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE elitea_runtime.security_signal_heads SET last_seq = $2, last_hash = $3 WHERE partition = $1`, partition, i, hash[:])
			return err
		}))
		prev = hash
	}
}

func mustProject(t *testing.T, text string) objectids.ProjectID {
	t.Helper()
	id, err := objectids.ParseProjectID(text)
	require.NoError(t, err)
	return id
}

func verifiedRows(t *testing.T, pool *pgxpool.Pool, partition string) int64 {
	t.Helper()
	ctx := context.Background()
	var report securitysignal.PartitionReport
	require.NoError(t, pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		report, err = securitysignal.VerifyPartition(ctx, tx, partition, nil)
		return err
	}))
	require.Nil(t, report.Break, "partition %s", partition)
	var n int64
	for _, e := range report.Epochs {
		n += e.Checked
	}
	return n
}

func TestTheSwitchClosesTheSignalChainsAndTheyVerifyFromEndToEnd(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	writeOldSignals(t, pool, 0, 2)
	writeOldSignals(t, pool, 1, 3)
	writeOldSignals(t, pool, 99, 1) // a project the mapping does not know
	projectGUID := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)

	o, _ := auditOptions(t, pool)
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	require.Equal(t, projectGUID, scalar[string](t, pool, `SELECT closed_to FROM elitea_runtime.security_signal_heads WHERE partition = '1'`))
	require.Equal(t, guidswitch.NilGUID, scalar[string](t, pool, `SELECT closed_to FROM elitea_runtime.security_signal_heads WHERE partition = '0'`))
	require.Equal(t, guidswitch.NilGUID, scalar[string](t, pool, `SELECT closed_to FROM elitea_runtime.security_signal_heads WHERE partition = '99'`), "a project the mapping does not know is closed to the nil GUID")
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_chain_closures`))
	require.Equal(t, 6, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signals`), "no old row was changed or removed")

	// The old chains verify as they are; the new chain of the project follows the
	// closure and starts with the hash the old chain ended with.
	require.EqualValues(t, 3, verifiedRows(t, pool, "1"))
	require.EqualValues(t, 2, verifiedRows(t, pool, "0"))
	row := securitysignal.PartitionFor(mustProject(t, projectGUID))
	require.Equal(t, projectGUID, row)
	require.Equal(t, scalar[string](t, pool, `SELECT encode(last_hash, 'hex') FROM elitea_runtime.security_signal_heads WHERE partition = '1'`),
		scalar[string](t, pool, `SELECT encode(last_hash, 'hex') FROM elitea_runtime.security_signal_chain_closures WHERE last_seq = 3`))

	// Running the switch again closes nothing twice.
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))
	require.Equal(t, 3, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_chain_closures`))
}

func TestTheClosingRefusesADatabaseWithoutTheStorageOfTheNewSignalChains(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	writeOldSignals(t, pool, 1, 1)
	exec(t, pool, `ALTER TABLE elitea_runtime.security_signal_heads DROP COLUMN closed_to`)
	o, _ := auditOptions(t, pool)
	err := guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o)
	require.ErrorIs(t, err, guidswitch.ErrNewLedgerStorageMissing)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.security_signal_chain_closures`), "no old chain ends at a chain that nothing writes")
}

func TestTheRunReportRefusesADatabaseWithoutTheStorageOfTheNewStepChains(t *testing.T) {
	pool, _, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, pool, `ALTER TABLE elitea_runtime.run_steps DROP COLUMN project_guid CASCADE`)
	o, _ := auditOptions(t, pool)
	err := guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o)
	require.ErrorIs(t, err, guidswitch.ErrNewLedgerStorageMissing)
}
