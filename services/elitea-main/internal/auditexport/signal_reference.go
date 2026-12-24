package auditexport

// The reference content level of the signal stream (ADR-0058 decision 7,
// story E7.1a, issue 2429).
//
// A sink whose content level is reference (under the platform ceiling)
// gets, on a signal whose locator names a stored step, signal.evidence.ref:
// a signed, expiring capability (securitysignal.ReferenceCodec) that names
// the signal, the run, the step and the side. It is not an address: the
// resolve routes and their permission check (E7.1b, issue 2682) are the only
// way from a token to content. When there is no reference, the signal says
// why with one label:
//
//	content_unavailable:no_step_content  no locator step (a direct /llm call,
//	                                     a desktop local turn, the caller's
//	                                     own turn), a signal of origin client
//	                                     or client_attested (whatever its
//	                                     locator holds), or the step side
//	                                     holds no stored content
//	content_unavailable:expired          the step content expired before
//	                                     the export; the signal goes at the
//	                                     metadata level
//	content_unavailable:no_key           the signing key is missing; never
//	                                     an unsigned token
//	content_unavailable:status_unavailable
//	                                     the step content status could not
//	                                     be read for this batch
//
// A failed status read never stops the sink: the batch is delivered with
// the status_unavailable label on each signal that would have been a
// candidate, and the failure is logged. The signals go at the metadata
// level, which is never wider than the sink asked for. A failed read of
// the ceiling still fails the batch, because the ceiling must never read
// wider than it is.
//
// A token is minted for each send. A batch that is sent again (after a
// failed send) carries new tokens with a later expiry; the event also takes
// a new delivery_seq, so a receiver deduplicates on event_id, never on the
// body.
//
// A sink at the metadata level never gets a reference: any ref on a signal
// is removed for it. The step statuses are one database read per run of
// the batch (securitysignal.PostgresStepStatus), never the object store.
// The labels and the reference are export-time fields: neither is in the
// ledger row or the chain hash.
//
// The excerpt level (E7.2c, issue 2684) builds on this: the effective level
// of each signal is securitysignal.EffectiveContentLevel, and an excerpt is
// only ever added to a signal that gets a reference here.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
)

// SignalReferencer applies a sink's content level to a batch of signal
// events.
type SignalReferencer struct {
	// Signer mints the tokens; nil is a missing key.
	Signer securitysignal.ReferenceSigner
	// Steps reads the step content statuses.
	Steps securitysignal.StepStatusSource
	// Now is the clock of the token's expiry; nil is time.Now.
	Now func() time.Time
	// Logger records a failed status read; nil is slog.Default.
	Logger *slog.Logger
}

// maxSignalLabels is the schema's bound on signal.labels.
const maxSignalLabels = 16

// referenceCandidate is one signal event that a reference could name.
type referenceCandidate struct {
	index    int
	signalID int64
	key      securitysignal.StepKey
}

// Apply sets or removes signal.evidence.ref on each signal event of events
// for a sink with content level sink under the platform ceiling. A batch at
// the metadata level costs no read.
func (r SignalReferencer) Apply(ctx context.Context, ceiling, sink string, events []Event) error {
	var candidates []referenceCandidate
	for i := range events {
		e := &events[i]
		if e.Source != SourceSecuritySignal || e.Signal == nil {
			continue
		}
		// Each sink changes its own copy of the signal.
		sig := *e.Signal
		e.Signal = &sig
		dropReference(e.Signal)
		level := securitysignal.EffectiveContentLevel(securitysignal.ContentLevelInputs{
			Ceiling: ceiling, Sink: sink, ProjectID: projectOf(*e),
		})
		if !securitysignal.CarriesReference(level) {
			continue
		}
		c, ok := candidateOf(i, *e)
		if !ok {
			addContentLabel(e.Signal, securitysignal.ContentUnavailableNoStepContent)
			continue
		}
		candidates = append(candidates, c)
	}
	if len(candidates) == 0 {
		return nil
	}
	if r.Steps == nil {
		return errors.New("the reference level needs a step status source")
	}
	keys := make([]securitysignal.StepKey, len(candidates))
	for i, c := range candidates {
		keys[i] = c.key
	}
	statuses, err := r.Steps.StepContentStatuses(ctx, keys)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		r.logger().WarnContext(ctx, "auditexport: the step content status could not be read; the batch goes without references",
			"signals", len(candidates), "error", err)
		for _, c := range candidates {
			addContentLabel(events[c.index].Signal, securitysignal.ContentUnavailableStatusUnavailable)
		}
		return nil
	}
	codec := securitysignal.ReferenceCodec{Signer: r.Signer}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	for _, c := range candidates {
		s := events[c.index].Signal
		token, unavailable := securitysignal.MintStepReference(codec, securitysignal.ReferenceForExport, c.signalID, c.key, statuses[c.key], now())
		if token == "" {
			addContentLabel(s, unavailable)
			continue
		}
		ev := SignalEvidence{Ref: token}
		if s.Evidence != nil {
			ev.Digest = s.Evidence.Digest
		}
		s.Evidence = &ev
	}
	return nil
}

