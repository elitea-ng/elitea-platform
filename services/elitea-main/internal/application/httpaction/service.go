package httpaction

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"golang.org/x/net/http/httpguts"
)

// Admission contains facts from Main's live claim and the frozen start input.
// No invocation field supplies these facts.
type Admission struct {
	ExecutionID string
	Generation  uint64
	ProjectID   objectids.ProjectID
	ActorID     objectids.UserID
	ClaimID     string
	LeaseEpoch  uint64
	Deadline    time.Time
	// Template is the frozen node template the invocation's binding digest
	// selected from the start snapshot.
	Template NodeTemplate
	// Tools answers the frozen guardrail policy for the rule's toolkit/tool.
	Tools ToolPolicy
	// RuleUpdatedBy is set from the resolved rule's updated_by before
	// credential resolution so a private configuration is admitted only when
	// its author is both the executing actor and the rule's last writer.
	RuleUpdatedBy objectids.UserID
	// SavedChildScope and SavedChildThread are populated by Admit when the
	// invocation runs under a verified execution_saved_child_scopes row (5d-3);
	// both are empty on the root graph thread.
	SavedChildScope  *ScopeRef
	SavedChildThread string
}

// ToolPolicy is the frozen toolkit guardrail policy of the execution.
type ToolPolicy interface {
	// Permits is false for a blocked toolkit or tool, and for a sensitive one
	// (call-bound HTTP approval does not exist, so sensitive fails closed).
	Permits(toolkit, tool string) bool
}

type Admitter interface {
	Admit(context.Context, Invocation) (Admission, error)
}

// Rules reads the live rule a template names inside the execution's project.
type Rules interface {
	Rule(ctx context.Context, projectID objectids.ProjectID, name string) (Rule, error)
}

// Intent is the immutable record Begin persists before the one dispatch.
type Intent struct {
	EffectID           string
	Rule               Rule
	RequestWire        []byte
	RequestDigest      string
	CredentialRevision string
	// Retryable is the rule's class for this request (D2); Begin admits an
	// attempt > 0 only for a retryable rule after an uncertain or failed one.
	Retryable        bool
	DispatchDeadline time.Time
}

type Effects interface {
	// Lookup returns a terminal receipt of this attempt before any credential
	// or artifact redemption. A stale dispatching row (other claim, or past
	// its dispatch deadline) is converted to uncertain and returned; a live
	// one is ErrDispatchInFlight. Different inputs for the same attempt are
	// ErrNonDeterministic.
	Lookup(context.Context, Admission, Invocation) (Receipt, bool, error)
	// Begin persists the intent and returns dispatch=true exactly once per
	// (activation, attempt). In the same transaction it fences the claim and
	// re-reads the rule (revision, enabled) and the credential (actor access,
	// revision), so a concurrent disable or permission removal is ordered
	// before or after it, never interleaved.
	Begin(context.Context, Admission, Invocation, Intent) (Receipt, bool, error)
	// Commit uses the original dispatch claim. A new claim cannot overwrite.
	Commit(context.Context, Admission, Receipt) error
}

// Credential is resolved server-side from a configuration reference.
type Credential struct {
	Headers  http.Header
	Revision string
}

type Credentials interface {
	// Resolve checks the original actor may use the configuration now, reads
	// its live revision and returns the auth headers. It never reaches YAML,
	// invocations, receipts, events or logs.
	Resolve(ctx context.Context, admission Admission, configurationID objectids.ConfigurationID) (Credential, error)
}

type Artifacts interface {
	Read(context.Context, Admission, Artifact, uint64) ([]byte, error)
	Write(ctx context.Context, admission Admission, bucket, effectID, contentType string, data []byte) (Artifact, error)
}

// Transport is the only dispatch path: an http.RoundTripper, which never
// follows a redirect. An *http.Client does not satisfy it, so a
// redirect-following client cannot be wired (FU-073). Production wires
// egress.NewHTTPActionGuard(...).RoundTripper(): HTTPS only, no proxy,
// DNS-rebinding-safe dial under ELITEA_HTTP_ACTION_EGRESS_ALLOWLIST.
type Transport = http.RoundTripper

