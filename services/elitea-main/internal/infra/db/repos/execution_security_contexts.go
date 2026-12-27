package repos

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
)

// rowFunc is QueryRow for either transaction type an admission path holds
// (pgx.Tx or the shared store's sqlExecutor), whose QueryRow results differ
// only in their interface name.
type rowFunc func(ctx context.Context, sql string, args ...any) sqlRow

func pgxRows(tx pgx.Tx) rowFunc {
	return func(ctx context.Context, sql string, args ...any) sqlRow { return tx.QueryRow(ctx, sql, args...) }
}

func sharedRows(tx sqlExecutor) rowFunc {
	return tx.QueryRow
}

func poolRows(pool *pgxpool.Pool) rowFunc {
	return func(ctx context.Context, sql string, args ...any) sqlRow { return pool.QueryRow(ctx, sql, args...) }
}

// securityContextFacts is what an admission knows about the run beyond its
// pin. applicationVersionID is set for an agent run only.
type securityContextFacts struct {
	tenantProjectID      objectids.ProjectID
	actorID              string
	applicationID        objectids.ApplicationID
	applicationVersionID objectids.ApplicationVersionID
	// bindingVersionID is the version whose agent binding the run binds
	// when it is not applicationVersionID: the release's own version row
	// for a release run (ADR-0040 decision 2). Zero is applicationVersionID.
	bindingVersionID objectids.ApplicationVersionID
	admittedAt       time.Time
	// governed is the agent run's governed credential freeze (#1119); nil
	// when admission resolved none.
	governed *agentexecutionapp.GovernedCredentialFreeze
}

// ErrGovernedBindingChanged refuses an admission whose transaction binds a
// different agent binding than the one its governed credentials were
// resolved for (#1119): a binding was approved, suspended or replaced in
// between. A retry resolves again.
var ErrGovernedBindingChanged = errors.New("the agent binding changed while governed credentials were resolved")

// bindingVersion is the version whose agent binding the run binds.
func (facts securityContextFacts) bindingVersion() objectids.ApplicationVersionID {
	if facts.bindingVersionID.Valid() {
		return facts.bindingVersionID
	}
	return facts.applicationVersionID
}

// recordFacts reads the facts every admission record carries.
func recordFacts(record executiondomain.Admission, admittedAt time.Time, applicationVersionID objectids.ApplicationVersionID) securityContextFacts {
	tenant, _ := objectids.Param[objectids.ProjectID](record.Job.ResourceProjectID)
	return securityContextFacts{
		tenantProjectID:      tenant,
		actorID:              record.Job.ActorID,
		applicationVersionID: applicationVersionID,
		admittedAt:           admittedAt,
	}
}

// admitExecutionProfile pins the execution (pinExecutionAdmission) and, when
// the pin it ends up with is governed, stores the execution's security
// context and returns its reference for WorkerCommandV1.security_context_ref
// (#1115). A legacy admission returns the zero reference and, as before,
// sends no statement when the deployment never ran governed.
func admitExecutionProfile(ctx context.Context, tx pinExecutor, rows rowFunc, admission profile.Admission, pin admissionPin, facts securityContextFacts) (securitycontext.Reference, error) {
	// The runtime mode (ADR-0039 Amendment 2): in Off and Audit only a fresh
	// run is pinned as the legacy profile, so it gets no pin and no context.
	// A governed continuation still copies its predecessor's pin.
	admission = admission.Effective(ctx)
	if err := pinExecutionAdmission(ctx, tx, admission, pin); err != nil {
		return securitycontext.Reference{}, err
	}
	if !admission.Governed() && !admission.ContinuationGuard() {
		return securitycontext.Reference{}, nil
	}
	return recordSecurityContext(ctx, tx, rows, pin.executionID, facts)
}