// candidateOf reads what a reference of event e names: its ledger row id,
// its project, its run (correlation_id) and its locator step. ok is false
// when any is missing, and always for a signal a client assembled or a
// desktop attested: such a signal never carries a reference or an excerpt,
// whatever its locator holds (ADR-0058 E7, issue 3661). Both the reference
// and the excerpt steps pick their candidates here.
func candidateOf(index int, e Event) (referenceCandidate, bool) {
	if e.Signal == nil || clientOrigin(e.Signal.Origin) {
		return referenceCandidate{}, false
	}
	id, ok := signalRowID(e)
	if !ok || e.Signal.Locator == nil || e.Correlation == nil {
		return referenceCandidate{}, false
	}
	key, ok := securitysignal.StepReferenceKey(projectOf(e), e.Correlation.CorrelationID, e.Signal.Locator.StepRef)
	if !ok {
		return referenceCandidate{}, false
	}
	return referenceCandidate{index: index, signalID: id, key: key}, true
}

// clientOrigin is true for the origins whose content the platform never
// stored as a trusted step: client and client_attested.
func clientOrigin(origin string) bool {
	return origin == securitysignal.OriginClient || origin == securitysignal.OriginClientAttested
}

// signalRowID is the ledger row id of a signal event ("security_signal:<id>").
func signalRowID(e Event) (int64, bool) {
	raw, ok := strings.CutPrefix(e.ref, string(SourceSecuritySignal)+":")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	return id, err == nil && id > 0
}

// projectOf is the project of an event: the zero value for the platform and for
// an event that names none.
func projectOf(e Event) objectids.ProjectID {
	if e.Tenant.ProjectGUID == nil {
		return objectids.ProjectID{}
	}
	id, err := objectids.ParseProjectID(*e.Tenant.ProjectGUID)
	if err != nil {
		return objectids.ProjectID{}
	}
	return id
}

// dropReference removes any ref from a signal: a reference is the export's
// to add, for a sink at the reference level only.
func dropReference(s *Signal) {
	if s.Evidence == nil || s.Evidence.Ref == "" {
		return
	}
	if s.Evidence.Digest == "" {
		s.Evidence = nil
		return
	}
	s.Evidence = &SignalEvidence{Digest: s.Evidence.Digest}
}

func (r SignalReferencer) logger() *slog.Logger {
	if r.Logger != nil {
		return r.Logger
	}
	return slog.Default()
}

// addContentLabel sets content_unavailable:<reason>. It never removes a
// label the signal was recorded with: an earlier content_unavailable label
// is replaced, and a signal already at the schema's 16 labels with none
// goes without the reason (its missing evidence.ref still says there is no
// reference).
func addContentLabel(s *Signal, reason string) {
	label := securitysignal.LabelContentUnavailable + reason
	labels := make([]string, 0, len(s.Labels)+1)
	for _, l := range s.Labels {
		if !strings.HasPrefix(l, securitysignal.LabelContentUnavailable) {
			labels = append(labels, l)
		}
	}
	if len(labels) >= maxSignalLabels {
		s.Labels = labels
		return
	}
	s.Labels = append(labels, label)
}

// exportContentCeiling is the Security Signals key content_level_ceiling:
// the saved value, else the chart's boot default, else metadata. A value
// the save path would refuse reads as the default. A database without the
// configuration table reads the default; any other error fails the batch,
// so the ceiling is never read wider than it is.
func exportContentCeiling(ctx context.Context, db RowQuerier) (string, error) {
	values := platformconfig.Values{}
	var raw []byte
	err := db.QueryRow(ctx, signalSettingSQL, signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsContentLevelCeiling).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows), platformconfig.UndefinedTable(err):
	case err != nil:
		return "", fmt.Errorf("read the content level ceiling: %w", err)
	default:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			values[signalconfig.KeySecuritySignalsContentLevelCeiling] = decoded
		}
	}
	return signalconfig.SecuritySignalSettingsFromValues(values).ContentLevelCeiling, nil
}

// applyContentLevel reads the platform ceiling and applies the sink's
// level to the batch. A sink at metadata reads nothing but still loses any
// ref an event carries. A project sink is also capped by the project sink
// content ceiling (E4.13a): the lower of the two ceilings applies.
func (r *AuditEventsRelay) applyContentLevel(ctx context.Context, sinkLevel string, scope SinkScope, events []Event) error {
	referencer := SignalReferencer{}
	if r.cfg.Referencer != nil {
		referencer = *r.cfg.Referencer
	}
	if referencer.Logger == nil {
		referencer.Logger = r.cfg.Logger
	}
	if referencer.Steps == nil {
		referencer.Steps = securitysignal.PostgresStepStatus{DB: r.db}
	}
	ceiling := securitysignal.ContentLevelMetadata
	if securitysignal.CarriesReference(sinkLevel) {
		read, err := exportContentCeiling(ctx, r.db)
		if err != nil {
			return err
		}
		ceiling = read
		if scope.Project() != 0 {
			project, err := projectSinkContentCeiling(ctx, r.db)
			if err != nil {
				return err
			}
			ceiling = lowerContentLevel(ceiling, project)
		}
	}
	if err := referencer.Apply(ctx, ceiling, sinkLevel, events); err != nil {
		return err
	}
	// The excerpt level (E7.2c) adds to the signals that got a reference.
	excerpter := SignalExcerpter{}
	if r.cfg.Excerpter != nil {
		excerpter = *r.cfg.Excerpter
	}
	if excerpter.Logger == nil {
		excerpter.Logger = r.cfg.Logger
	}
	if excerpter.Steps == nil {
		excerpter.Steps = PostgresExcerptSteps{DB: r.db}
	}
	if excerpter.Switches == nil {
		excerpter.Switches = PostgresExcerptSwitches{DB: r.db}
	}
	return excerpter.Apply(ctx, ceiling, sinkLevel, events)
}
