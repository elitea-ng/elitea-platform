package agentexecution

// The Audit only evaluation of credential governance (ADR-0039 Amendment 2,
// A2.2, decision D1).
//
// Audit only runs the legacy credential path and records what Enforce would
// have refused. The broker's decider cannot be reused at admission: it denies
// a run with no governed pin and a call with no operation id by construction,
// so every credential would report a would-deny. This evaluator runs the
// admission-time subset instead, over what the freeze already reads: the
// agent binding, the definition digest the binding pins, and, per credentialed
// toolkit, the exact credential reference, the toolkit binding and the grant.
//
// It reads no secret, writes no invocation row, calls nothing outside the
// database and records no definition-mismatch event (the Enforce freeze does).
// It does not cover the operation and resource scope of a call, obligations or
// the per-invocation epoch re-reads, which are known only per call: an empty
// would-deny list is a necessary signal, not a proof.

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"time"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

// The reasons of a would-deny the evaluator adds to the resolver's codes.
const (
	WouldDenyBindingNotActive      = "binding_not_active"
	WouldDenyBindingDigestMismatch = "binding_digest_mismatch"
	// WouldDenyUnresolved is a toolkit the evaluator could not resolve for a
	// reason it has no code for.
	WouldDenyUnresolved = "credential_reference_unresolved"
)

// WouldDenyRecord is one would-deny the evaluator found.
type WouldDenyRecord struct {
	TenantProjectID      objectids.ProjectID
	ApplicationVersionID objectids.ApplicationVersionID
	ToolkitID            objectids.ToolkitID
	Reasons              []string
	ExecutionID          string
}

// WouldDenyRecorder stores a would-deny (repos.CredentialWouldDenyStore).
type WouldDenyRecorder interface {
	RecordWouldDeny(ctx context.Context, denied WouldDenyRecord) error
}

// DefinitionDigests computes the canonical definition digest of an
// application version.
type DefinitionDigests interface {
	DefinitionDigest(ctx context.Context, tenantProjectID objectids.ProjectID, applicationID objectids.ApplicationID, applicationVersionID objectids.ApplicationVersionID) (digest [32]byte, found bool, err error)
}

// AuditOnly is the AuditOnlyEvaluator of the Audit only mode.
type AuditOnly struct {
	resolver    configurationapp.GovernedResolver
	bindings    GovernedAgentBindings
	toolkits    GovernedToolkitSource
	definitions DefinitionDigests
	recorder    WouldDenyRecorder
	logger      *slog.Logger
	// timeout replaces EvaluationBudget; tests only.
	timeout time.Duration
}

var _ AuditOnlyEvaluator = (*AuditOnly)(nil)

// NewAuditOnly builds the evaluator. Every dependency is required.
func NewAuditOnly(resolver configurationapp.GovernedResolver, bindings GovernedAgentBindings, toolkits GovernedToolkitSource,
	definitions DefinitionDigests, recorder WouldDenyRecorder, logger *slog.Logger) (*AuditOnly, error) {
	if resolver == nil || bindings == nil || toolkits == nil || definitions == nil || recorder == nil {
		return nil, ErrInvalidAgentAdmission
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &AuditOnly{resolver: resolver, bindings: bindings, toolkits: toolkits, definitions: definitions, recorder: recorder, logger: logger}, nil
}

// EvaluateAuditOnly records what Enforce would refuse for this admission. It
// never refuses and never changes the request: it works on the copy it is
// given and ignores its own errors after logging them.
//
// The admission waits for it, so it is bounded: a slow read or insert (a busy
// audit chain, an exhausted pool) is cut off after EvaluationBudget, and a
// panic is caught and logged. Either way the admission goes on as if the
// evaluation had found nothing.
func (a *AuditOnly) EvaluateAuditOnly(ctx context.Context, request SubmitRequest) {
	ctx, cancel := context.WithTimeout(ctx, a.budget())
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			a.logger.ErrorContext(ctx, "credential governance audit only evaluation panicked", "panic", recovered)
		}
	}()
	if err := a.evaluate(ctx, request); err != nil {
		a.logger.WarnContext(ctx, "credential governance audit only evaluation failed", "err", err)
	}
}

// EvaluationBudget is the longest an admission waits for the Audit only
// evaluation.
const EvaluationBudget = 750 * time.Millisecond

func (a *AuditOnly) budget() time.Duration {
	if a.timeout > 0 {
		return a.timeout
	}
	return EvaluationBudget
}

