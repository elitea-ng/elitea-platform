package storage

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/browserruntime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workspaceruntime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
)

const (
	EliteaClientTokenSchemaVersion = "elitea.runtime.elitea-client-token.v1"
	maxEliteaClientTokenBytes      = 16 * 1024
	maxRuntimeContextResponseBytes = 32 * 1024

	runtimeContextStageProjectIdentity   = "project_identity"
	runtimeContextStageClaimAuthorize    = "claim_authorization"
	runtimeContextStageExecutionActor    = "execution_actor"
	runtimeContextStageExecutionMode     = "execution_mode"
	runtimeContextStageActorPATIssuance  = "actor_pat_issuance"
	runtimeContextStageSystemPATIssuance = "project_system_pat_issuance"
	runtimeContextStagePATValidation     = "pat_validation"
	runtimeContextStagePrincipalBinding  = "principal_binding"
	runtimeContextStageSecretsHeader     = "project_secrets_header"
	runtimeContextStageRunToken          = "run_token_issuance"
	runtimeContextInitiatorUser          = "user"
	runtimeContextInitiatorSchedule      = "schedule"
)

type runtimeContextUnavailableError struct {
	stage string
}

func (e *runtimeContextUnavailableError) Error() string {
	return ErrContentUnavailable.Error()
}

func (e *runtimeContextUnavailableError) Unwrap() error {
	return ErrContentUnavailable
}

func runtimeContextUnavailable(stage string) error {
	return &runtimeContextUnavailableError{stage: stage}
}

func runtimeContextUnavailableStage(err error) string {
	var unavailable *runtimeContextUnavailableError
	if !errors.As(err, &unavailable) {
		return "unknown"
	}
	switch unavailable.stage {
	case runtimeContextStageProjectIdentity,
		runtimeContextStageClaimAuthorize,
		runtimeContextStageExecutionActor,
		runtimeContextStageExecutionMode,
		runtimeContextStageActorPATIssuance,
		runtimeContextStageRunToken,
		runtimeContextStageSystemPATIssuance,
		runtimeContextStagePATValidation,
		runtimeContextStagePrincipalBinding,
		runtimeContextStageNestedVersionRead,
		runtimeContextStageNestedVersionFreeze,
		runtimeContextStageAttachmentRead,
		runtimeContextStageAttachmentConversation,
		runtimeContextStageSkillWrite,
		runtimeContextStageProjectContextRead,
		runtimeContextStageProjectContextWrite,
		runtimeContextStageArtifactList,
		runtimeContextStageArtifactRead,
		runtimeContextStageArtifactWrite,
		runtimeContextStageArtifactDelete,
		runtimeContextStageWorkspace,
		runtimeContextStageBrowser:
		return unavailable.stage
	default:
		return "unknown"
	}
}

// RuntimeContextAuthorization is derived only from an active durable claim.
// The request cannot select a project or capability independently.
type RuntimeContextAuthorization struct {
	ResourceProjectID objectids.ProjectID
	ActorID           string
	Initiator         string
	// ConversationID is the claimed AGENT execution's own conversation —
	// agent_execution_jobs.client_stream_id, which is chat_conversations.uuid
	// (the join every current-chat projection makes, e.g.
	// repos/configuration_validation_results.go). It is empty for an index
	// ingest claim, which has no conversation, so a route that needs it must
	// require it rather than assume it.
	//
	// It exists because one route authorizes on it: chat attachments are keyed
	// `{conversationUUID}/{filename}` and the object-read route refuses any key
	// outside the claim's own conversation (runtime_attachment_object.go). The
	// value is read from the claimed row for exactly that reason — a
	// conversation the REQUEST named would authorize nothing.
	ConversationID string
	// Orchestrator is true strictly for claimed adhoc executions backed by an
	// active orchestrator root budget envelope (scopes AudienceOrchestrator run tokens).
	Orchestrator bool
	// LeaseExpiresAt bounds minted internal OBO run tokens to the active claim lease.
	LeaseExpiresAt time.Time
}

