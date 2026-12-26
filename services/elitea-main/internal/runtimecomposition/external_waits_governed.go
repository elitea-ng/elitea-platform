package runtimecomposition

// A governed run's wait for CI (ADR-0045 Amendment 1, A1.6, issue 4127). Main
// never reads the toolkit's secret for it: every poll is a credential-use
// decision of the credential broker, made with the run's frozen security
// context, for a read-only token narrowed to the one repository.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	toolkitexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkitexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialadapters"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialbroker"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/credentialgrant"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/githubci"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

// pollWorkloadID is the workload the poller's redemptions are audited under:
// elitea-main itself, not a worker.
const pollWorkloadID = "elitea-main/external-condition-poller"

// pollRunReader reads the stored security context of a run.
type pollRunReader interface {
	run(ctx context.Context, executionID string, generation int64) (credentialbroker.ClaimedRun, error)
}

// governedWaitBroker makes a governed wait's credential-use decisions.
type governedWaitBroker struct {
	broker     storage.CredentialRedeemer
	runs       pollRunReader
	references credentialgrant.ReferenceReader
	targets    credentialgrant.TargetReader
	toolkits   toolkitexecutionapp.CurrentMCPToolkitReader
	logger     *slog.Logger
	newID      func() (uuid.UUID, error)
}

var _ conditionwait.Governed = (*governedWaitBroker)(nil)

// Source reads the run's toolkit without its secret: the repository and
// allowed targets of the stored toolkit, and the API base and provider of the
// credential reference the run froze for it.
func (g *governedWaitBroker) Source(ctx context.Context, executionID string, projectID objectids.ProjectID,
	actor objectids.UserID, toolkitID objectids.ToolkitID) (conditionwait.GovernedSource, error) {
	claimed, err := g.runs.run(ctx, executionID, 0)
	if err != nil {
		return conditionwait.GovernedSource{}, err
	}
	message, err := securitycontext.Verify(claimed.ContextBytes, securitycontext.Reference{Digest: runtimedomain.Digest(claimed.ContextDigest)})
	if err != nil {
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	}
	frozen, ok := securitycontext.CredentialReferenceFor(message, toolkitID)
	if !ok || frozen.CredentialReferenceID == "" {
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	}
	reference, err := g.references.CredentialReference(ctx, projectID, frozen.CredentialReferenceID)
	switch {
	case errors.Is(err, credentialgrant.ErrReferenceNotFound):
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	case err != nil:
		return conditionwait.GovernedSource{}, err
	}
	if reference.ProviderType != "github" && reference.ProviderType != credentialbroker.ProviderGitHubApp {
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	}
	target, err := g.targets.TargetBinding(ctx, projectID, reference.TargetBindingID)
	switch {
	case errors.Is(err, credentialgrant.ErrTargetNotFound):
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	case err != nil:
		return conditionwait.GovernedSource{}, err
	}
	base, err := githubci.ParseBase(target.TargetIdentity)
	if err != nil {
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	}
	toolkit, found, err := g.toolkits.GetCurrentMCPToolkit(ctx, projectID, actor, toolkitID)
	switch {
	case err != nil:
		return conditionwait.GovernedSource{}, err
	case !found || toolkit.ID != toolkitID:
		return conditionwait.GovernedSource{}, conditionwait.ErrToolkitNotFound
	}
	source := conditionwait.GovernedSource{ToolkitType: toolkit.Type, Base: base, ProviderType: reference.ProviderType,
		CredentialReferenceID: reference.ID}
	if saved, ok := toolkit.Settings["repository"].(string); ok {
		source.Repository, _ = toolkittargets.GitHubRepository(saved)
	}
	if source.AllowedTargets, err = toolkittargets.Parse(toolkit.Type, toolkit.Settings); err != nil {
		// A list that cannot be read allows nothing.
		source.Repository = ""
	}
	return source, nil
}

// Redeem is one poll's decision: a bound invocation of the operation
// checks.read on the repository, through the broker.
func (g *governedWaitBroker) Redeem(ctx context.Context, poll conditionwait.GovernedPoll) (conditionwait.GovernedToken, error) {
	claimed, err := g.runs.run(ctx, poll.ExecutionID, poll.Generation)
	switch {
	case errors.Is(err, conditionwait.ErrToolkitNotFound):
		// The run or its stored context is gone: a definite end, as Source
		// answers it, and not a broker that may come back.
		return conditionwait.GovernedToken{}, conditionwait.ErrToolkitNotFound
	case err != nil:
		return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseUnavailable
	}
	id, err := g.newID()
	if err != nil {
		return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseUnavailable
	}
	operation := credentialadapters.GitHubChecksRead
	if poll.ProviderType == credentialbroker.ProviderGitHubApp {
		operation = credentialadapters.GitHubAppChecksRead
	}
	digest := sha256.Sum256([]byte("wait_for_ci\x00" + poll.Repository + "\x00" + poll.WaitID))
	result, err := g.broker.Redeem(ctx, credentialbroker.RedeemRequest{
		Run: claimed,
		Invocation: credentialbroker.BoundToolInvocation{InvocationID: id.String(), ToolCallID: toolCallID(poll),
			ToolkitID: poll.ToolkitID, OperationID: string(operation), ResourceRef: poll.Repository, ArgumentsDigest: digest},
		SecurityContextDigest: claimed.ContextDigest,
	})
	if err != nil {
		g.logger.WarnContext(ctx, "governed wait credential decision unavailable", "execution_id", poll.ExecutionID)
		return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseUnavailable
	}
	return governedAnswer(result, poll.ProviderType)
}

