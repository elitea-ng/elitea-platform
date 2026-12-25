package auditexport

// "Send test event" and the settings read of the administrator sink routes
// (ADR-0058 section 6 "Test", story E4.3b, issue 2662).
//
// SinkTester sends one platform.sink_test event to one sink record. The
// event is built here, with a fresh event_id; it is not a ledger row
// (securitysignal refuses the type), it carries no chain object, and it
// is never written to the dead letters: the raw sink is sent once,
// outside the relay pipeline (Wrap), so a refusal is shown and never
// retried or recorded.
//
// The sink is the real instance: an administrator record is built from
// its sealed secrets by the factory's buildSealed (the same guarded
// client, format, framing and authenticators as the export), behind the
// allowlist check (TargetCheckedSink), with one try. The secrets are
// opened, used and dropped inside Main.
//
// The event takes the sink's next delivery_seq under the sink lock, as a
// checkpoint does (checkpoint.go), so a receiver's gap check stays whole.
// A value is recorded only when the receiver accepted the event.
//
// The operator switch (main.auditExport.administratorSinks.enabled) off
// refuses every test with administrator_sinks_disabled, as it refuses a
// create or an update. A record with enabled=false can be tested: that is
// the check before an administrator enables it.
//
// One test per sink per TestInterval (10 seconds) on each replica: a second
// request in the window is refused with sink_test_rate_limited. The limit
// is held in memory, so with N replicas a sink takes at most N tests per
// window. Every test is audited: one
// config.changed security audit event (action audit_export.sink.tested,
// the status code as a reason code) and one admin audit row.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionSinkTested is the security audit action of a sink test.
const ActionSinkTested = "audit_export.sink.tested"

// SinkTestType is the signal type of the test event.
const SinkTestType = "platform.sink_test"

// TestInterval is the least time between two tests of one sink.
const TestInterval = 10 * time.Second

// The refusals of a test.
const (
	SinkErrTestRateLimited = "sink_test_rate_limited"
	SinkErrTestUnavailable = "sink_test_unavailable"
)

// The outcomes of a test.
const (
	SinkTestDelivered = "delivered"
	SinkTestRefused   = "refused"
	SinkTestFailed    = "failed"
)

// SinkTestResult is what a test shows: the receiver's status code (0 when
// no answer came) and a short, secret-free text.
type SinkTestResult struct {
	SinkID      string
	EventID     string
	Outcome     string
	Status      int
	Message     string
	DeliverySeq int64
	TestedAt    time.Time
}

// SinkTester sends the test event.
type SinkTester struct {
	DB BackfillDB
	// Factory builds the sink exactly as the export does (Pipeline,
	// Identity and Environment unused). Its Secrets open the sealed
	// secrets; its Targets is the allowlist.
	Factory *SinkFactory
	// AdminAudit records the admin audit row of each test. Required.
	AdminAudit audit.Recorder
	// Appender defaults to securityaudit.NewPostgresAppender("elitea-main").
	Appender auditAppender
	// Timeout bounds the send; default DefaultExportTimeout.
	Timeout time.Duration
	// Enabled is the operator switch of administrator sinks; nil is on.
	Enabled func() bool
	// Now is the clock of the rate limit (tests).
	Now func() time.Time

	mu   sync.Mutex
	last map[string]time.Time
}

const testSinkSQL = `
SELECT id::text, name, type, origin, coalesce(target, ''), format, framing, max_batch_bytes, auth_mode, options, version, delivery_seq_next,
       coalesce(project_id, '00000000-0000-0000-0000-000000000000'::uuid)
  FROM elitea_runtime.audit_export_sinks
 WHERE id = $1 AND type <> 'internal'`

func (t *SinkTester) now() time.Time {
	if t.Now != nil {
		return t.Now()
	}
	return time.Now()
}

// reserve takes the sink's slot of the rate limit.
func (t *SinkTester) reserve(sinkID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := t.now()
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	if at, ok := t.last[sinkID]; ok && now.Sub(at) < TestInterval {
		return false
	}
	for id, at := range t.last {
		if now.Sub(at) >= TestInterval {
			delete(t.last, id)
		}
	}
	t.last[sinkID] = now
	return true
}