// RuntimeContextAuthorizer applies the same workload-certificate, session,
// claim, generation, desired-state, and fence checks as private input reads.
type RuntimeContextAuthorizer interface {
	AuthorizeRuntimeContext(context.Context, ContentClaim) (RuntimeContextAuthorization, error)
}

// ClaimLeaseExpiryResolver is optionally implemented by authorizers backed by a live claim store.
type ClaimLeaseExpiryResolver interface {
	ResolveClaimLeaseExpiry(context.Context, ContentClaim) (time.Time, error)
}

// ProjectTokenValidator is the narrow bridge to the production Auth graph's
// existing current-baseline HS512 PAT validator.
type ProjectTokenValidator interface {
	ValidateToken(context.Context, string) (auth.User, error)
}

// ActorTokenIssuer mints a NEW short-lived token for the exact durable
// execution actor (authsvc.PurposeTokenMinter, purpose `run`, issue 2961).
// It must not select a different principal, and it never reads or signs an
// existing token row.
type ActorTokenIssuer interface {
	MintActorToken(context.Context, objectids.UserID) (string, error)
}

// ProjectSystemToken is a token minted for the already-provisioned project
// system identity, used by a scheduled execution. The schedule's created_by remains the
// attribution actor; it is intentionally not the bearer principal.
type ProjectSystemToken struct {
	projectID objectids.ProjectID
	userID    objectids.UserID
	token     string
}

func NewProjectSystemToken(projectID objectids.ProjectID, userID objectids.UserID, token string) ProjectSystemToken {
	return ProjectSystemToken{projectID: projectID, userID: userID, token: token}
}

func (t ProjectSystemToken) ProjectID() objectids.ProjectID { return t.projectID }
func (t ProjectSystemToken) UserID() objectids.UserID       { return t.userID }
func (t ProjectSystemToken) Token() string                  { return t.token }
func (t ProjectSystemToken) String() string                 { return "storage.ProjectSystemToken{redacted}" }
func (t ProjectSystemToken) GoString() string               { return t.String() }

// ProjectSystemTokenIssuer mints a NEW short-lived token for the
// already-provisioned project system identity (purpose `project_system`,
// issue 2961). It must never create an identity or fall back to an
// administrator.
type ProjectSystemTokenIssuer interface {
	MintProjectSystemToken(context.Context, objectids.ProjectID) (ProjectSystemToken, error)
}

// ProjectSystemIdentityChecker answers the user id of a project's active
// system identity without minting a token.
type ProjectSystemIdentityChecker interface {
	CheckProjectSystemIdentity(context.Context, objectids.ProjectID) (objectids.UserID, error)
}

// ProjectSystemIdentityService is the schedule executor's preflight: it
// checks that the project system identity a scheduled run will get a token
// for exists and is active. It mints no token, so a preflight leaves no
// credential behind (issue 2961), and returns no bearer material.
type ProjectSystemIdentityService struct {
	checker ProjectSystemIdentityChecker
}

func NewProjectSystemIdentityService(
	checker ProjectSystemIdentityChecker,
) (*ProjectSystemIdentityService, error) {
	if checker == nil {
		return nil, errors.New("project-system identity dependencies are required")
	}
	return &ProjectSystemIdentityService{checker: checker}, nil
}

func (service *ProjectSystemIdentityService) CheckProjectSystemIdentity(
	ctx context.Context,
	projectID objectids.ProjectID,
) error {
	if service == nil || service.checker == nil || ctx == nil || !projectID.Valid() {
		return runtimeContextUnavailable(runtimeContextStageSystemPATIssuance)
	}
	principalID, err := service.checker.CheckProjectSystemIdentity(ctx, projectID)
	if err != nil || !principalID.Valid() {
		if contextErr := ctx.Err(); contextErr != nil {
			return contextErr
		}
		return runtimeContextUnavailable(runtimeContextStageSystemPATIssuance)
	}
	return nil
}

