package securitysignal

// The producer of platform.export_degraded for an expiry loss (ADR-0058
// "Expiry before export", story E4.9, issue 2396): a retention sweeper
// deleted, after the export grace, rows an enabled export sink had not
// received, and recorded the loss in
// elitea_runtime.audit_export_expiry_losses in the delete's transaction.
// Elitea-main's loss monitor (auditexport.LossMonitor) raises one signal
// per loss row, in the transaction that marks the row signalled.
//
// The signal names the stream, the sink and the number of rows; it never
// carries a row of the stream. Its event id is derived from the loss row
// id, so a monitor pass that failed after the ingest and ran again stores
// nothing twice.

import (
	"context"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// TypeExportDegraded is the platform signal of a degraded export.
const TypeExportDegraded = "platform.export_degraded"

// Labels of an expiry loss.
const (
	// LabelSink names the export sink record.
	LabelSink = "sink:"
	// LabelStream names the export stream (admin_audit, run_steps,
	// security_signal).
	LabelStream = "stream:"
	// LabelRows is the number of rows the sink never received.
	LabelRows = "rows:"
	// ReasonExpiredUnexported is the reason of an expiry loss.
	ReasonExpiredUnexported = "expired_unexported"
)

var exportLossNamespace = uuid.MustParse("6c1f7a3e-92d4-5b08-a1e6-3f5d0c9b8e21")

// ExportLoss is one row of elitea_runtime.audit_export_expiry_losses.
type ExportLoss struct {
	ID         int64
	Stream     string
	Sink       string
	Rows       int64
	Oldest     time.Time
	Newest     time.Time
	RecordedAt time.Time
}

// DeriveExportLoss answers the platform.export_degraded of one loss row.
func DeriveExportLoss(l ExportLoss) Input {
	return Input{
		EventID:     uuid.NewSHA1(exportLossNamespace, []byte("expiry_loss:"+strconv.FormatInt(l.ID, 10))).String(),
		Time:        l.RecordedAt,
		Actor:       InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		Type:        TypeExportDegraded,
		Disposition: DispositionObserved,
		Labels: grammarLabels([]string{
			LabelReason + ReasonExpiredUnexported, LabelSink + l.Sink, LabelStream + l.Stream,
			LabelRows + strconv.FormatInt(l.Rows, 10),
		}),
	}
}

// IngestExportLoss ingests the signal of one loss row on tx, the monitor's
// transaction. A refusal (ErrRejected) is counted by the ingester as for
// every producer; the caller still marks the row, so one bad row cannot
// wedge the monitor. Any other error leaves tx unusable for the caller to
// roll back.
func (i *Ingester) IngestExportLoss(ctx context.Context, tx pgx.Tx, l ExportLoss) error {
	in := DeriveExportLoss(l)
	if _, err := i.Ingest(ctx, tx, in); err != nil {
		i.logDropped(ctx, in, "expiry_loss:"+strconv.FormatInt(l.ID, 10), err)
		return err
	}
	return nil
}

// ReasonCredentialRefused is the reason of a sink pause: the receiver
// refused the export's credential (ADR-0058 "A refused credential is an
// outage, not a rejection", story E4.16, issue 2572).
const ReasonCredentialRefused = "credential_refused"

var exportPauseNamespace = uuid.MustParse("1d3a5b7c-9e2f-5c4d-8b6a-0f1e2d3c4b5a")

// ExportPause is the start of one pause episode of an export sink: the
// conditional transition ok -> paused of its record.
type ExportPause struct {
	SinkID   string
	Sink     string
	SinkType string
	// Since is the episode's paused_since; with the sink id it derives the
	// event id, so a retried transaction stores the signal once.
	Since time.Time
}

// DeriveExportPause answers the platform.export_degraded of one pause
// episode. It names the sink and the reason; it never carries the receiver's
// answer or a credential.
func DeriveExportPause(p ExportPause) Input {
	return Input{
		EventID:     uuid.NewSHA1(exportPauseNamespace, []byte("pause:"+p.SinkID+":"+p.Since.UTC().Format(time.RFC3339Nano))).String(),
		Time:        p.Since,
		Actor:       InputActor{Type: "system", ID: SignalProducerID, Role: "subject"},
		Type:        TypeExportDegraded,
		Disposition: DispositionObserved,
		Labels: grammarLabels([]string{
			LabelReason + ReasonCredentialRefused, LabelSink + p.Sink, "sink_type:" + p.SinkType,
		}),
	}
}

// IngestExportPause ingests the signal of one pause episode on tx, the
// transaction of the transition. A refusal (ErrRejected) is counted by the
// ingester; the caller still commits the pause.
func (i *Ingester) IngestExportPause(ctx context.Context, tx pgx.Tx, p ExportPause) error {
	in := DeriveExportPause(p)
	if _, err := i.Ingest(ctx, tx, in); err != nil {
		i.logDropped(ctx, in, "export_pause:"+p.SinkID, err)
		return err
	}
	return nil
}
