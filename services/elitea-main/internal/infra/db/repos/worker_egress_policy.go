package repos

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workercontentcontrols"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/workeregress"
	runtimedomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/runtime/securitycontext"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/provideroauth"
)

// WorkerEgressSources reads what a worker command's public egress policy is
// assembled from (ADR-0044 decision 2, application/workeregress): the
// platform section (centry.platform_config `worker_egress`), the project's
// `worker_egress` configuration row in its tenant `configuration` table, and
// the command's input bundle entries (elitea_runtime.input_bundle_entries),
// whose toolkit settings name the hosts the run's toolkits reach, and, for a
// governed run, the target bindings of its credentials (elitea_identity).
type WorkerEgressSources struct{ pool *pgxpool.Pool }

var (
	_ workeregress.PlatformReader         = (*WorkerEgressSources)(nil)
	_ workeregress.ProjectReader          = (*WorkerEgressSources)(nil)
	_ workeregress.InputReader            = (*WorkerEgressSources)(nil)
	_ workeregress.GovernedTargetReader   = (*WorkerEgressSources)(nil)
	_ workercontentcontrols.ProjectReader = (*WorkerEgressSources)(nil)
)

// workerEgressTxKey carries an open transaction the sources read through.
type workerEgressTxKey struct{}

// withWorkerEgressTx makes the sources read the command's input entries and
// security context through tx: an admission that prepares its command inside
// its own uncommitted transaction (the synchronous tool call) wrote those
// rows there, and a pool connection cannot see them until the commit.
func withWorkerEgressTx(ctx context.Context, tx pgx.Tx) context.Context {
	return context.WithValue(ctx, workerEgressTxKey{}, tx)
}

// workerEgressQuerier is what the sources read through: the pool, or the
// admission's transaction.
type workerEgressQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// querier answers the admission's transaction when ctx carries one, else the
// pool.
func (s *WorkerEgressSources) querier(ctx context.Context) workerEgressQuerier {
	if tx, ok := ctx.Value(workerEgressTxKey{}).(pgx.Tx); ok && tx != nil {
		return tx
	}
	return s.pool
}

// NewWorkerEgressSources reads through pool.
func NewWorkerEgressSources(pool *pgxpool.Pool) (*WorkerEgressSources, error) {
	if pool == nil {
		return nil, errors.New("worker egress sources database is required")
	}
	return &WorkerEgressSources{pool: pool}, nil
}

// WorkerEgressSettings reads the platform section.
func (s *WorkerEgressSources) WorkerEgressSettings(ctx context.Context) (platformconfig.WorkerEgressSettings, error) {
	return platformconfig.LoadWorkerEgressSettings(ctx, s.pool)
}

// WorkerEgressProjectEntries reads the project's own entries. A project with
// no row has none. An undecodable row is an error, never "none": the assembly
// then refuses the command instead of silently dropping the project's hosts.
// The entries are returned as stored; the assembly validates them. It always
// reads through the pool, never an admission's transaction: no admission
// writes this row, and a missing tenant table (undefinedTable) inside the
// admission's transaction would abort it.
func (s *WorkerEgressSources) WorkerEgressProjectEntries(ctx context.Context, projectID objectids.ProjectID) ([]string, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	var raw []byte
	err = s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT data FROM %s.configuration WHERE type = $1 ORDER BY seq LIMIT 1`, schema),
		configurationapp.WorkerEgressConfigurationType).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("worker egress: read the project setting: %w", err)
	}
	var setting struct {
		Allowlist []string `json:"allowlist"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &setting); err != nil {
			return nil, fmt.Errorf("%w: %v", workeregress.ErrProjectSettingCorrupt, err)
		}
	}
	return setting.Allowlist, nil
}

// InputEntries reads the named entries of one input bundle (through the
// admission's transaction when ctx carries one: withWorkerEgressTx).
func (s *WorkerEgressSources) InputEntries(ctx context.Context, inputBundleID string, entryIDs []string) (map[string][]byte, error) {
	rows, err := s.querier(ctx).Query(ctx, `
SELECT entry_id, content_bytes
FROM elitea_runtime.input_bundle_entries
WHERE input_bundle_id = $1 AND entry_id = ANY($2::text[])`, inputBundleID, entryIDs)
	if err != nil {
		return nil, fmt.Errorf("worker egress: read the input entries: %w", err)
	}
	defer rows.Close()
	entries := make(map[string][]byte, len(entryIDs))
	for rows.Next() {
		var id string
		var content []byte
		if err := rows.Scan(&id, &content); err != nil {
			return nil, fmt.Errorf("worker egress: read an input entry: %w", err)
		}
		entries[id] = content
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("worker egress: read the input entries: %w", err)
	}
	return entries, nil
}