type EliteaClientTokenContext struct {
	SchemaVersion string              `json:"schema_version"`
	ProjectID     objectids.ProjectID `json:"project_id"`
	Token         string              `json:"token"`
	// SecretsHeaderValue is the project's own `X-SECRET` value, which the SDK
	// client puts on every call it makes back to this service (#408).
	//
	// It is `omitempty` for two reasons, and both are load-bearing:
	//
	//  1. A worker that does not ASK for it never sees it. The field is served
	//     only to a request that carries the accept header
	//     (content_server.go, runtimeContextAcceptHeader), so a worker built
	//     before this field existed keeps receiving the exact three-key object
	//     it validates. Both current workers reject an unknown key outright —
	//     Python compares the key set, Rust uses `deny_unknown_fields` — so an
	//     unconditional field would fail every token redemption on every worker
	//     pod that a rolling deploy has not yet replaced.
	//  2. A project with NO value serves no field. The absence is not silent:
	//     Resolve logs it, and the version-details route answers 403 with the
	//     repair. Failing the whole redemption instead would take every agent
	//     turn on that project down for a fault that costs it sub-agent calls
	//     alone.
	SecretsHeaderValue string `json:"secrets_header_value,omitempty"`
	// Workspace is the cloud executor's field (ADR-0034 decision 9), served
	// only to a worker that lists it in the accept header and only for a
	// cloud turn of a handed-off thread (runtime_workspace_context.go).
	Workspace *workspaceruntime.RuntimeContext `json:"workspace,omitempty"`
	// Browser is the cloud browser's field (ADR-0049, #1596), served only
	// to a worker that lists it in the accept header and only when the
	// project's `browser` setting is enabled (runtime_browser_context.go).
	Browser *browserruntime.RuntimeContext `json:"browser,omitempty"`
	// InternalRunToken is the signed eio1. internal OBO run token, served only
	// when requested in X-Elitea-Runtime-Context-Accept ("internal-run-token").
	InternalRunToken string `json:"internal_run_token,omitempty"`
	// ConsoleAssistantGrant is the grant credential of a turn of the console
	// assistant (ADR-0064 section 4), served only to a worker that lists
	// "console-assistant-grant" in the accept header, only for a run of the
	// assistant's hidden project, and only while the turn's panel is open. A
	// turn that is claimed again gets a new one and the earlier one is refused.
	ConsoleAssistantGrant string `json:"console_assistant_grant,omitempty"`
}

// ProjectSecretsHeaderReader reads one project's `secrets_header_value` — the
// value the SDK must send in `X-SECRET`, and the value
// api/v2/applications.secretHeaderRefusal compares that header against.
//
// The vault holds it under a per-project Fernet key, so this is a real read
// against the secrets handler and not a lookup the runtime can do itself.
type ProjectSecretsHeaderReader interface {
	ResolveProjectSecretsHeaderValue(ctx context.Context, projectID objectids.ProjectID) (string, error)
}

// EliteaClientTokenService materializes the exact bearer identity selected by
// the durable execution initiator only after private claim authorization. The
// value is never cached, logged, or persisted. Interactive executions use the
// attribution actor; scheduled executions, when explicitly enabled, use the
// already-provisioned project-system identity.
type EliteaClientTokenService struct {
	authorizer    RuntimeContextAuthorizer
	actorIssuer   ActorTokenIssuer
	projectIssuer ProjectSystemTokenIssuer
	validator     ProjectTokenValidator
	secretsHeader ProjectSecretsHeaderReader
	workspace     WorkspaceContextResolver
	browser       BrowserContextResolver
	runTokens     RunTokenIssuer
	internalOBO   InternalOBOIssuer
	consoleGrants ConsoleAssistantGrantIssuer
}

// InternalOBOIssuer mints signed eio1. internal OBO run tokens bound to an active claim.
type InternalOBOIssuer interface {
	MintForClaim(ctx context.Context, actorUserID objectids.UserID, projectID objectids.ProjectID, executionID string, generation uint64, leaseExp time.Time) (string, error)
}

// WithInternalOBO attaches an eio1. internal OBO token issuer to runtime context redemption.
func (s *EliteaClientTokenService) WithInternalOBO(issuer InternalOBOIssuer) *EliteaClientTokenService {
	if s != nil {
		s.internalOBO = issuer
	}
	return s
}

