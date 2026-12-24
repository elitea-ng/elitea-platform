package runtimecomposition

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"math"

	"github.com/jackc/pgx/v5/pgxpool"

	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialgovernance/profile"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// governedAgentCredentials composes the agent admission step that resolves
// and freezes governed credential references (#1119). It is nil unless
// admissions are governed: with credential governance off neither the
// resolver nor its readers are built, and admission is unchanged.
func governedAgentCredentials(admission profile.Admission, pool *pgxpool.Pool) (*agentexecutionapp.GovernedCredentials, error) {
	if !admission.Governed() {
		return nil, nil
	}
	if pool == nil {
		return nil, errors.New("governed agent credentials need the admission pool")
	}
	// Reads only: no grant or binding is written here. The one write is the
	// audit decision of a binding whose definition digest is not the run's
	// version's (#1462).
	grants := repos.NewCredentialGrants(pool, nil)
	resolver, err := configurationapp.NewGovernedReferenceResolver(grants, grants, grants, nil)
	if err != nil {
		return nil, err
	}
	toolkits, err := repos.NewCurrentToolkitsRepository(pool)
	if err != nil {
		return nil, err
	}
	audit, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, fmt.Errorf("construct the definition digest security audit appender: %w", err)
	}
	definitions, err := repos.NewAgentDefinitionDigests(pool, audit)
	if err != nil {
		return nil, err
	}
	return agentexecutionapp.NewGovernedCredentials(resolver, repos.NewAgentIdentityBindings(pool, nil),
		governedToolkitSource{repository: toolkits}, repos.NewAgentAdmissionReplays(pool), definitions)
}

// governedToolkitSource reads a toolkit's stored row from the run's project.
type governedToolkitSource struct {
	repository currentToolkitStore
}

func (s governedToolkitSource) StoredToolkit(ctx context.Context, projectID objectids.ProjectID, toolkitID objectids.ToolkitID) (string, map[string]any, bool, error) {
	if projectID <= 0 || projectID > math.MaxInt32 || toolkitID <= 0 || toolkitID > math.MaxInt32 {
		return "", nil, false, nil
	}
	toolkit, found, err := readCurrentToolkit(ctx, s.repository, objectids.ProjectIDFromInt64(int64(int32(projectID))), objectids.ToolkitIDFromInt64(int64(int32(toolkitID))))
	if err != nil || !found {
		return "", nil, false, err
	}
	settings, ok := toolkit.Settings.(map[string]any)
	if !ok || settings == nil {
		return "", nil, false, errInvalidCurrentToolkitAdapterRow
	}
	return toolkit.Type, settings, true, nil
}

// auditOnlyEvaluator composes the Audit only evaluation of credential
// governance (ADR-0039 Amendment 2, A2.2): what Enforce would refuse at
// admission, recorded while the legacy path runs. It reads the same sources as
// governedAgentCredentials and writes only the would-deny aggregate and its
// audit event. Nil unless admissions are governed.
func auditOnlyEvaluator(admission profile.Admission, pool *pgxpool.Pool) (*agentexecutionapp.AuditOnly, error) {
	if !admission.Governed() {
		return nil, nil
	}
	if pool == nil {
		return nil, errors.New("the audit only evaluation needs the admission pool")
	}
	grants := repos.NewCredentialGrants(pool, nil)
	resolver, err := configurationapp.NewGovernedReferenceResolver(grants, grants, grants, nil)
	if err != nil {
		return nil, err
	}
	toolkits, err := repos.NewCurrentToolkitsRepository(pool)
	if err != nil {
		return nil, err
	}
	// No appender: this path writes no definition-mismatch event.
	definitions, err := repos.NewAgentDefinitionDigests(pool, nil)
	if err != nil {
		return nil, err
	}
	audit, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, fmt.Errorf("construct the would-deny security audit appender: %w", err)
	}
	store, err := repos.NewCredentialWouldDenyStore(pool, audit)
	if err != nil {
		return nil, err
	}
	return agentexecutionapp.NewAuditOnly(resolver, repos.NewAgentIdentityBindings(pool, nil),
		governedToolkitSource{repository: toolkits}, definitions, wouldDenyRecorder{store: store}, nil)
}

// wouldDenyRecorder adapts the aggregate store to the evaluator.
type wouldDenyRecorder struct {
	store *repos.CredentialWouldDenyStore
}

func (r wouldDenyRecorder) RecordWouldDeny(ctx context.Context, denied agentexecutionapp.WouldDenyRecord) error {
	return r.store.Record(ctx, repos.WouldDeny{
		TenantProjectID: denied.TenantProjectID, ApplicationVersionID: denied.ApplicationVersionID, ToolkitID: denied.ToolkitID,
		Reasons: denied.Reasons, ExecutionID: denied.ExecutionID,
	})
}