func (a *AuditOnly) evaluate(ctx context.Context, request SubmitRequest) error {
	applicationID, versionID := governedApplication(request)
	if request.CapabilityID != executiondomain.AgentApplicationCapability || versionID <= 0 || request.Input == nil {
		return nil
	}
	// An idle compaction calls no tool, as in the Enforce freeze.
	if request.CurrentIdleCompactionTurn != nil {
		return nil
	}
	tenant, err := parsePositive(request.Identity.ResourceProjectID)
	if err != nil {
		return nil
	}
	ctx = configurationapp.WithGovernedRun(ctx)
	versionID = objectids.ApplicationVersionIDFromInt64((bindingVersionID(request.Release, versionID)).Int64())
	tools, err := frozenTools(request)
	if err != nil {
		return err
	}
	type credentialed struct {
		id     objectids.ToolkitID
		digest [32]byte
		refs   []configurationapp.ToolkitCredentialRef
	}
	var targets []credentialed
	for _, entry := range tools {
		var tool map[string]json.RawMessage
		if json.Unmarshal(entry, &tool) != nil {
			continue
		}
		toolkitID, ok := positiveJSONInt(tool["id"])
		if !ok {
			continue
		}
		toolkitType, stored, found, err := a.toolkits.StoredToolkit(ctx, objectids.ProjectIDFromInt64(tenant), objectids.ToolkitIDFromInt64(toolkitID))
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		refs := configurationapp.ToolkitCredentialRefs(stored)
		if len(refs) == 0 {
			continue
		}
		digest, err := credentialgrant.ToolkitDigest(toolkitType, stored)
		if err != nil {
			return err
		}
		targets = append(targets, credentialed{id: objectids.ToolkitIDFromInt64(toolkitID), digest: digest, refs: refs})
	}
	if len(targets) == 0 {
		return nil
	}
	record := func(toolkitID objectids.ToolkitID, reasons ...string) error {
		return a.recorder.RecordWouldDeny(ctx, WouldDenyRecord{
			TenantProjectID: objectids.ProjectIDFromInt64(tenant), ApplicationVersionID: versionID, ToolkitID: toolkitID, Reasons: reasons,
			ExecutionID: executionIDOf(request),
		})
	}
	bindingID, boundDigest, found, err := a.bindings.UsableBindingForVersion(ctx, objectids.ProjectIDFromInt64(tenant), versionID)
	if err != nil {
		return err
	}
	if !found {
		for _, target := range targets {
			if err := record(target.id, WouldDenyBindingNotActive); err != nil {
				return err
			}
		}
		return nil
	}
	if request.Release != nil {
		if request.Release.DefinitionDigest != boundDigest {
			return a.recordAll(targets2ids(targets, func(t credentialed) objectids.ToolkitID { return t.id }), record, WouldDenyBindingDigestMismatch)
		}
	} else {
		digest, ok, err := a.definitions.DefinitionDigest(ctx, objectids.ProjectIDFromInt64(tenant), applicationID, versionID)
		if err != nil {
			return err
		}
		if !ok || digest != boundDigest {
			return a.recordAll(targets2ids(targets, func(t credentialed) objectids.ToolkitID { return t.id }), record, WouldDenyBindingDigestMismatch)
		}
	}
	for _, target := range targets {
		if len(target.refs) > 1 {
			if err := record(target.id, "credential_reference_ambiguous"); err != nil {
				return err
			}
			continue
		}
		if _, err := a.resolver.Resolve(ctx, objectids.ProjectIDFromInt64(tenant), bindingID, target.id, target.digest, target.refs[0]); err != nil {
			code, known := configurationapp.GovernedResolutionCode(err)
			if !known {
				code = WouldDenyUnresolved
			}
			if err := record(target.id, code); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *AuditOnly) recordAll(ids []objectids.ToolkitID, record func(objectids.ToolkitID, ...string) error, reason string) error {
	for _, id := range ids {
		if err := record(id, reason); err != nil {
			return err
		}
	}
	return nil
}

func targets2ids[T any, I ~int64](items []T, id func(T) I) []I {
	out := make([]I, 0, len(items))
	for _, item := range items {
		out = append(out, id(item))
	}
	return out
}

// frozenTools reads the toolkit entries of the request's frozen application.
func frozenTools(request SubmitRequest) ([]json.RawMessage, error) {
	var application map[string]json.RawMessage
	if err := json.Unmarshal(request.Input.GetApplication(), &application); err != nil {
		return nil, ErrInvalidAgentAdmission
	}
	var details map[string]json.RawMessage
	if raw, ok := application["version_details"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &details); err != nil {
			return nil, ErrInvalidAgentAdmission
		}
	}
	var tools []json.RawMessage
	if raw, ok := details["tools"]; ok && string(raw) != "null" {
		if err := json.Unmarshal(raw, &tools); err != nil {
			return nil, ErrInvalidAgentAdmission
		}
	}
	return tools, nil
}

// executionIDOf is the execution the would-deny came from. The id is assigned
// inside the admission transaction, after this evaluation, so none is known.
func executionIDOf(SubmitRequest) string { return "" }