// RunTokenIssuer mints a governed run's run token (#1461,
// *runtoken.Signer): audiences the model gateway and the run project's
// artifacts, bound to the run's claim, valid while its lease is.
type RunTokenIssuer interface {
	Issue(binding runtoken.Binding) (string, error)
}

// WithRunTokens makes a governed-pinned run's client token a run token
// instead of the actor's personal access token (#1461). Composed with
// the governed pins; a legacy-pinned or unpinned run never reaches it, so
// its response is unchanged. It must be called before the server serves.
func (s *EliteaClientTokenService) WithRunTokens(issuer RunTokenIssuer) *EliteaClientTokenService {
	if s != nil {
		s.runTokens = issuer
	}
	return s
}

func NewEliteaClientTokenService(
	authorizer RuntimeContextAuthorizer,
	issuer ActorTokenIssuer,
	validator ProjectTokenValidator,
	secretsHeader ProjectSecretsHeaderReader,
) (*EliteaClientTokenService, error) {
	if authorizer == nil || issuer == nil || validator == nil || secretsHeader == nil {
		return nil, errors.New("runtime context dependencies are required")
	}
	return &EliteaClientTokenService{
		authorizer:    authorizer,
		actorIssuer:   issuer,
		validator:     validator,
		secretsHeader: secretsHeader,
	}, nil
}

// NewEliteaClientTokenServiceWithSchedules opt-in enables the current-baseline
// scheduled-execution identity rule. Keeping it separate from the existing
// constructor ensures production behavior does not change until the schedule
// runner is deliberately composed.
func NewEliteaClientTokenServiceWithSchedules(
	authorizer RuntimeContextAuthorizer,
	actorIssuer ActorTokenIssuer,
	projectIssuer ProjectSystemTokenIssuer,
	validator ProjectTokenValidator,
	secretsHeader ProjectSecretsHeaderReader,
) (*EliteaClientTokenService, error) {
	if authorizer == nil || actorIssuer == nil || projectIssuer == nil ||
		validator == nil || secretsHeader == nil {
		return nil, errors.New("runtime context dependencies are required")
	}
	return &EliteaClientTokenService{
		authorizer:    authorizer,
		actorIssuer:   actorIssuer,
		projectIssuer: projectIssuer,
		validator:     validator,
		secretsHeader: secretsHeader,
	}, nil
}

func (s *EliteaClientTokenService) Resolve(
	ctx context.Context,
	claim ContentClaim,
) (EliteaClientTokenContext, error) {
	value, _, err := s.resolve(ctx, claim, true, false, false)
	return value, err
}

// resolve issues the run's token. withSecretsHeader reads the project's
// X-SECRET value too; a worker that did not accept the field (and every
// governed run) never has it read.
func (s *EliteaClientTokenService) resolve(
	ctx context.Context,
	claim ContentClaim,
	withSecretsHeader bool,
	governedRun bool,
	withInternalOBO bool,
) (EliteaClientTokenContext, RuntimeContextAuthorization, error) {
	var authorization RuntimeContextAuthorization
	value, err := s.resolveTokenValue(ctx, claim, &authorization, withSecretsHeader, governedRun, withInternalOBO)
	if err != nil {
		return EliteaClientTokenContext{}, RuntimeContextAuthorization{}, err
	}
	return value, authorization, nil
}