// toolCallID is the invocation's tool call id: the agent's own call at
// admission, the wait at a poll. One longer than the broker takes is replaced
// by its digest.
func toolCallID(poll conditionwait.GovernedPoll) string {
	id := "wait_for_ci:" + poll.WaitID
	if poll.Admission {
		id = "wait_for_ci:call:" + poll.WaitID
	}
	if len(id) > 200 {
		sum := sha256.Sum256([]byte(id))
		return fmt.Sprintf("wait_for_ci:sha256:%x", sum)
	}
	return id
}

// governedAnswer maps the broker's result. Only a database, secret store or
// mint that could not answer is unavailable; every other denial (no grant, a
// revoked grant or authority, a repository outside the grant, a class it does
// not serve) is a refusal. Whatever the broker released is destroyed here.
func governedAnswer(result credentialbroker.Result, providerType string) (conditionwait.GovernedToken, error) {
	if result.Denial != nil {
		if result.Denial.Code == credentialbroker.CodeBackendUnavailable || result.Denial.Reason() == "audit_failed" {
			return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseUnavailable
		}
		return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseRefused
	}
	envelope := result.Envelope
	if envelope == nil {
		return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseUnavailable
	}
	defer envelope.Destroy()
	token := string(envelope.Material[credentialadapters.GitHubTokenKey])
	if token == "" {
		return conditionwait.GovernedToken{}, conditionwait.ErrCredentialUseRefused
	}
	return conditionwait.GovernedToken{Value: token, ExpiresAt: envelope.NotAfter, TargetIdentity: envelope.TargetIdentity,
		Revoke: providerType == credentialbroker.ProviderGitHubApp}, nil
}

// storedRunReader reads a run's security context from the runtime tables.
type storedRunReader struct{ pool *pgxpool.Pool }

// run reads the job (generation 0 means the latest) and its stored context.
func (r storedRunReader) run(ctx context.Context, executionID string, generation int64) (credentialbroker.ClaimedRun, error) {
	claimed := credentialbroker.ClaimedRun{ExecutionID: executionID, WorkloadID: pollWorkloadID}
	var digest []byte
	var stored int64
	err := r.pool.QueryRow(ctx, `
SELECT j.generation, j.resource_project_id, j.actor_id, sc.context_bytes, sc.digest
FROM elitea_runtime.execution_jobs AS j
JOIN elitea_runtime.execution_security_contexts AS sc ON sc.execution_id = j.execution_id
WHERE j.execution_id = $1 AND ($2::bigint = 0 OR j.generation = $2)
ORDER BY j.generation DESC LIMIT 1`, executionID, generation,
	).Scan(&stored, &claimed.TenantProjectID, &claimed.ActorID, &claimed.ContextBytes, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialbroker.ClaimedRun{}, conditionwait.ErrToolkitNotFound
	}
	if err != nil {
		return credentialbroker.ClaimedRun{}, fmt.Errorf("read the run's security context: %w", err)
	}
	if len(digest) != len(claimed.ContextDigest) {
		return credentialbroker.ClaimedRun{}, errors.New("the run's stored context digest is malformed")
	}
	claimed.Generation = uint64(stored)
	copy(claimed.ContextDigest[:], digest)
	return claimed, nil
}

// newGovernedWaitBroker composes the governed poll's decisions; nil when
// credential governance is off (a governed wait is then refused).
func newGovernedWaitBroker(pool *pgxpool.Pool, broker storage.CredentialRedeemer, grants *credentialGrantReaders,
	toolkits toolkitexecutionapp.CurrentMCPToolkitReader, logger *slog.Logger) *governedWaitBroker {
	if pool == nil || broker == nil || grants == nil || toolkits == nil {
		return nil
	}
	return &governedWaitBroker{broker: broker, runs: storedRunReader{pool: pool}, references: grants.references,
		targets: grants.targets, toolkits: toolkits, logger: logger, newID: uuid.NewV7}
}

// credentialGrantReaders are the reads of a credential reference and its
// target (repos.CredentialGrants serves both; it writes nothing here).
type credentialGrantReaders struct {
	references credentialgrant.ReferenceReader
	targets    credentialgrant.TargetReader
}

// governedWaits is the governed side of the waits: the broker's decisions for
// every poll of a governed run. It is nil without the credential broker, and
// a governed wait is then refused with credential_use_refused. (A nil
// *governedWaitBroker is never boxed into the interface.)
func governedWaits(dependencies Dependencies, toolkits toolkitexecutionapp.CurrentMCPToolkitReader) conditionwait.Governed {
	if dependencies.AdmissionPool == nil || dependencies.CredentialBroker == nil {
		return nil
	}
	grants := repos.NewCredentialGrants(dependencies.AdmissionPool, nil)
	composed := newGovernedWaitBroker(dependencies.AdmissionPool, dependencies.CredentialBroker,
		&credentialGrantReaders{references: grants, targets: grants}, toolkits, dependencies.Logger)
	if composed == nil {
		return nil
	}
	return composed
}
