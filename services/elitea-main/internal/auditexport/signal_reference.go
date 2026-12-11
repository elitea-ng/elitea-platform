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
//	                                     own turn), or the step side holds
//	                                     no stored content
//	content_unavailable:expired          the step content expired before
//	                                     the export; the signal goes at the
//	                                     metadata level
//	content_unavailable:no_key           the signing key is missing; never
//	                                     an unsigned token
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
		return err
	}
	codec := securitysignal.ReferenceCodec{Signer: r.Signer}
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	for _, c := range candidates {
		s := events[c.index].Signal
		switch statuses[c.key] {
		case securitysignal.StepContentStored:
		case securitysignal.StepContentExpired:
			addContentLabel(s, securitysignal.ContentUnavailableExpired)
			continue
		default:
			addContentLabel(s, securitysignal.ContentUnavailableNoStepContent)
			continue
		}
		token, err := codec.Mint(c.signalID, c.key.RunID, c.key.StepID, c.key.Side, now())
		if err != nil {
			// A missing key, or an id the token cannot hold: no token,
			// never an unsigned one.
			addContentLabel(s, securitysignal.ContentUnavailableNoKey)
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
// when any is missing.
func candidateOf(index int, e Event) (referenceCandidate, bool) {
	id, ok := signalRowID(e)
	project := projectOf(e)
	if !ok || project <= 0 || e.Signal.Locator == nil || e.Correlation == nil || e.Correlation.CorrelationID == "" {
		return referenceCandidate{}, false
	}
	step, side, ok := securitysignal.ParseStepRef(e.Signal.Locator.StepRef)
	if !ok {
		return referenceCandidate{}, false
	}
	return referenceCandidate{index: index, signalID: id, key: securitysignal.StepKey{
		ProjectID: project, RunID: e.Correlation.CorrelationID, StepID: step, Side: side,
	}}, true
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

func projectOf(e Event) int64 {
	if e.Tenant.ProjectID == nil {
		return 0
	}
	return *e.Tenant.ProjectID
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

// addContentLabel adds content_unavailable:<reason>. A signal already at
// the schema's 16 labels gives up its last one: the reason is what a
// receiver needs to read a missing reference.
func addContentLabel(s *Signal, reason string) {
	label := securitysignal.LabelContentUnavailable + reason
	labels := make([]string, 0, len(s.Labels)+1)
	labels = append(labels, s.Labels...)
	if len(labels) >= maxSignalLabels {
		labels = labels[:maxSignalLabels-1]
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
// ref an event carries.
func (r *AuditEventsRelay) applyContentLevel(ctx context.Context, sinkLevel string, events []Event) error {
	referencer := SignalReferencer{}
	if r.cfg.Referencer != nil {
		referencer = *r.cfg.Referencer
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
	}
	return referencer.Apply(ctx, ceiling, sinkLevel, events)
}