func (s *EliteaClientTokenService) resolveTokenValue(
	ctx context.Context,
	claim ContentClaim,
	authorized *RuntimeContextAuthorization,
	withSecretsHeader bool,
	governedRun bool,
	withInternalOBO bool,
) (EliteaClientTokenContext, error) {
	if err := ctx.Err(); err != nil {
		return EliteaClientTokenContext{}, err
	}
	authorization, err := s.authorizer.AuthorizeRuntimeContext(ctx, claim)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return EliteaClientTokenContext{}, contextErr
		}
		if errors.Is(err, ErrContentUnauthorized) {
			return EliteaClientTokenContext{}, ErrContentUnauthorized
		}
		return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageClaimAuthorize)
	}
	if !authorization.ResourceProjectID.Valid() {
		return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageProjectIdentity)
	}
	*authorized = authorization
	actorID, err := objectids.ParseUserID(authorization.ActorID)
	if err != nil || !actorID.Valid() || actorID.String() != authorization.ActorID {
		return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageExecutionActor)
	}
	token := ""
	expectedPrincipalID := actorID
	switch authorization.Initiator {
	case runtimeContextInitiatorUser:
		token, err = s.actorIssuer.MintActorToken(ctx, actorID)
		if err != nil || len(token) == 0 || len(token) > maxEliteaClientTokenBytes {
			if contextErr := ctx.Err(); contextErr != nil {
				return EliteaClientTokenContext{}, contextErr
			}
			return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageActorPATIssuance)
		}
	case runtimeContextInitiatorSchedule:
		// A governed scheduled run never gets the project system token
		// (#1122): it runs under its mandate, through the broker and the
		// claim-bound routes, or not at all. Its client token is a run
		// token (#1473): it names the run's attribution actor and that
		// actor's token row, like a user-initiated governed run, and is
		// valid only for the model gateway and the run project's
		// artifacts, while this claim's lease is live. The actor's own
		// token is read only for its row and never leaves Main.
		if governedRun {
			if s.runTokens == nil {
				return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageExecutionMode)
			}
			token, err = s.actorIssuer.MintActorToken(ctx, actorID)
			if err != nil || len(token) == 0 || len(token) > maxEliteaClientTokenBytes {
				if contextErr := ctx.Err(); contextErr != nil {
					return EliteaClientTokenContext{}, contextErr
				}
				return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageActorPATIssuance)
			}
			break
		}
		if s.projectIssuer == nil {
			return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageExecutionMode)
		}
		token, expectedPrincipalID, err = issueProjectSystemToken(
			ctx,
			s.projectIssuer,
			authorization.ResourceProjectID,
		)
		if err != nil {
			return EliteaClientTokenContext{}, err
		}
	default:
		return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageExecutionMode)
	}

	tokenID, err := validatedRuntimeTokenID(
		ctx,
		s.validator,
		token,
		expectedPrincipalID,
	)
	if err != nil {
		return EliteaClientTokenContext{}, err
	}
	if governedRun && s.runTokens != nil {
		// A governed run gets a run token in place of the PAT (#1461):
		// it names the same actor and token row, so usage attributes as
		// before, but it reaches /llm and its project's artifacts only, and
		// only while this claim's lease is live. A governed scheduled run
		// reaches here with its actor's token row (#1473), never the
		// project system token.
		token, err = s.runTokens.Issue(runtoken.Binding{
			ExecutionID:  claim.ExecutionID,
			Generation:   claim.Generation,
			ClaimID:      claim.ClaimID,
			FenceToken:   claim.FenceToken,
			ProjectID:    authorization.ResourceProjectID,
			UserID:       expectedPrincipalID,
			TokenID:      tokenID,
			Orchestrator: authorization.Orchestrator,
		})
		if err != nil || len(token) == 0 || len(token) > maxEliteaClientTokenBytes {
			return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageRunToken)
		}
	}
	value := EliteaClientTokenContext{
		SchemaVersion: EliteaClientTokenSchemaVersion,
		ProjectID:     authorization.ResourceProjectID,
		Token:         token,
	}
	if withSecretsHeader {
		value.SecretsHeaderValue = s.projectSecretsHeaderValue(ctx, authorization.ResourceProjectID)
	}
	if withInternalOBO && s.internalOBO != nil {
		leaseExp := authorization.LeaseExpiresAt
		if leaseExp.IsZero() {
			if leaseResolver, ok := s.authorizer.(ClaimLeaseExpiryResolver); ok {
				resolvedLease, leaseErr := leaseResolver.ResolveClaimLeaseExpiry(ctx, claim)
				if leaseErr != nil {
					if errors.Is(leaseErr, ErrContentUnauthorized) {
						return EliteaClientTokenContext{}, ErrContentUnauthorized
					}
					return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageRunToken)
				}
				leaseExp = resolvedLease
			} else {
				leaseExp = time.Now().UTC().Add(5 * time.Minute)
			}
		}
		oboToken, oboErr := s.internalOBO.MintForClaim(
			ctx,
			expectedPrincipalID,
			authorization.ResourceProjectID,
			claim.ExecutionID,
			claim.Generation,
			leaseExp,
		)
		if oboErr != nil || len(oboToken) == 0 || len(oboToken) > maxEliteaClientTokenBytes {
			return EliteaClientTokenContext{}, runtimeContextUnavailable(runtimeContextStageRunToken)
		}
		value.InternalRunToken = oboToken
	}
	return value, nil
}