// commitTimeout bounds the receipt write after a dispatch, and
// artifactWriteTimeout bounds spilling a large response to object storage.
// Both run detached from caller cancellation so a Worker disconnect does not
// turn a known outcome into an uncertain one, and both are accounted for in
// the persisted dispatch_deadline.
const (
	artifactWriteTimeout = 5 * time.Second
	commitTimeout        = 5 * time.Second
)

type Service struct {
	admit       Admitter
	rules       Rules
	effects     Effects
	credentials Credentials
	artifacts   Artifacts
	transport   Transport
	logger      *slog.Logger
}

func New(admit Admitter, rules Rules, effects Effects, credentials Credentials, artifacts Artifacts, transport Transport) (*Service, error) {
	if admit == nil || rules == nil || effects == nil || transport == nil {
		return nil, ErrUnavailable
	}
	return &Service{admit: admit, rules: rules, effects: effects, credentials: credentials, artifacts: artifacts, transport: transport}, nil
}

// WithLogger sets the logger for HTTP action fault lines.
func (s *Service) WithLogger(logger *slog.Logger) *Service {
	if s != nil {
		s.logger = logger
	}
	return s
}

func (s *Service) log() *slog.Logger {
	if s != nil && s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// Execute admits, renders, records and dispatches one attempt at most once.
func (s *Service) Execute(ctx context.Context, inv Invocation) (Receipt, error) {
	inv, err := ParseInvocation(inv)
	if err != nil {
		logHTTPActionFault(ctx, s.log(), slog.LevelWarn, faults.HttpactionRequestInvalid, err, Admission{}, inv)
		return Receipt{}, err
	}
	admitted, err := s.admit.Admit(ctx, inv)
	if err != nil {
		code := faults.HttpactionPolicyDenied
		if errors.Is(err, ErrUnavailable) {
			code = faults.HttpactionDispatchFailed
		}
		logHTTPActionFault(ctx, s.log(), slog.LevelWarn, code, err, Admission{}, inv)
		return Receipt{}, err
	}
	execCtx := withHTTPActionSupportRef(ctx, admitted.ExecutionID)
	if admitted.ExecutionID == "" || admitted.Generation == 0 || !admitted.ProjectID.Valid() || !admitted.ActorID.Valid() || admitted.Tools == nil || !admitted.Deadline.After(time.Now()) {
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, ErrUnauthorized, admitted, inv)
		return Receipt{}, ErrUnauthorized
	}
	if inv.ScopeRef == nil {
		if admitted.SavedChildScope != nil || admitted.SavedChildThread != "" {
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, ErrUnauthorized, admitted, inv)
			return Receipt{}, ErrUnauthorized
		}
	} else {
		if admitted.SavedChildScope == nil || !admitted.SavedChildScope.Valid() || *admitted.SavedChildScope != *inv.ScopeRef || admitted.SavedChildThread != inv.ThreadID {
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, ErrUnauthorized, admitted, inv)
			return Receipt{}, ErrUnauthorized
		}
	}
	if existing, found, err := s.effects.Lookup(ctx, admitted, inv); err != nil {
		code := faults.HttpactionDispatchFailed
		if errors.Is(err, ErrNonDeterministic) {
			code = faults.HttpactionRequestInvalid
		}
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, code, err, admitted, inv)
		return Receipt{}, err
	} else if found {
		return existing, nil
	}
	rule, err := s.rules.Rule(ctx, admitted.ProjectID, admitted.Template.Operation)
	if err != nil {
		code := faults.HttpactionPolicyDenied
		if errors.Is(err, ErrUnavailable) {
			code = faults.HttpactionDispatchFailed
		}
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, code, err, admitted, inv)
		return Receipt{}, err
	}
	if !admitted.Tools.Permits(rule.Toolkit, rule.Tool) {
		denied := policyDenied()
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv)
		return Receipt{}, denied
	}
	var rendered Rendered
	if inv.ParsedInputs != nil {
		rendered, err = RenderDecoded(rule, admitted.Template, *inv.ParsedInputs)
	} else {
		rendered, err = Render(rule, admitted.Template, inv.Inputs)
	}
	if err != nil {
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionRequestInvalid, err, admitted, inv)
		return Receipt{}, err
	}
	admitted.RuleUpdatedBy = rule.UpdatedBy
	request := rendered.Request
	retryable := rule.Retryable(request)
	if inv.Attempt > 0 && !retryable {
		denied := policyDenied()
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv, slog.String("method", request.Method))
		return Receipt{}, denied
	}
	if request.Response.Mode == "artifact" && (s.artifacts == nil || rule.OutputBucket == "") {
		denied := policyDenied()
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv, slog.String("method", request.Method))
		return Receipt{}, denied
	}
	// Resolve bounded bytes and credentials before the effect dispatch fence.
	body := rendered.Body
	if request.Body.Kind == "artifact" {
		if s.artifacts == nil {
			denied := policyDenied()
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv, slog.String("method", request.Method))
			return Receipt{}, denied
		}
		body, err = s.artifacts.Read(ctx, admitted, *request.Body.Reference, MaxResponse)
		if err != nil {
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, ErrUnauthorized, admitted, inv, slog.String("method", request.Method))
			return Receipt{}, ErrUnauthorized
		}
	}
	if len(body) > MaxResponse {
		invalid := invalidInput()
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionRequestInvalid, invalid, admitted, inv, slog.String("method", request.Method))
		return Receipt{}, invalid
	}
	headers := make(http.Header, len(request.Headers)+4)
	for _, header := range request.Headers {
		headers.Set(header.Name, header.Value)
	}
	credentialRevision := ""
	if request.Credential != nil {
		if s.credentials == nil {
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, ErrUnauthorized, admitted, inv, slog.String("method", request.Method))
			return Receipt{}, ErrUnauthorized
		}
		credential, err := s.credentials.Resolve(ctx, admitted, request.Credential.ConfigurationID)
		if err != nil {
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, err, admitted, inv, slog.String("method", request.Method))
			return Receipt{}, err
		}
		defer zero(credential.Headers)
		if !ValidDigest(credential.Revision) {
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, ErrUnauthorized, admitted, inv, slog.String("method", request.Method))
			return Receipt{}, ErrUnauthorized
		}
		credentialRevision = credential.Revision
		for name, values := range credential.Headers {
			if len(values) != 1 || !httpguts.ValidHeaderFieldName(name) || !httpguts.ValidHeaderFieldValue(values[0]) {
				denied := policyDenied()
				logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv, slog.String("method", request.Method))
				return Receipt{}, denied
			}
			if _, exists := headers[http.CanonicalHeaderKey(name)]; exists {
				denied := policyDenied()
				logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv, slog.String("method", request.Method))
				return Receipt{}, denied
			}
			headers[http.CanonicalHeaderKey(name)] = values
		}
	}
	count := 0
	for name, values := range headers {
		if len(values) != 1 || !httpguts.ValidHeaderFieldName(name) || !validHeaderValue(values[0]) {
			denied := policyDenied()
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionPolicyDenied, denied, admitted, inv, slog.String("method", request.Method))
			return Receipt{}, denied
		}
		count += len(name) + len(values[0])
	}
	if count > 16384 || len(headers) > 32 {
		invalid := invalidInput()
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionRequestInvalid, invalid, admitted, inv, slog.String("method", request.Method))
		return Receipt{}, invalid
	}
	if request.Body.Kind == "json" {
		contentType := "application/json"
		if request.Body.ContentType != "" {
			contentType = request.Body.ContentType
		}
		headers.Set("Content-Type", contentType)
	} else if request.Body.Kind == "text" {
		contentType := "text/plain"
		if request.Body.ContentType != "" {
			contentType = request.Body.ContentType
		}
		headers.Set("Content-Type", contentType)
	} else if request.Body.ContentType != "" {
		headers.Set("Content-Type", request.Body.ContentType)
	}
	if request.IdempotencyKey != "" {
		headers.Set("Idempotency-Key", request.IdempotencyKey)
	}
	// The dispatch keeps running if the Worker disconnects: the effect is
	// recorded, and the Worker's retry reads the committed receipt.
	deadline := time.Now().Add(time.Duration(request.TimeoutMS) * time.Millisecond)
	if admitted.Deadline.Before(deadline) {
		deadline = admitted.Deadline
	}
	dispatchCtx, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	outbound, err := http.NewRequestWithContext(dispatchCtx, request.Method, request.URL, bytes.NewReader(body))
	if err != nil {
		invalid := invalidInput()
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionRequestInvalid, invalid, admitted, inv)
		return Receipt{}, invalid
	}
	outbound.Header = headers
	outbound.ContentLength = int64(len(body))
	intent := Intent{EffectID: EffectID(admitted.ExecutionID, admitted.Generation, inv), Rule: rule, RequestWire: rendered.Wire, RequestDigest: rendered.Digest, CredentialRevision: credentialRevision, Retryable: retryable, DispatchDeadline: deadline.Add(artifactWriteTimeout + commitTimeout)}
	receipt, dispatch, err := s.effects.Begin(ctx, admitted, inv, intent)
	if err != nil {
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionDispatchFailed, err, admitted, inv, slog.String("method", request.Method))
		return Receipt{}, err
	}
	if !dispatch {
		// Preserve the pinned effect row's retryability; never widen Class C -> I
		// if an admin edited the rule concurrently after the row was created.
		receipt.Retryable = receipt.Retryable && retryable
		return receipt, nil
	}
	receipt.Retryable = retryable
	// No retry or redirect occurs beyond this durable dispatch fence.
	response, callErr := s.transport.RoundTrip(outbound)
	if callErr != nil {
		if errors.Is(callErr, ErrEgressRefused) {
			receipt.State = "failed"
			receipt.FailureCode = code(CodePolicyDenied)
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionEgressDenied, callErr, admitted, inv,
				slog.String("method", request.Method), slog.String("failure_code", CodePolicyDenied))
			return s.finish(ctx, admitted, receipt)
		}
		receipt.State = "uncertain"
		receipt.FailureCode = code("reconciliation_required")
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionDispatchFailed, callErr, admitted, inv,
			slog.String("method", request.Method), slog.String("failure_code", "reconciliation_required"), slog.Bool("retryable", retryable))
		return s.finish(ctx, admitted, receipt)
	}
	if response == nil || response.Body == nil || response.StatusCode < 200 || response.StatusCode > 599 {
		if response != nil && response.Body != nil {
			_ = response.Body.Close()
		}
		receipt.State = "uncertain"
		receipt.FailureCode = code("invalid_response")
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionDispatchFailed, nil, admitted, inv,
			slog.String("method", request.Method), slog.String("failure_code", "invalid_response"))
		return s.finish(ctx, admitted, receipt)
	}
	if response.ContentLength > int64(request.Response.MaxBytes) {
		closeErr := response.Body.Close()
		receipt.State = "failed"
		receipt.FailureCode = code("response_too_large")
		faultCode := faults.HttpactionResponseLimitExceeded
		if closeErr != nil {
			receipt.State = "uncertain"
			receipt.FailureCode = code("reconciliation_required")
			faultCode = faults.HttpactionDispatchFailed
		}
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faultCode, closeErr, admitted, inv,
			slog.String("method", request.Method), slog.Int("status_code", response.StatusCode), slog.Uint64("max_bytes", request.Response.MaxBytes))
		return s.finish(ctx, admitted, receipt)
	}
	captured, readErr := io.ReadAll(io.LimitReader(response.Body, int64(request.Response.MaxBytes)+1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		receipt.State = "uncertain"
		receipt.FailureCode = code("reconciliation_required")
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionDispatchFailed, errors.Join(readErr, closeErr), admitted, inv,
			slog.String("method", request.Method), slog.Int("status_code", response.StatusCode), slog.String("failure_code", "reconciliation_required"))
		return s.finish(ctx, admitted, receipt)
	}
	if uint64(len(captured)) > request.Response.MaxBytes {
		receipt.State = "failed"
		receipt.FailureCode = code("response_too_large")
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionResponseLimitExceeded, nil, admitted, inv,
			slog.String("method", request.Method), slog.Int("status_code", response.StatusCode), slog.Uint64("max_bytes", request.Response.MaxBytes))
		return s.finish(ctx, admitted, receipt)
	}
	var descriptor *Artifact
	spill := request.Response.Mode == "artifact" || len(captured) > MaxInline
	if spill && request.Method != "HEAD" && response.StatusCode != 204 && response.StatusCode != 205 && acceptedStatus(request, uint16(response.StatusCode)) {
		if s.artifacts == nil || rule.OutputBucket == "" {
			receipt.State = "failed"
			receipt.FailureCode = code("response_too_large")
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionResponseLimitExceeded, nil, admitted, inv,
				slog.String("method", request.Method), slog.Int("status_code", response.StatusCode), slog.Uint64("max_bytes", request.Response.MaxBytes))
			return s.finish(ctx, admitted, receipt)
		}
		artifactDeadline := time.Now().Add(artifactWriteTimeout)
		if intent.DispatchDeadline.Before(artifactDeadline) {
			artifactDeadline = intent.DispatchDeadline
		}
		artifactCtx, artifactCancel := context.WithDeadline(context.WithoutCancel(ctx), artifactDeadline)
		saved, saveErr := s.artifacts.Write(artifactCtx, admitted, rule.OutputBucket, receipt.EffectID, response.Header.Get("Content-Type"), captured)
		artifactCancel()
		if saveErr != nil {
			receipt.State = "uncertain"
			receipt.FailureCode = code("artifact_unavailable")
			logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionDispatchFailed, saveErr, admitted, inv,
				slog.String("method", request.Method), slog.Int("status_code", response.StatusCode), slog.String("failure_code", "artifact_unavailable"))
			return s.finish(ctx, admitted, receipt)
		}
		descriptor = &saved
	}
	projection, failure := Project(request, uint16(response.StatusCode), response.Header.Get("Content-Type"), captured, descriptor)
	if failure != "" {
		receipt.State = "failed"
		receipt.FailureCode = code(failure)
		logHTTPActionFault(execCtx, s.log(), slog.LevelWarn, faults.HttpactionRequestInvalid, nil, admitted, inv,
			slog.String("method", request.Method), slog.Int("status_code", response.StatusCode), slog.String("failure_code", failure))
	} else {
		receipt.State = "completed"
		receipt.Result = projection
	}
	return s.finish(ctx, admitted, receipt)
}