// SinkTestEvent is the platform.sink_test envelope with eventID and seq.
func SinkTestEvent(eventID string, seq int64, at time.Time) Event {
	return projectSinkTestEvent(eventID, seq, at, objectids.ProjectID{})
}

// projectSinkTestEvent is the test event of a sink of project (the zero id: a
// platform sink, the platform partition): a project sink's test names its
// own project, so it never carries the platform tenant.
func projectSinkTestEvent(eventID string, seq int64, at time.Time, project objectids.ProjectID) Event {
	return Event{
		Schema: SchemaVersion, EventID: eventID, Time: at.UTC().Format(time.RFC3339Nano),
		Source: SourceSecuritySignal, EventType: string(SourceSecuritySignal) + "." + SinkTestType,
		DeliverySeq: &seq,
		Signal: &Signal{Type: SinkTestType, TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "platform",
			Severity: string(securitysignal.SeverityInfo)},
		Tenant:  TenantOf(project),
		Actor:   Actor{Type: "system", ID: "system", Role: "affected"},
		Action:  SinkTestType,
		Outcome: OutcomeSuccess,
		Details: map[string]any{},
	}
}

// Test sends the test event to sinkID and answers what the receiver said.
// A refusal of the sink (not found, rate limited, no build) is a
// *SinkError; an answer of the receiver, a 4xx or 5xx included, is a
// result.
func (t *SinkTester) Test(ctx context.Context, sinkID string, actor SinkActor) (SinkTestResult, error) {
	if t != nil && t.Enabled != nil && !t.Enabled() {
		return SinkTestResult{}, sinkError(SinkErrAdministratorSinksDisabled, "administrator export sinks are disabled by the operator (main.auditExport.administratorSinks.enabled)", nil)
	}
	return t.test(ctx, sinkID, actor, objectids.ProjectID{})
}

