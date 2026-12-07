package securitysignal

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// LabelCheckpoint is the label of a platform.signal_dropped raised for
// signed chain checkpoints the export could not send (ADR-0058 E4.8b, issue
// 2663): the dropped event type.
const LabelCheckpoint = "chain.checkpoint"

var checkpointDropNamespace = uuid.NewSHA1(uuid.NameSpaceURL, []byte("urn:elitea:security-signal:checkpoint-dropped"))

// IngestCheckpointsDropped stores the platform.signal_dropped of one episode
// of chain checkpoints not sent because the checkpoint signing key is
// missing: labels chain.checkpoint and key_missing, the count and the first
// and last time, no content. The event id is fixed by the episode's start
// and stream, so a retry of the same report stores one row. The audit
// export calls it once per episode (auditexport.ChainCheck.Dropped).
func (i *Ingester) IngestCheckpointsDropped(ctx context.Context, tx pgx.Tx, stream string, count int64, first, last time.Time) error {
	in := Input{
		EventID:     uuid.NewSHA1(checkpointDropNamespace, fmt.Appendf(nil, "%s\x00%d", stream, first.UnixNano())).String(),
		Time:        last,
		Actor:       InputActor{Type: "system", ID: SignalProducerID},
		Type:        TypeSignalDropped,
		Disposition: DispositionObserved,
		Labels:      []string{LabelCheckpoint, ReasonKeyMissing},
		Summary:     &Summary{Count: count, FirstSeen: first, LastSeen: last},
	}
	if _, err := i.Ingest(ctx, tx, in); err != nil {
		i.logDropped(ctx, in, "checkpoint_dropped:"+stream, err)
		return err
	}
	return nil
}