// GovernedEgressTargets reads the targets a governed run's credentials are
// bound to, the way the credential broker resolves them at redemption: the
// run's stored security context (elitea_runtime.execution_security_contexts),
// checked against the command's reference digest, names one frozen reference
// per credentialed toolkit. A reference's target binding is read directly; a
// toolkit frozen at its digest alone resolves, per operation, to the run's
// one usable grant, so every active `use` grant of the agent binding for that
// toolkit counts. Each target answers its canonical identity and, when set,
// its audience (the host a delegated token is used against). It reads
// through the admission's transaction when ctx carries one
// (withWorkerEgressTx): the context is written by that admission.
func (s *WorkerEgressSources) GovernedEgressTargets(ctx context.Context, reference *runtimev1.ExecutionSecurityContextReferenceV1) ([]string, error) {
	contentID := reference.GetContentEntryId()
	if !securitycontext.IsContentID(contentID) || len(reference.GetDigest().GetValue()) != len(runtimedomain.Digest{}) {
		return nil, workeregress.ErrSecurityContextInvalid
	}
	executionID := strings.TrimPrefix(contentID, securitycontext.ContentIDPrefix)
	var contextBytes, digest []byte
	db := s.querier(ctx)
	err := db.QueryRow(ctx, `
SELECT context_bytes, digest
FROM elitea_runtime.execution_security_contexts
WHERE execution_id = $1`, executionID).Scan(&contextBytes, &digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, workeregress.ErrSecurityContextInvalid
	}
	if err != nil {
		return nil, fmt.Errorf("worker egress: read the security context: %w", err)
	}
	computed := runtimedomain.SHA256(contextBytes)
	if !bytes.Equal(digest, reference.GetDigest().GetValue()) || !bytes.Equal(computed[:], digest) {
		return nil, workeregress.ErrSecurityContextInvalid
	}
	stored := &runtimev1.ExecutionSecurityContextV1{}
	if err := proto.Unmarshal(contextBytes, stored); err != nil {
		return nil, workeregress.ErrSecurityContextInvalid
	}
	var targetIDs []string
	var digestOnly []objectids.ToolkitID
	// The frozen (reference, toolkit) pairs the Atlassian gateway branch
	// reads: reference "" is a toolkit whose reference the broker resolves
	// from the one usable grant.
	var frozenRefs []string
	var frozenToolkits []objectids.ToolkitID
	for _, frozen := range stored.GetCredentialReferences() {
		switch {
		case frozen.GetTargetBindingId() != "":
			if agentIdentityIsUUID(frozen.GetTargetBindingId()) {
				targetIDs = append(targetIDs, frozen.GetTargetBindingId())
			}
		case frozen.GetCredentialReferenceId() == "":
			if toolkit, ok := objectids.Param[objectids.ToolkitID](frozen.GetToolkitId()); ok {
				digestOnly = append(digestOnly, toolkit)
			}
		}
		reference := frozen.GetCredentialReferenceId()
		if toolkit, ok := objectids.Param[objectids.ToolkitID](frozen.GetToolkitId()); ok && (reference == "" || agentIdentityIsUUID(reference)) {
			frozenRefs = append(frozenRefs, reference)
			frozenToolkits = append(frozenToolkits, toolkit)
		}
	}
	if len(targetIDs) == 0 && len(digestOnly) == 0 && len(frozenToolkits) == 0 {
		return nil, nil
	}
	tenant, ok := objectids.Param[objectids.ProjectID](stored.GetTenantProjectId())
	if !ok {
		return nil, workeregress.ErrSecurityContextInvalid
	}
	binding := stored.GetAgentBindingId()
	if !agentIdentityIsUUID(binding) {
		binding = ""
	}
	rows, err := db.Query(ctx, `
SELECT t.target_identity, t.audience
FROM elitea_identity.target_bindings AS t
WHERE t.tenant_project_id = $1::uuid AND t.id = ANY($2::uuid[])
UNION
SELECT t.target_identity, t.audience
FROM elitea_identity.credential_use_grants AS g
JOIN elitea_identity.target_bindings AS t
  ON t.id = g.target_binding_id AND t.tenant_project_id = g.tenant_project_id
WHERE $3::text <> '' AND g.tenant_project_id = $1 AND g.agent_binding_id = NULLIF($3, '')::uuid
  AND g.toolkit_id = ANY($4::uuid[]) AND g.state = 'active'
  AND (g.expires_at IS NULL OR g.expires_at > clock_timestamp())
  AND 'use' = ANY (g.capabilities)
UNION
-- #1464: an Atlassian 3LO token is used at the API gateway, not at the
-- target site. Only the reference the run actually froze counts (or, for a
-- toolkit frozen without one, the reference of its usable grant), and only
-- while that reference is active and the agent binding holds an active,
-- unexpired use grant for it: what the broker would release.
SELECT $5::text, ''
FROM unnest($7::text[], $8::uuid[]) AS f(reference_id, toolkit_id)
JOIN elitea_identity.credential_use_grants AS g
  ON g.tenant_project_id = $1 AND g.agent_binding_id = NULLIF($3, '')::uuid
 AND g.toolkit_id = f.toolkit_id
 AND (f.reference_id = '' OR g.credential_reference_id = NULLIF(f.reference_id, '')::uuid)
 AND g.state = 'active' AND (g.expires_at IS NULL OR g.expires_at > clock_timestamp())
 AND 'use' = ANY (g.capabilities)
JOIN elitea_identity.credential_references AS r
  ON r.id = g.credential_reference_id AND r.tenant_project_id = $1
 AND r.target_binding_id = g.target_binding_id
WHERE $3::text <> '' AND r.state = 'active' AND r.class = 'oauth_delegated'
  AND r.provider_type = ANY($6::text[])`,
		tenant, targetIDs, binding, digestOnly,
		provideroauth.AtlassianAPIURL, provideroauth.AtlassianGatewayProviders(),
		frozenRefs, frozenToolkits)
	if err != nil {
		return nil, fmt.Errorf("worker egress: read the governed credential targets: %w", err)
	}
	defer rows.Close()
	var targets []string
	for rows.Next() {
		var identity, audience string
		if err := rows.Scan(&identity, &audience); err != nil {
			return nil, fmt.Errorf("worker egress: read a governed credential target: %w", err)
		}
		targets = append(targets, identity)
		if audience != "" {
			targets = append(targets, audience)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("worker egress: read the governed credential targets: %w", err)
	}
	return targets, nil
}

// AIDisclosureProjectSetting reads the project's `ai_disclosure` setting
// (ADR-0043 decision 3) for the worker content controls. A project with no
// row has the zero setting. An undecodable row is an error, never the zero
// setting: the command is then retried instead of silently losing the
// project's text. It reads through the pool, as WorkerEgressProjectEntries
// does.
func (s *WorkerEgressSources) AIDisclosureProjectSetting(ctx context.Context, projectID objectids.ProjectID) (workercontentcontrols.ProjectSetting, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return workercontentcontrols.ProjectSetting{}, err
	}
	var raw []byte
	err = s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT data FROM %s.configuration WHERE type = $1 ORDER BY seq LIMIT 1`, schema),
		configurationapp.AIDisclosureConfigurationType).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) || undefinedTable(err) {
		return workercontentcontrols.ProjectSetting{}, nil
	}
	if err != nil {
		return workercontentcontrols.ProjectSetting{}, fmt.Errorf("ai disclosure: read the project setting: %w", err)
	}
	var setting struct {
		MarkerText         string   `json:"marker_text"`
		OptOutToolkitTypes []string `json:"opt_out_toolkit_types"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &setting); err != nil {
			return workercontentcontrols.ProjectSetting{}, fmt.Errorf("ai disclosure: the project setting is corrupt: %w", err)
		}
	}
	return workercontentcontrols.ProjectSetting{
		MarkerText:         strings.TrimSpace(setting.MarkerText),
		OptOutToolkitTypes: setting.OptOutToolkitTypes,
	}, nil
}