// recordSecurityContext builds the context from the execution's pin and the
// run's active agent binding, inside the admission transaction, and stores
// it. An execution whose pin is legacy (or absent) gets none. A re-admission
// of the same execution returns the context stored first.
func recordSecurityContext(ctx context.Context, tx pinExecutor, rows rowFunc, executionID string, facts securityContextFacts) (securitycontext.Reference, error) {
	var revisionID *string
	var digest []byte
	err := rows(ctx, `
SELECT policy_revision_id, policy_digest
FROM elitea_runtime.execution_admission_profiles
WHERE execution_id = $1 AND profile = 'elitea.credential-profile.governed.v1'`, executionID).Scan(&revisionID, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return securitycontext.Reference{}, nil
	}
	if err != nil {
		return securitycontext.Reference{}, fmt.Errorf("read governed admission pin: %w", err)
	}
	if revisionID == nil || len(digest) != len(runtimedomain.Digest{}) {
		return securitycontext.Reference{}, errors.New("governed admission pin has no revision")
	}
	if stored, ok, err := storedSecurityContext(ctx, rows, executionID); err != nil || ok {
		return stored, err
	}
	built := securitycontext.Context{
		PolicyRevisionID:    *revisionID,
		PolicyDigest:        runtimedomain.Digest(digestArray(digest)),
		TenantProjectID:     facts.tenantProjectID,
		SubjectPrincipalRef: facts.actorID,
		Caller:              callerFromContext(ctx),
		IssuedAt:            facts.admittedAt,
	}
	if authority, ok := securitycontext.RunAuthorityFrom(ctx); ok {
		// An unattended governed run (#1122): its authority is the attached
		// mandate, never one inferred from the run's user. The context value
		// reaches here because admission runs in the entry point's call.
		if err := bindMandateAuthority(ctx, rows, &built, facts, authority); err != nil {
			return securitycontext.Reference{}, err
		}
	} else if err := bindInferredAuthority(ctx, rows, &built, facts); err != nil {
		return securitycontext.Reference{}, err
	}
	if facts.applicationID.Valid() && facts.applicationVersionID.Valid() {
		built.ApplicationID, built.ApplicationVersionID = facts.applicationID, facts.applicationVersionID
	}
	if governed := facts.governed; governed != nil {
		if governed.AgentBindingID != built.AgentBindingID || governed.ApplicationVersionID != facts.bindingVersion() {
			return securitycontext.Reference{}, ErrGovernedBindingChanged
		}
		for _, ref := range governed.References {
			built.CredentialReferences = append(built.CredentialReferences, securitycontext.CredentialReference{
				ToolkitID: ref.ToolkitID, CredentialReferenceID: ref.CredentialReferenceID,
				TargetBindingID: ref.TargetBindingID, Generation: ref.Generation,
				ToolkitDigest: runtimedomain.Digest(ref.ToolkitDigest),
			})
		}
	}
	encoded, reference, err := built.Marshal(executionID)
	if err != nil {
		return securitycontext.Reference{}, err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_security_contexts (
    execution_id, content_id, schema_revision, digest, context_bytes
) VALUES ($1, $2, $3, $4, $5)`,
		executionID, reference.ContentID, reference.SchemaRevision, reference.Digest[:], encoded,
	); err != nil {
		return securitycontext.Reference{}, fmt.Errorf("store execution security context: %w", err)
	}
	return reference, nil
}

// bindInferredAuthority is the authority of a run that names none: the
// run's user, the version's usable binding and the delegation or mandate
// bindRunAuthority finds for them.
func bindInferredAuthority(ctx context.Context, rows rowFunc, built *securitycontext.Context, facts securityContextFacts) error {
	if facts.actorID != "" {
		built.ActorChain = []securitycontext.ActorLink{{Kind: "user", Ref: facts.actorID}}
	}
	if facts.applicationVersionID.Valid() {
		if err := bindActiveAgentIdentity(ctx, rows, built, facts); err != nil {
			return err
		}
	}
	if built.AgentBindingID != "" {
		return bindRunAuthority(ctx, rows, built, facts)
	}
	return nil
}

// ErrRunAuthorityNotUsable refuses the admission of an unattended governed
// run whose attached mandate changed after its fire-time check: revoked,
// suspended, expired, at another epoch, or bound to an agent that is not
// usable or is not the run's version (#1122). The admission transaction
// rolls back, so the run writes no row.
var ErrRunAuthorityNotUsable = errors.New("the run's mandate is not usable")

// ErrRunAuthorityReleaseRolledBack refuses the admission of an unattended
// governed run of an agent whose published release was rolled back: the
// run executes the release's version row (bindingVersion), while the
// mandate's agent binding binds the version the trigger names. A binding
// pins one version and its definition digest (ADR-0039, #1462), so the
// mandate never authorised the rolled-back definition, and running it
// under that mandate would let a rollback widen what the mandate
// approved. It is typed, not ErrRunAuthorityNotUsable, because the
// mandate itself is fine: roll forward, or attach a mandate whose binding
// binds the release's version to a trigger on that version.
var ErrRunAuthorityReleaseRolledBack = errors.New("the agent was rolled back to a release the run's mandate does not bind")

// bindMandateAuthority names the attached mandate, its binding and its
// delegation in the context, read in the admission transaction. The subject
// is the mandate's: empty for an autonomous mandate, whatever user the run
// is attributed to.
func bindMandateAuthority(ctx context.Context, rows rowFunc, built *securitycontext.Context, facts securityContextFacts, authority securitycontext.RunAuthority) error {
	var (
		subject                    *objectids.UserID
		mandateEpoch, bindingEpoch int64
		bindingID, delegationID    string
		applicationID              objectids.ApplicationID
		versionID                  objectids.ApplicationVersionID
		digest                     []byte
		delegationEpoch            *int64
	)
	mandateID, ok := objectids.Param[objectids.ObjectID](authority.MandateID)
	if !ok {
		return ErrRunAuthorityNotUsable
	}
	err := rows(ctx, `
SELECT m.subject_user_id, m.revocation_epoch, b.id::text, b.revocation_epoch, b.definition_digest,
       b.application_id, b.application_version_id, coalesce(m.delegation_id::text, ''), d.revocation_epoch
FROM elitea_identity.mandates AS m
JOIN elitea_identity.agent_identity_bindings AS b
  ON b.id = m.agent_binding_id AND b.tenant_project_id = m.tenant_project_id AND b.state = 'active'
JOIN elitea_identity.external_agent_identities AS e
  ON e.id = b.external_agent_identity_id AND e.tenant_project_id = b.tenant_project_id AND e.state = 'active'
LEFT JOIN elitea_identity.delegations AS d
  ON d.id = m.delegation_id AND d.tenant_project_id = m.tenant_project_id
 AND d.state = 'active' AND d.expires_at > $3
WHERE m.id = $1 AND m.tenant_project_id = $2 AND m.state = 'active'
  AND m.not_before <= $3 AND m.expires_at > $3
  AND m.kind IN ('autonomous', 'delegated_background')`,
		mandateID, facts.tenantProjectID, facts.admittedAt,
	).Scan(&subject, &mandateEpoch, &bindingID, &bindingEpoch, &digest, &applicationID, &versionID, &delegationID, &delegationEpoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRunAuthorityNotUsable
	}
	if err != nil {
		return fmt.Errorf("read the run's mandate: %w", err)
	}
	subjectID := objectids.UserID{}
	if subject != nil {
		subjectID = *subject
	}
	switch {
	case mandateEpoch != authority.MandateEpoch,
		subjectID != authority.SubjectUserID,
		len(digest) != len(runtimedomain.Digest{}),
		delegationID != "" && delegationEpoch == nil:
		return ErrRunAuthorityNotUsable
	case facts.applicationVersionID.Valid() && facts.bindingVersion() != facts.applicationVersionID &&
		versionID == facts.applicationVersionID:
		// The mandate binds the trigger's version, and a rollback made the
		// run execute an earlier release's version row.
		return ErrRunAuthorityReleaseRolledBack
	case facts.applicationVersionID.Valid() && versionID != facts.bindingVersion(),
		// The mandate's binding pins another definition than the one the
		// run executes (#1462).
		definitionMismatch(facts, runtimedomain.Digest(digestArray(digest))):
		return ErrRunAuthorityNotUsable
	}
	built.SubjectPrincipalRef, built.ActorChain = "", nil
	if subjectID.Valid() {
		built.SubjectPrincipalRef = subjectID.String()
		built.ActorChain = []securitycontext.ActorLink{{Kind: "user", Ref: built.SubjectPrincipalRef}}
	}
	if authority.Caller != (securitycontext.Caller{}) {
		built.Caller = authority.Caller
	}
	built.AgentBindingID, built.AgentBindingEpoch = bindingID, bindingEpoch
	built.DefinitionDigest = runtimedomain.Digest(digestArray(digest))
	built.MandateID, built.MandateEpoch = authority.MandateID, mandateEpoch
	if facts.applicationVersionID.IsZero() {
		// A run that executes no agent version (a scheduled index run,
		// #1473) names the agent its mandate binds, so the broker's agent
		// binding gate compares the binding with that agent.
		built.ApplicationID, built.ApplicationVersionID = applicationID, versionID
	}
	if delegationID != "" {
		built.DelegationID, built.DelegationEpoch = delegationID, *delegationEpoch
	}
	return nil
}

// bindActiveAgentIdentity names the agent version's usable binding in the
// context: active, with an active external agent identity
// (agentidentity.UsableBinding). Exactly one usable binding binds the run. None, or more than one
// (two definition digests of one version), leaves the binding empty: the
// context records that no binding was proven, and the decision (#1116)
// denies every governed credential use of the run.
//
// With a governed freeze that checked the definition (#1462), a binding
// whose digest is not the computed digest of the version the run executes
// is not bound either: the run has no agent identity, and every governed
// credential use is denied. Freeze recorded the mismatch in the security
// audit; the comparison is repeated here because the binding is read again
// in this transaction.
func bindActiveAgentIdentity(ctx context.Context, rows rowFunc, built *securitycontext.Context, facts securityContextFacts) error {
	id, epoch, digest, found, err := usableBindingForVersion(ctx, rows, facts.tenantProjectID, facts.bindingVersion())
	if err != nil || !found {
		return err
	}
	if definitionMismatch(facts, digest) {
		return nil
	}
	built.AgentBindingID, built.AgentBindingEpoch = id, epoch
	built.DefinitionDigest = digest
	return nil
}

// definitionMismatch reports whether the admission's governed freeze
// computed the run's definition digest (#1462) and the binding pins
// another. A freeze that did not check (no binding when it ran) or no freeze
// at all compares nothing, as before.
func definitionMismatch(facts securityContextFacts, bound runtimedomain.Digest) bool {
	governed := facts.governed
	return governed != nil && governed.DefinitionChecked && [32]byte(bound) != governed.DefinitionDigest
}

// UsableBindingForVersion answers the usable binding the admission
// transaction binds for an application version, with its definition digest
// (agentexecution.GovernedAgentBindings, #1119, #1462).
func (s *AgentIdentityBindings) UsableBindingForVersion(ctx context.Context, tenantProjectID objectids.ProjectID, applicationVersionID objectids.ApplicationVersionID) (string, [32]byte, bool, error) {
	if s == nil || s.pool == nil {
		return "", [32]byte{}, false, errors.New("agent identity bindings: no database pool")
	}
	id, _, digest, found, err := usableBindingForVersion(ctx, poolRows(s.pool), tenantProjectID, applicationVersionID)
	return id, [32]byte(digest), found, err
}

// usableBindingForVersion is bindActiveAgentIdentity's rule: the one usable
// binding of the version. None, more than one, or a malformed digest is
// found=false.
func usableBindingForVersion(ctx context.Context, rows rowFunc, tenantProjectID objectids.ProjectID, applicationVersionID objectids.ApplicationVersionID) (string, int64, runtimedomain.Digest, bool, error) {
	var (
		id      string
		epoch   int64
		digest  []byte
		matches int
	)
	err := rows(ctx, `
SELECT b.id::text, b.revocation_epoch, b.definition_digest, count(*) OVER ()
FROM elitea_identity.agent_identity_bindings AS b
JOIN elitea_identity.external_agent_identities AS e
  ON e.id = b.external_agent_identity_id AND e.tenant_project_id = b.tenant_project_id
WHERE b.tenant_project_id = $1 AND b.application_version_id = $2 AND b.state = 'active'
  AND e.state = 'active'
ORDER BY b.id
LIMIT 1`, tenantProjectID, applicationVersionID).Scan(&id, &epoch, &digest, &matches)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", 0, runtimedomain.Digest{}, false, nil
	}
	if err != nil {
		return "", 0, runtimedomain.Digest{}, false, fmt.Errorf("read active agent identity binding: %w", err)
	}
	if matches != 1 || len(digest) != len(runtimedomain.Digest{}) {
		return "", 0, runtimedomain.Digest{}, false, nil
	}
	return id, epoch, runtimedomain.Digest(digestArray(digest)), true, nil
}

func storedSecurityContext(ctx context.Context, rows rowFunc, executionID string) (securitycontext.Reference, bool, error) {
	var reference securitycontext.Reference
	var digest []byte
	err := rows(ctx, `
SELECT content_id, schema_revision, digest
FROM elitea_runtime.execution_security_contexts
WHERE execution_id = $1`, executionID).Scan(&reference.ContentID, &reference.SchemaRevision, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return securitycontext.Reference{}, false, nil
	}
	if err != nil {
		return securitycontext.Reference{}, false, fmt.Errorf("read execution security context: %w", err)
	}
	if len(digest) != len(reference.Digest) {
		return securitycontext.Reference{}, false, errors.New("stored execution security context digest is malformed")
	}
	copy(reference.Digest[:], digest)
	return reference, true, nil
}

// loadSecurityContextReference is the dispatch-time read of field 65 for the
// command types prepared after admission. It sends no statement unless this
// deployment can hold governed pins (the flag is on, or the continuation
// guard saw governed pins at boot), so a flag-off dispatch is unchanged.
func loadSecurityContextReference(ctx context.Context, rows rowFunc, admission profile.Admission, executionID string) (securitycontext.Reference, error) {
	if !admission.Governed() && !admission.ContinuationGuard() {
		return securitycontext.Reference{}, nil
	}
	reference, _, err := storedSecurityContext(ctx, rows, executionID)
	return reference, err
}

// callerFromContext reads the authentication provenance the request
// middleware recorded. A run no authenticated request started (a schedule,
// a server-side continuation) has none.
func callerFromContext(ctx context.Context) securitycontext.Caller {
	var caller securitycontext.Caller
	source, ok := auth.AuthenticationSourceFromContext(ctx)
	if !ok {
		return caller
	}
	switch source {
	case auth.AuthenticationSourceSession:
		caller.AuthenticationSource = "session"
	case auth.AuthenticationSourceToken:
		caller.AuthenticationSource = "token"
	case auth.AuthenticationSourceAPIKey:
		caller.AuthenticationSource = "api_key"
	case auth.AuthenticationSourceDevelopment:
		caller.AuthenticationSource = "development"
	}
	if user, ok := auth.UserFromContext(ctx); ok && user.TokenID != "" {
		caller.CallingApplicationID = "token:" + user.TokenID
	}
	// A verified inbound MCP OAuth token names its client (#1123).
	if application, ok := auth.CallingApplicationFromContext(ctx); ok {
		caller.CallingApplicationID = application
	}
	return caller
}

// bindRunAuthority names the one authority source of the run in the context
// (ADR-0039 decision 3), read in the admission transaction. In order:
//
//  1. A run with a user: that user's newest active, unexpired delegation for
//     the bound agent. A delegation names the IdP subject (tid + oid), not
//     the Elitea user, so it is the user's through the sign-in assertion of
//     the browser session that created it.
//  2. Else, for a run with a user: exactly one active delegated_background
//     mandate of the binding naming that user; its delegation, if any, too.
//  3. A run with no user: exactly one active autonomous mandate of the
//     binding.
//
// Nothing, or more than one mandate, records no authority: the decision
// (check 6) then denies every governed credential use of the run. An
// autonomous mandate never serves a run that has a user.
func bindRunAuthority(ctx context.Context, rows rowFunc, built *securitycontext.Context, facts securityContextFacts) error {
	var userID objectids.UserID
	if facts.actorID != "" && !strings.HasPrefix(facts.actorID, "service:") && !strings.HasPrefix(facts.actorID, "system:") {
		var parseErr error
		if userID, parseErr = objectids.ParseUserID(facts.actorID); parseErr != nil || !userID.Valid() {
			// An actor that is neither a person nor a named service: the run is
			// not known to have no user, so no autonomous mandate serves it.
			return nil
		}
		var id string
		var epoch int64
		err := rows(ctx, `
SELECT d.id::text, d.revocation_epoch
FROM elitea_identity.delegations AS d
WHERE d.tenant_project_id = $1 AND d.agent_binding_id = $2::uuid
  AND d.state = 'active' AND d.expires_at > $4
  AND EXISTS (
      SELECT 1 FROM elitea_identity.signin_assertions AS a
      WHERE a.browser_session_digest = d.browser_session_digest AND a.user_id = $3
        AND a.tenant_id = d.tenant_id AND a.subject_object_id = d.subject_object_id)
ORDER BY d.created_at DESC, d.id
LIMIT 1`, facts.tenantProjectID, built.AgentBindingID, userID, facts.admittedAt).Scan(&id, &epoch)
		switch {
		case err == nil:
			built.DelegationID, built.DelegationEpoch = id, epoch
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return fmt.Errorf("read the run's delegation: %w", err)
		}
	}
	var (
		mandateID, delegationID string
		mandateEpoch            int64
		delegationEpoch         *int64
		matches                 int
	)
	err := rows(ctx, `
SELECT m.id::text, m.revocation_epoch, coalesce(m.delegation_id::text, ''), d.revocation_epoch, count(*) OVER ()
FROM elitea_identity.mandates AS m
LEFT JOIN elitea_identity.delegations AS d
  ON d.id = m.delegation_id AND d.tenant_project_id = m.tenant_project_id
WHERE m.tenant_project_id = $1 AND m.agent_binding_id = $2::uuid AND m.state = 'active'
  AND m.not_before <= $4 AND m.expires_at > $4
  AND CASE WHEN $3::uuid <> '00000000-0000-0000-0000-000000000000'
           THEN m.kind = 'delegated_background' AND m.subject_user_id = $3
           ELSE m.kind = 'autonomous' END
ORDER BY m.id
LIMIT 1`, facts.tenantProjectID, built.AgentBindingID, userID, facts.admittedAt).
		Scan(&mandateID, &mandateEpoch, &delegationID, &delegationEpoch, &matches)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read the run's mandate: %w", err)
	}
	if matches != 1 {
		return nil
	}
	built.MandateID, built.MandateEpoch = mandateID, mandateEpoch
	if delegationID != "" && delegationEpoch != nil {
		built.DelegationID, built.DelegationEpoch = delegationID, *delegationEpoch
	}
	return nil
}

// ErrParentSecurityContextMissing is a governed parent run that has no stored
// security context: its child cannot inherit, and admission fails loudly
// rather than record an unbound context.
var ErrParentSecurityContextMissing = errors.New("the governed parent run has no stored security context")

// admitChildExecutionProfile is admitExecutionProfile for a child that runs
// inside another execution: a code-sandbox toolkit call made from a code job
// (issue 1557). A governed child inherits the parent run's binding and frozen
// credential references; a child with no governed parent, or any other
// admission, gets exactly what admitExecutionProfile gives it. A direct call
// that started outside any run has no parent, so its context binds no agent
// and the broker denies it before any secret is read.
func admitChildExecutionProfile(ctx context.Context, tx pinExecutor, rows rowFunc, admission profile.Admission, pin admissionPin, facts securityContextFacts, parentExecutionID string) (securitycontext.Reference, error) {
	if parentExecutionID == "" {
		return admitExecutionProfile(ctx, tx, rows, admission, pin, facts)
	}
	guard := admission.Governed() || admission.ContinuationGuard()
	if admission.Governed() {
		// In every mode a child copies its governed parent's pin
		// (ADR-0039 Amendment 2, D3): lowering the mode must not let the
		// toolkit calls of a run still in flight escape to the legacy path.
		// With the flag off the child is what it was before the mode existed.
		if err := copyParentPin(ctx, tx, pin, parentExecutionID); err != nil {
			return securitycontext.Reference{}, err
		}
	}
	if err := pinExecutionAdmission(ctx, tx, admission.Effective(ctx), pin); err != nil {
		return securitycontext.Reference{}, err
	}
	if !guard {
		return securitycontext.Reference{}, nil
	}
	var (
		revisionID                  *string
		digest                      []byte
		parentBytes, parentDigest   []byte
		parentContent, parentSchema string
	)
	err := rows(ctx, `
SELECT policy_revision_id, policy_digest
FROM elitea_runtime.execution_admission_profiles
WHERE execution_id = $1 AND profile = 'elitea.credential-profile.governed.v1'`, pin.executionID).Scan(&revisionID, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return securitycontext.Reference{}, nil
	}
	if err != nil {
		return securitycontext.Reference{}, fmt.Errorf("read governed admission pin: %w", err)
	}
	if revisionID == nil || len(digest) != len(runtimedomain.Digest{}) {
		return securitycontext.Reference{}, errors.New("governed admission pin has no revision")
	}
	if stored, ok, err := storedSecurityContext(ctx, rows, pin.executionID); err != nil || ok {
		return stored, err
	}
	err = rows(ctx, `
SELECT context_bytes, digest, content_id, schema_revision
FROM elitea_runtime.execution_security_contexts
WHERE execution_id = $1`, parentExecutionID).Scan(&parentBytes, &parentDigest, &parentContent, &parentSchema)
	if errors.Is(err, pgx.ErrNoRows) {
		// A parent that is not governed has nothing to inherit. A governed
		// parent with no context row is a fault: recording an unbound child
		// would read as "not governed" and hide it.
		var governed bool
		if err := rows(ctx, `
SELECT EXISTS (SELECT 1 FROM elitea_runtime.execution_admission_profiles
               WHERE execution_id = $1 AND profile = 'elitea.credential-profile.governed.v1')`,
			parentExecutionID).Scan(&governed); err != nil {
			return securitycontext.Reference{}, fmt.Errorf("read the parent run's admission profile: %w", err)
		}
		if governed {
			return securitycontext.Reference{}, ErrParentSecurityContextMissing
		}
		return recordSecurityContext(ctx, tx, rows, pin.executionID, facts)
	}
	if err != nil {
		return securitycontext.Reference{}, fmt.Errorf("read the parent run's security context: %w", err)
	}
	parentRef := securitycontext.Reference{ContentID: parentContent, SchemaRevision: parentSchema}
	if len(parentDigest) != len(parentRef.Digest) {
		return securitycontext.Reference{}, errors.New("stored parent security context digest is malformed")
	}
	copy(parentRef.Digest[:], parentDigest)
	message, err := securitycontext.Verify(parentBytes, parentRef)
	if err != nil {
		return securitycontext.Reference{}, fmt.Errorf("verify the parent run's security context: %w", err)
	}
	built, err := securitycontext.InheritedFrom(message, *revisionID, runtimedomain.Digest(digestArray(digest)), facts.tenantProjectID, facts.admittedAt)
	if errors.Is(err, securitycontext.ErrNotInheritable) {
		// Another project's parent: nothing is inherited, so the child binds
		// no agent and the broker denies it (credential_reference_not_frozen).
		return recordSecurityContext(ctx, tx, rows, pin.executionID, facts)
	}
	if err != nil {
		return securitycontext.Reference{}, err
	}
	encoded, reference, err := built.Marshal(pin.executionID)
	if err != nil {
		return securitycontext.Reference{}, err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_security_contexts (
    execution_id, content_id, schema_revision, digest, context_bytes
) VALUES ($1, $2, $3, $4, $5)`,
		pin.executionID, reference.ContentID, reference.SchemaRevision, reference.Digest[:], encoded,
	); err != nil {
		return securitycontext.Reference{}, fmt.Errorf("store execution security context: %w", err)
	}
	return reference, nil
}

// copyParentPin pins the child execution as its parent is pinned, when the
// parent has a governed pin. An existing pin of the child stands. No parent
// pin, or a legacy one, writes nothing.
func copyParentPin(ctx context.Context, tx pinExecutor, pin admissionPin, parentExecutionID string) error {
	var scope any
	if pin.continuationScope != "" {
		scope = pin.continuationScope
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.execution_admission_profiles (
    execution_id, profile, policy_revision_id, policy_digest, continuation_scope
)
SELECT $1::text, profile, policy_revision_id, policy_digest, $3::text
FROM elitea_runtime.execution_admission_profiles
WHERE execution_id = $2 AND profile = 'elitea.credential-profile.governed.v1'
ON CONFLICT (execution_id) DO NOTHING`,
		pin.executionID, parentExecutionID, scope,
	); err != nil {
		return fmt.Errorf("copy the parent run's admission pin: %w", err)
	}
	return nil
}
