package securitysignal

// The export relay's producer of platform.chain_broken (ADR-0058 decision 6
// "Gap detection at the receiver", story E4.8a, issue 2395): before it sends
// a batch, the audit export relay checks that each row links to the row
// before it in its chain partition. On a break it records the break in
// elitea_runtime.audit_export_chain_state and, when that insert is the
// first, raises one platform.chain_broken in the same transaction, then
// keeps sending. The scheduled verifier (E3.12, chain_verifier.go) raises
// the same type from its Main routine, with the label chain: in place of
// stream:.
//
// The signal names the stream, the chain partition, the epoch (signal
// ledger only) and the sequence of the first row outside the chain, and a
// fixed reason code. It never carries row content. Its event id is derived
// from that position, so a raise whose transaction failed and ran again
// stores nothing twice.

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TypeChainBroken is the platform signal of a chain break.
const TypeChainBroken = "platform.chain_broken"

// Labels of a chain break.
const (
	// LabelPartition names the chain partition.
	LabelPartition = "partition:"
	// LabelEpoch names the ledger epoch (the security_signal stream only).
	LabelEpoch = "epoch:"
	// LabelSequence is the sequence of the first row outside the chain.
	LabelSequence = "sequence:"
)

// Reasons of a chain break the export relay finds.
const (
	// ReasonChainLinkMismatch: a row's prev_hash is not the hash of the row
	// before it.
	ReasonChainLinkMismatch = "link_mismatch"
	// ReasonChainRowMissing: the row before it is missing (a sequence gap).
	ReasonChainRowMissing = "row_missing"
	// ReasonChainEpochLink: the epoch link at the start of the epoch does
	// not verify, or does not match the previous epoch.
	ReasonChainEpochLink = "epoch_link"
)

var chainBreakNamespace = uuid.MustParse("0b6d7f2e-41c9-5e83-9a17-c25e8d3f4a90")

// ChainBreak is one row of elitea_runtime.audit_export_chain_state with the
// status broken.
type ChainBreak struct {
	Stream    string
	Partition string
	// Epoch is the ledger epoch; 0 on the streams without epochs.
	Epoch    int64
	Sequence int64
	Reason   string
	At       time.Time
}

// ChainBreakEventID is the event id of the signal of b: the same position
// always gives the same id.
func ChainBreakEventID(b ChainBreak) string {
	key := b.Stream + "\x00" + b.Partition + "\x00" + strconv.FormatInt(b.Epoch, 10) + "\x00" + strconv.FormatInt(b.Sequence, 10)
	return uuid.NewSHA1(chainBreakNamespace, []byte(key)).String()
}

// DeriveChainBreak answers the platform.chain_broken of one break.
func DeriveChainBreak(b ChainBreak) Input {
	labels := []string{
		LabelReason + b.Reason, LabelStream + b.Stream, LabelPartition + b.Partition,
		LabelSequence + strconv.FormatInt(b.Sequence, 10),
	}
	if b.Epoch > 0 {
		labels = append(labels, LabelEpoch+strconv.FormatInt(b.Epoch, 10))
	}
	return Input{
		EventID:     ChainBreakEventID(b),
		Time:        b.At,
		Actor:       InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		Type:        TypeChainBroken,
		Disposition: DispositionObserved,
		Labels:      grammarLabels(labels),
	}
}

// IngestChainBreak ingests the signal of one break on tx, the transaction
// that recorded it. Any error leaves tx unusable for the caller to roll back,
// so the break is recorded only together with its signal.
func (i *Ingester) IngestChainBreak(ctx context.Context, tx pgx.Tx, b ChainBreak) error {
	in := DeriveChainBreak(b)
	if _, err := i.Ingest(ctx, tx, in); err != nil {
		i.logDropped(ctx, in, "chain_break:"+b.Stream+":"+b.Partition, err)
		return err
	}
	return nil
}