// test sends the test event. project is the project of a project sink's
// test (ProjectSinkService.Test): only that project's record is tested,
// and the administrator switch does not apply to it.
func (t *SinkTester) test(ctx context.Context, sinkID string, actor SinkActor, project objectids.ProjectID) (SinkTestResult, error) {
	if t == nil || t.DB == nil || t.Factory == nil || t.AdminAudit == nil {
		return SinkTestResult{}, errors.New("auditexport: the sink tester needs a database, a sink factory and an admin audit recorder")
	}
	if !actor.UserID.Valid() {
		return SinkTestResult{}, sinkError(SinkErrNoActor, "a sink test needs the acting user", ErrNoActor)
	}
	record, _, err := t.readRecord(ctx, sinkID)
	if err != nil {
		return SinkTestResult{}, err
	}
	if project.Valid() != (record.Origin == SinkOriginProject) || (project.Valid() && record.ProjectID != project) {
		// A project's test reaches its own sinks only; the admin test
		// never sends a project sink a platform-partition event.
		return SinkTestResult{}, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	if record.environment() {
		return SinkTestResult{}, sinkError(SinkErrTestUnavailable, "an environment sink is tested by its operator, not from the console", nil)
	}
	if !t.reserve(record.ID) {
		return SinkTestResult{}, sinkError(SinkErrTestRateLimited, fmt.Sprintf("a sink is tested at most once every %s on each replica", TestInterval), nil)
	}
	built, err := t.Factory.buildRaw(ctx, record)
	if err != nil {
		// The build error names the sink and the field, never a value
		// (buildSealed, buildWebhook); it is logged, not returned.
		t.Factory.logger().Warn("auditexport: a sink test could not build the sink", "sink", record.Name, "err", err)
		return SinkTestResult{}, sinkError(SinkErrTestUnavailable, "the sink cannot be built: check its secrets and the vault master key", nil)
	}
	if built.close != nil {
		defer func() { _ = built.close(context.WithoutCancel(ctx)) }()
	}
	sink := built.sink
	if TargetChecked(record.Origin) {
		sink = TargetCheckedSink{Sink: sink, Policy: t.Factory.targets, Target: TargetSink{
			Origin: record.Origin, Type: record.Type, Target: record.Target, AuthMode: record.AuthMode, Options: record.Options, Credentials: built.credentials,
		}}
	}
	sink = oneTry(sink)
	unlock, err := waitSinkLock(ctx, t.DB, record.Name, backfillLockWait)
	if err != nil {
		return SinkTestResult{}, err
	}
	defer unlock()
	_, counter, err := t.readRecord(ctx, record.ID)
	if err != nil {
		return SinkTestResult{}, err
	}
	at := t.now()
	event := projectSinkTestEvent(uuid.NewString(), counter+1, at, project)
	timeout := t.Timeout
	if timeout <= 0 {
		timeout = DefaultExportTimeout
	}
	sendCtx, cancel := context.WithTimeout(ctx, timeout)
	sendErr := sink.Send(withSinkAckHold(sendCtx, t.DB, record.ID), []Event{event})
	cancel()
	result := SinkTestResult{SinkID: record.ID, EventID: event.EventID, DeliverySeq: counter + 1, TestedAt: at.UTC()}
	result.Outcome, result.Status, result.Message = testOutcome(sendErr)
	if err := t.record(context.WithoutCancel(ctx), record, counter, result, actor); err != nil {
		if result.Outcome != SinkTestDelivered {
			return SinkTestResult{}, err
		}
		// The receiver has the event: show its answer, not a store
		// failure, so the administrator does not send it again. The
		// counter did not move; the next event the relay numbers takes the
		// same delivery_seq, which a receiver's gap check sees as a
		// duplicate of a test event, not as a gap.
		t.Factory.logger().Error("auditexport: a delivered sink test could not be recorded", "sink", record.Name, "err", err)
	}
	if result.Outcome != SinkTestDelivered {
		result.DeliverySeq = 0
	}
	action := fmt.Sprintf("tested export sink %s: %s", record.Name, result.Message)
	status := int32(200)
	t.AdminAudit.Record(ctx, audit.Event{
		Timestamp: at.UTC(), UserGUID: audit.UserGUID(actor.UserID), EventType: audit.EventTypeAPI,
		Action: action, StatusCode: &status, EntityType: sinkResourceType, EntityName: record.Name,
	})
	return result, nil
}

func (t *SinkTester) readRecord(ctx context.Context, sinkID string) (StoredSink, int64, error) {
	var (
		s       StoredSink
		options []byte
		counter int64
	)
	err := t.DB.QueryRow(ctx, testSinkSQL, sinkRowID(sinkID)).Scan(&s.ID, &s.Name, &s.Type, &s.Origin, &s.Target, &s.Format, &s.Framing,
		&s.MaxBatchBytes, &s.AuthMode, &options, &s.Version, &counter, &s.ProjectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return StoredSink{}, 0, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	if err != nil {
		return StoredSink{}, 0, fmt.Errorf("read the export sink: %w", err)
	}
	s.Options = map[string]any{}
	if len(options) > 0 {
		if err := json.Unmarshal(options, &s.Options); err != nil {
			return StoredSink{}, 0, fmt.Errorf("sink %q: options are not a JSON object", s.Name)
		}
	}
	return s, counter, nil
}

// record writes the audit event of the test and, when the receiver took
// the event, moves the sink's delivery_seq counter past it.
func (t *SinkTester) record(ctx context.Context, sink StoredSink, counter int64, result SinkTestResult, actor SinkActor) error {
	appender := t.Appender
	if appender == nil {
		a, err := securityaudit.NewPostgresAppender("elitea-main")
		if err != nil {
			return fmt.Errorf("the audit appender: %w", err)
		}
		appender = a
	}
	return pgx.BeginFunc(ctx, t.DB, func(tx pgx.Tx) error {
		if result.Outcome == SinkTestDelivered {
			var now int64
			if err := tx.QueryRow(ctx, lockSinkCounterSQL, sink.ID).Scan(&now); err != nil {
				return fmt.Errorf("lock the export sink counter: %w", err)
			}
			if now == counter {
				if _, err := tx.Exec(ctx, advanceCounterSQL, sink.ID, counter+1); err != nil {
					return fmt.Errorf("advance the export sink counter: %w", err)
				}
			}
		}
		codes := []string{reasonSinkOrigin + sink.Origin, "outcome:" + result.Outcome}
		if result.Status > 0 {
			codes = append(codes, "status:"+strconv.Itoa(result.Status))
		}
		state := SinkState{ID: sink.ID, Name: sink.Name, Origin: sink.Origin, Project: sink.ProjectID, Type: sink.Type, Target: sink.Target, Options: sink.Options}
		if _, err := appender.AppendRecord(ctx, tx, sinkChangeEvent(ActionSinkTested, state, actor, codes)); err != nil {
			return fmt.Errorf("append the sink test audit event: %w", err)
		}
		return nil
	})
}

// testOutcome maps a send's error to the outcome, the receiver's status
// code and a short text. The text is built here from codes, never from
// the error's text (which may name a host or a header).
func testOutcome(err error) (string, int, string) {
	if err == nil {
		return SinkTestDelivered, 200, "the receiver accepted the test event"
	}
	var status *ReceiverStatusError
	switch {
	case errors.As(err, &status):
		return SinkTestRefused, status.Status, fmt.Sprintf("the receiver answered %d", status.Status)
	case errors.Is(err, ErrTargetNotAllowed), errors.Is(err, ErrCredentialNotApproved), errors.Is(err, ErrNoFingerprintKey):
		return SinkTestFailed, 0, "the target is not admitted by main.auditExport.allowedTargets"
	case errors.Is(err, egress.ErrDestinationRefused):
		return SinkTestFailed, 0, "the egress guard refused the destination"
	case errors.Is(err, errHeldByOtherBatch):
		return SinkTestFailed, 0, "a batch of the sink is waiting for its Splunk indexer acknowledgement; nothing was sent, try again once it is acknowledged"
	case errors.Is(err, errHECAckDisabled):
		return SinkTestFailed, 0, "the Splunk HEC token does not have indexer acknowledgement enabled; enable it on the token or set options.ack to off"
	case IsAwaitingAck(err):
		return SinkTestFailed, 0, "the receiver accepted the test event but the Splunk indexer did not acknowledge it in time"
	case errors.Is(err, context.DeadlineExceeded):
		return SinkTestFailed, 0, "the receiver did not answer in time"
	default:
		return SinkTestFailed, 0, "the test event could not be sent (network, TLS or protocol error)"
	}
}

// oneTry makes a webhook sink try once: the test shows the first answer.
func oneTry(s Sink) Sink {
	switch v := s.(type) {
	case recordNamedSink:
		return recordNamedSink{Sink: oneTry(v.Sink), name: v.name}
	case TargetCheckedSink:
		v.Sink = oneTry(v.Sink)
		return v
	case *WebhookSink:
		cfg := v.cfg
		cfg.MaxAttempts = 1
		return &WebhookSink{cfg: cfg, format: v.format, body: v.body, strictLimit: v.strictLimit, hec: v.hec, ackURL: v.ackURL}
	default:
		return s
	}
}

// SinkSettings is what the settings route shows: the operator switch, the
// deployment default identity mode, the allowed target hosts (never a
// credential fingerprint) and the backfill bound.
type SinkSettings struct {
	AdministratorSinksEnabled bool
	DeploymentIdentityMode    string
	AllowedTargetHosts        []string
	BackfillMaxAge            time.Duration
}

// Settings reads the settings.
func (s *SinkService) Settings(ctx context.Context, backfillMaxAge func() (time.Duration, error)) (SinkSettings, error) {
	if err := s.complete(); err != nil {
		return SinkSettings{}, err
	}
	mode, err := DeploymentDefaultIdentityMode(ctx, s.DB)
	if err != nil {
		return SinkSettings{}, err
	}
	out := SinkSettings{AdministratorSinksEnabled: s.enabled(), DeploymentIdentityMode: platformDefault(mode), AllowedTargetHosts: []string{}}
	if s.Targets != nil {
		for _, target := range s.Targets().Targets {
			out.AllowedTargetHosts = append(out.AllowedTargetHosts, target.Host)
		}
	}
	if backfillMaxAge == nil {
		backfillMaxAge = func() (time.Duration, error) { return BackfillMaxAgeFromEnv(os.LookupEnv) }
	}
	if out.BackfillMaxAge, err = backfillMaxAge(); err != nil {
		return SinkSettings{}, err
	}
	return out, nil
}
