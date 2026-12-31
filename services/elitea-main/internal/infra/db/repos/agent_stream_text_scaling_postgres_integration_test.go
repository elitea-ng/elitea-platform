package repos

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/jackc/pgx/v5"
)

// The append of streamed text (#4883): `SET content = content || $2` writes
// the whole stored text again for each append, so the bytes the database
// writes for N appends grow with N squared, not with N. The measure is the
// size of the text table (with its TOAST table and indexes) inside ONE
// transaction: every version of the row stays in the files until the
// transaction ends, so the growth is the sum of the sizes of the versions
// written. It counts bytes, not seconds, so a busy machine does not change
// it. The appends are cumulative: the sizes are read after 10, 100, 1,000 and
// 3,000 appends of 16 bytes (10,000 appends would write about 800 MB).
func TestPostgresProvisionalTextAppendBytesGrowLinearlyWithTheNumberOfAppends(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedCurrentActivitySchemas(t, pool)
	const (
		conversationID   = "10000000-0000-4000-8000-000000000091"
		responseID       = "20000000-0000-4000-8000-000000000091"
		clientGeneration = "30000000-0000-4000-8000-000000000091"
	)
	admitted := admitPostgresAgentExecution(t, pool, conversationID, responseID, clientGeneration)
	seedCurrentAgentResponseGroup(t, pool, conversationID, responseID, clientGeneration, admitted.ExecutionID)
	store, err := newPostgresSharedStore(pool)
	if err != nil {
		t.Fatal(err)
	}
	projector := postgresCurrentAgentTextProjector{}
	counts := []int{10, 100, 1000, 3000}
	sizes := make([]int64, 0, len(counts)+1)
	errRolledBack := errors.New("rolled back on purpose")
	err = store.WithinTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadWrite},
		func(tx sqlExecutor) error {
			size := func() (int64, error) {
				var bytes int64
				err := tx.QueryRow(t.Context(), tq(
					`SELECT pg_total_relation_size('p_00000000000000000000000000000001.chat_messages_text'::regclass)`)).
					Scan(&bytes)
				return bytes, err
			}
			base, err := size()
			if err != nil {
				return err
			}
			sizes = append(sizes, base)
			done := 0
			for _, target := range counts {
				for ; done < target; done++ {
					sum := sha256.Sum256([]byte(fmt.Sprint(done)))
					frame := currentAgentTextFrame(admitted.ExecutionID, conversationID, responseID,
						clientGeneration, hex.EncodeToString(sum[:8]))
					if err := projector.projectAgentTextDelta(t.Context(), tx, objectids.ProjectIDFromTestNumber(1), frame); err != nil {
						return err
					}
				}
				bytes, err := size()
				if err != nil {
					return err
				}
				sizes = append(sizes, bytes)
			}
			return errRolledBack
		})
	if !errors.Is(err, errRolledBack) {
		t.Fatal(err)
	}
	written := make([]int64, len(counts))
	for i := range counts {
		written[i] = sizes[i+1] - sizes[0]
		t.Logf("%5d appends: %d bytes written", counts[i], written[i])
	}
	// From 100 appends on (below that the size is a few pages), a tenfold
	// number of appends may write at most 1.7 times ten times the bytes, and
	// a threefold number at most 1.7 times three times.
	expectedScalingFailure(t, "#4842 (a bound on the rewrite of the stored text; the worker batching of #4841 sends fewer appends but each one still rewrites the whole text)", func() error {
		for i := 1; i < len(counts); i++ {
			factor := float64(counts[i]) / float64(counts[i-1])
			if growth := float64(written[i]) / float64(written[i-1]); growth > 1.7*factor {
				return fmt.Errorf("%d to %d appends wrote %.1f times the bytes (allowed %.1f)",
					counts[i-1], counts[i], growth, 1.7*factor)
			}
		}
		return nil
	})
}

// expectedScalingFailure runs a scaling check that is known to fail until the
// issue named in fixedBy lands. The failure is logged. When the check passes,
// the mark is out of date: the test fails and says to remove it.
func expectedScalingFailure(t *testing.T, fixedBy string, check func() error) {
	t.Helper()
	err := check()
	if err == nil {
		t.Fatalf("the cost now grows within its bound: remove the expected-failure mark (it waited for %s)", fixedBy)
	}
	t.Logf("expected failure until %s: %v", fixedBy, err)
}
