// Package chainlinktest plants signed chain re-anchor links
// (elitea_runtime.audit_chain_links, shared 0352) for the verifier tests of
// ADR-0058 E4.15b: the audit trail, security audit, run step and signal
// ledger verifiers and the scheduled verifier plant a link the same way.
package chainlinktest

import (
	"context"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
)

// KeyID is the id of the test checkpoint key.
const KeyID = "checkpoint-test"

// Keys is a test checkpoint key: Sign signs a link as the re-anchor does,
// and it is the chainlink.KeySource (and securitysignal.LinkKeySource) of
// its public key.
type Keys struct {
	ID      string
	Private ed25519.PrivateKey
}

// NewKeys generates a test key.
func NewKeys(t testing.TB) Keys {
	t.Helper()
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return Keys{ID: KeyID, Private: private}
}

// EpochLinkPublicKeys implements chainlink.KeySource.
func (k Keys) EpochLinkPublicKeys() ([]chainlink.PublicKey, error) {
	return []chainlink.PublicKey{{ID: k.ID, Key: k.Private.Public().(ed25519.PublicKey)}}, nil
}

// Exec is what Plant writes through.
type Exec interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Link is one link to plant. Forge corrupts its signature after signing.
// Gap also records the acknowledged break in the export's chain state as a
// missing range (reason row_missing), as the export's chain check records
// one at the next stored row.
type Link struct {
	Stream, Partition string
	Break, Ack        chainlink.Position
	Forge             bool
	Gap               bool
}

// Plant inserts a link signed with k (Forge: with a corrupted signature)
// and returns its id.
func (k Keys) Plant(t testing.TB, db Exec, l Link) int64 {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := chainlink.Link{Stream: l.Stream, Partition: l.Partition, Break: l.Break, Acknowledged: l.Ack,
		Reason: "test re-anchor", KeyID: k.ID, CreatedAt: at}
	sig := ed25519.Sign(k.Private, chainlink.Message(row.Fields()))
	if l.Forge {
		sig[0] ^= 0xff
	}
	var id int64
	if err := db.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.audit_chain_links
       (stream, partition_key, since_epoch, break_sequence, acknowledged_at_epoch, acknowledged_at_sequence,
        acknowledged_by_surrogate, reason, key_id, signature, created_at)
VALUES ($1, $2, $3, $4, $5, $6, gen_random_uuid(), $7, $8, $9, $10)
RETURNING id`, l.Stream, l.Partition, l.Break.Epoch, l.Break.Sequence, l.Ack.Epoch, l.Ack.Sequence,
		row.Reason, row.KeyID, sig, at).Scan(&id); err != nil {
		t.Fatalf("plant a chain link: %v", err)
	}
	if l.Gap {
		var unused int
		if err := db.QueryRow(context.Background(), `
INSERT INTO elitea_runtime.audit_export_chain_state
       (stream, partition_key, status, since_epoch, broken_since_sequence, signal_event_id, reason,
        acknowledged_at_epoch, acknowledged_at_sequence, link_id)
VALUES ($1, $2, 'broken', $3, $4, gen_random_uuid()::text, 'row_missing', $5, $6, $7)
RETURNING 1`, l.Stream, l.Partition, l.Break.Epoch, l.Break.Sequence, l.Ack.Epoch, l.Ack.Sequence, id).Scan(&unused); err != nil {
			t.Fatalf("record the gap of a chain link: %v", err)
		}
	}
	return id
}