func (s *Service) finish(ctx context.Context, admitted Admission, receipt Receipt) (Receipt, error) {
	// A lost lease leaves dispatching durable; the next Lookup reports it
	// uncertain. Caller cancellation does not abandon a known outcome.
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	defer cancel()
	if err := s.effects.Commit(commitCtx, admitted, receipt); err != nil {
		execCtx := withHTTPActionSupportRef(ctx, admitted.ExecutionID)
		logHTTPActionFault(execCtx, s.log(), slog.LevelError, faults.HttpactionDispatchFailed, err, admitted, Invocation{},
			slog.String("effect_id", receipt.EffectID), slog.String("state", receipt.State))
		return Receipt{}, ErrUnavailable
	}
	return receipt, nil
}

func withHTTPActionSupportRef(ctx context.Context, executionID string) context.Context {
	if executionID == "" || len(executionID) > 128 || strings.ContainsAny(executionID, "\r\n\x00") {
		return ctx
	}
	if faults.SupportRef(ctx) != "" {
		return ctx
	}
	return faults.WithSupportRef(ctx, executionID)
}

func logHTTPActionFault(
	ctx context.Context,
	logger *slog.Logger,
	level slog.Level,
	code faults.Code,
	cause error,
	admitted Admission,
	inv Invocation,
	extra ...slog.Attr,
) {
	attrs := make([]slog.Attr, 0, 7+len(extra))
	if admitted.ExecutionID != "" {
		attrs = append(attrs, slog.String("execution_id", admitted.ExecutionID), slog.Uint64("generation", admitted.Generation))
	}
	if admitted.ProjectID.Valid() {
		attrs = append(attrs, slog.String("project_id", admitted.ProjectID.String()))
	}
	if inv.NodeID != "" {
		attrs = append(attrs, slog.String("node_id", inv.NodeID), slog.Uint64("step", inv.Step), slog.Uint64("attempt", uint64(inv.Attempt)))
	}
	if fc := FailureCode(cause); fc != "" {
		attrs = append(attrs, slog.String("failure_code", fc))
	}
	attrs = append(attrs, extra...)
	faults.Log(ctx, logger, level, faults.New(code, cause, attrs...))
}

func zero(headers http.Header) {
	for name, values := range headers {
		for index := range values {
			values[index] = ""
		}
		delete(headers, name)
	}
}

func code(value string) *string { return &value }
func Digest(data []byte) string { hash := sha256.Sum256(data); return hex.EncodeToString(hash[:]) }

func acceptedStatus(request Request, status uint16) bool {
	for _, accepted := range request.Response.AcceptedStatuses {
		if status >= accepted.First && status <= accepted.Last {
			return true
		}
	}
	return false
}