// projectSecretsHeaderValue reads the project's `X-SECRET` value, or reports
// the empty string when the project has none.
//
// IT DOES NOT FAIL THE REDEMPTION. The bearer token above is the identity of
// the whole execution: with no token nothing can run, so its issuance is a hard
// dependency. This value is narrower — it authenticates ONE route, the
// version-details read the SDK's sub-agent toolkit makes. A project whose vault
// will not open would lose every agent turn if this failed the redemption, and
// it loses only its sub-agent calls if this returns empty. The route says so
// with a 403 that names the repair (api/v2/applications, secretHeaderRefusal).
//
// The warning is the operator's signal, and it names the project, because a
// worker that quietly sends no `X-SECRET` looks exactly like a worker that
// sends the wrong one.
func (s *EliteaClientTokenService) projectSecretsHeaderValue(
	ctx context.Context,
	projectID objectids.ProjectID,
) string {
	value, err := s.secretsHeader.ResolveProjectSecretsHeaderValue(ctx, projectID)
	if err != nil || value == "" {
		slog.WarnContext(ctx,
			"the project has no X-SECRET value, so the worker cannot authenticate its version details reads",
			"project_id", projectID,
			"stage", runtimeContextStageSecretsHeader,
			"error", err)
		return ""
	}
	return value
}

func issueProjectSystemToken(
	ctx context.Context,
	issuer ProjectSystemTokenIssuer,
	projectID objectids.ProjectID,
) (string, objectids.UserID, error) {
	projectToken, err := issuer.MintProjectSystemToken(ctx, projectID)
	token := projectToken.Token()
	principalID := projectToken.UserID()
	if err != nil ||
		projectToken.ProjectID() != projectID ||
		!principalID.Valid() ||
		len(token) == 0 ||
		len(token) > maxEliteaClientTokenBytes {
		if contextErr := ctx.Err(); contextErr != nil {
			return "", objectids.UserID{}, contextErr
		}
		return "", objectids.UserID{}, runtimeContextUnavailable(
			runtimeContextStageSystemPATIssuance,
		)
	}
	return token, principalID, nil
}

// validatedRuntimeTokenID validates token as expectedPrincipalID's personal
// access token and answers its token row id.
func validatedRuntimeTokenID(
	ctx context.Context,
	validator ProjectTokenValidator,
	token string,
	expectedPrincipalID objectids.UserID,
) (objectids.TokenID, error) {
	principal, err := validator.ValidateToken(ctx, token)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return objectids.TokenID{}, contextErr
		}
		return objectids.TokenID{}, runtimeContextUnavailable(runtimeContextStagePATValidation)
	}
	ownerID, ownerOK := principal.OwningUserID()
	tokenID, tokenOK := objectids.Param[objectids.TokenID](principal.TokenID)
	expectedPrincipal := expectedPrincipalID.String()
	if !ownerOK || !ownerID.Valid() || !tokenOK ||
		ownerID != expectedPrincipalID || principal.ID != expectedPrincipal ||
		principal.UserID != expectedPrincipal || principal.AuthType != "token" {
		return objectids.TokenID{}, runtimeContextUnavailable(runtimeContextStagePrincipalBinding)
	}
	return tokenID, nil
}
