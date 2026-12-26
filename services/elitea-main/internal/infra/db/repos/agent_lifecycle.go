package repos

// Agent lifecycle governance (ADR-0040 decisions 1, 3, 5 and 6, issue
// #1497, shared 0204).
//
// The registry row of an agent is created with the application (the
// application save) and, for an agent that has none, by the first read.
// A publish of an agent whose tier needs approval goes through a change
// request: draft, submit (the publish checks and the release gate start),
// approvals by people other than the proposer, and the final approval
// publishes the candidate through the publish path in the approval's own
// transaction (CandidatePublisher). Every transition appends a security
// audit event (ADR-0039 outbox) in the same transaction, so a transition
// without its evidence does not happen.
//
// Lock order: the registry row, then the change request row, then what
// the publish locks (the version rows, the release head). The final
// approval takes the registry row first; a direct publish takes it as the
// first statement of its publish transaction (LockRegistryTx), before the
// version and head locks, so the two publish paths lock one agent in the
// same order. Approvals of one request serialise on its row.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentlifecycle"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// CandidatePublisher is the publish path a change request publishes its
// candidate through (eliteacore.Handler).
type CandidatePublisher interface {
	// PrecheckCandidate runs every publish check at submit, the validation
	// gate included. A failed check is a *agentlifecycle.PublishRefusal.
	PrecheckCandidate(ctx context.Context, candidate agentlifecycle.PublishCandidate) error
	// PublishCandidateTx publishes the candidate in tx and records its
	// release.
	PublishCandidateTx(ctx context.Context, tx pgx.Tx, candidate agentlifecycle.PublishCandidate) (agentlifecycle.PublishedCandidate, error)
	// AnnouncePublished emits the publish event after the commit.
	AnnouncePublished(ctx context.Context, projectID objectids.ProjectID, published agentlifecycle.PublishedCandidate)
}

// CandidateDigester digests what a release of a version would record, in
// the caller's transaction (*AgentReleases.CandidateDigestTx).
type CandidateDigester interface {
	CandidateDigestTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) ([32]byte, error)
}

// PolicySource reads the platform's tier table (the agent_lifecycle
// Configuration section) through query.
//
// query is the store's querier of the moment: the transaction when the read
// runs under the registry row's lock. It used to read on the pool, which
// took a SECOND connection while the transaction held one. N concurrent
// direct publishes on a pool of N connections then each held one and waited
// for another, and elitea-main stopped answering until a client gave up
// (the publish journeys on a 4-connection CI pool, 4 workers).
type PolicySource func(ctx context.Context, query platformconfig.QueryFunc) (agentlifecycle.Policy, error)

// AgentLifecycle stores the registry, change requests and attestations.
type AgentLifecycle struct {
	pool      *pgxpool.Pool
	audit     securityaudit.Appender
	policy    PolicySource
	gate      agentlifecycle.ReleaseGate
	publisher CandidatePublisher
	// marketplaceApplier applies an approved upgrade or upstream merge.
	marketplaceApplier MarketplaceApplier
	// delegationApplier approves, in the final approval's transaction, the
	// delegation grant a request of kind delegation carries.
	delegationApplier DelegationApplier
	// digester takes the candidate digest at submit and the final
	// approval. Without it only the version's revisions are compared.
	digester CandidateDigester
	now      func() time.Time
	// suspensionResumed is told the id of every certification suspension
	// an approval resumed, after the commit (the kill switch gate's
	// invalidation).
	suspensionResumed func(id objectids.ObjectID)
}

// AgentLifecycleOption configures the store.
type AgentLifecycleOption func(*AgentLifecycle)

// WithLifecycleGate sets the release gate. Without it NoGate applies.
func WithLifecycleGate(gate agentlifecycle.ReleaseGate) AgentLifecycleOption {
	return func(s *AgentLifecycle) {
		if gate != nil {
			s.gate = gate
		}
	}
}

// WithLifecyclePublisher sets the publish path of change requests. Without
// it a release change request cannot be approved (503).
func WithLifecyclePublisher(publisher CandidatePublisher) AgentLifecycleOption {
	return func(s *AgentLifecycle) { s.publisher = publisher }
}

// ComposePublisher sets the publish path after construction: the publish
// handler takes this store as its governor, so one of the two is built
// first. It is a composition-time call, before the store serves.
func (s *AgentLifecycle) ComposePublisher(publisher CandidatePublisher) {
	if s != nil {
		s.publisher = publisher
	}
}

// WithCandidateDigester sets the candidate digest (freshness of the
// attachments a release records).
func WithCandidateDigester(digester CandidateDigester) AgentLifecycleOption {
	return func(s *AgentLifecycle) { s.digester = digester }
}

// WithLifecyclePolicy sets the tier table source. Without it the store
// reads the agent_lifecycle section on every call.
func WithLifecyclePolicy(policy PolicySource) AgentLifecycleOption {
	return func(s *AgentLifecycle) {
		if policy != nil {
			s.policy = policy
		}
	}
}

// WithSuspensionResumed is told every certification suspension an
// approval resumed.
func WithSuspensionResumed(notify func(id objectids.ObjectID)) AgentLifecycleOption {
	return func(s *AgentLifecycle) { s.suspensionResumed = notify }
}

// NewAgentLifecycle builds the store. audit is required: a governed
// transition without its evidence is refused.
func NewAgentLifecycle(pool *pgxpool.Pool, audit securityaudit.Appender, policy PolicySource, options ...AgentLifecycleOption) (*AgentLifecycle, error) {
	if pool == nil {
		return nil, errors.New("agent lifecycle: the database pool is required")
	}
	if audit == nil {
		return nil, errors.New("agent lifecycle: the security audit appender is required")
	}
	if policy == nil {
		return nil, errors.New("agent lifecycle: the tier table source is required")
	}
	s := &AgentLifecycle{pool: pool, audit: audit, policy: policy, gate: agentlifecycle.NoGate{}, now: time.Now}
	for _, option := range options {
		option(s)
	}
	return s, nil
}

// lifecycleQuerier is a pgx.Tx or the pool.
type lifecycleQuerier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const registryColumns = `tenant_project_id, application_id, COALESCE(business_owner_id, '00000000-0000-0000-0000-000000000000'::uuid),
       COALESCE(technical_owner_id, '00000000-0000-0000-0000-000000000000'::uuid), risk_tier, intended_use, out_of_scope_use, data_classes,
       certification_state, COALESCE(certified_release_id, '00000000-0000-0000-0000-000000000000'::uuid), certified_at, recertify_by,
       state_reason, state_changed_at, created_at, updated_at, circuit_breaker`

func scanRegistry(row pgx.Row) (agentlifecycle.Registry, error) {
	var (
		r           agentlifecycle.Registry
		tier, state string
		dataClasses []string
	)
	if err := row.Scan(&r.ProjectID, &r.ApplicationID, &r.BusinessOwnerID, &r.TechnicalOwnerID, &tier,
		&r.IntendedUse, &r.OutOfScopeUse, &dataClasses, &state, &r.CertifiedReleaseID, &r.CertifiedAt,
		&r.RecertifyBy, &r.StateReason, &r.StateChangedAt, &r.CreatedAt, &r.UpdatedAt, &r.CircuitBreaker); err != nil {
		return agentlifecycle.Registry{}, err
	}
	if dataClasses == nil {
		dataClasses = []string{}
	}
	r.Tier, r.State, r.DataClasses = agentlifecycle.Tier(tier), agentlifecycle.CertificationState(state), dataClasses
	return r, nil
}

// ensureRegistry creates the registry row of an application that has none:
// tier low (a new agent), uncertified, the author of its first version as
// the technical owner. It creates nothing for an application that does not
// exist.
func ensureRegistry(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, applicationID objectids.ApplicationID) error {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return agentlifecycle.Refuse(agentlifecycle.InvalidCode, "The project id is invalid.")
	}
	if _, err := q.Exec(ctx, fmt.Sprintf(`
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, technical_owner_id)
SELECT $1, application.id,
       (SELECT version.author_id FROM %[1]s.application_versions AS version
        WHERE version.application_id = application.id AND version.author_id <> '00000000-0000-0000-0000-000000000000'::uuid
        ORDER BY version.created_at, version.id LIMIT 1)
FROM %[1]s.applications AS application
WHERE application.id = $2
  AND COALESCE(application.meta->>'system', '') = ''
ON CONFLICT (tenant_project_id, application_id) DO NOTHING`, schema), projectID, applicationID); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
			return agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The agent does not exist.")
		}
		return fmt.Errorf("agent lifecycle: create the registry row: %w", err)
	}
	return nil
}

// readRegistry reads the row, creating it first when it is missing; lock
// takes the row lock.
func readRegistry(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, applicationID objectids.ApplicationID, lock bool) (agentlifecycle.Registry, error) {
	if err := ensureRegistry(ctx, q, projectID, applicationID); err != nil {
		return agentlifecycle.Registry{}, err
	}
	statement := `SELECT ` + registryColumns + ` FROM elitea_lifecycle.agent_registry
WHERE tenant_project_id = $1 AND application_id = $2`
	if lock {
		statement += ` FOR UPDATE`
	}
	registry, err := scanRegistry(q.QueryRow(ctx, statement, projectID, applicationID))
	if errors.Is(err, pgx.ErrNoRows) {
		return agentlifecycle.Registry{}, agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The agent does not exist.")
	}
	if err != nil {
		return agentlifecycle.Registry{}, fmt.Errorf("agent lifecycle: read the registry row: %w", err)
	}
	return registry, nil
}

// EnsureRegistryTx creates the registry row of a new application in the
// application save's transaction (tier low, the default of a new agent).
// A database without the registry table (a schema older than shared 0204)
// skips it: the first read creates the row.
func EnsureRegistryTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID, ownerID objectids.UserID) error {
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		return fmt.Errorf("agent lifecycle: create the registry row: %w", err)
	}
	_, err = savepoint.Exec(ctx, `
INSERT INTO elitea_lifecycle.agent_registry (tenant_project_id, application_id, technical_owner_id, business_owner_id)
VALUES ($1, $2, $3, $3)
ON CONFLICT (tenant_project_id, application_id) DO NOTHING`, projectID, applicationID, nullableID(ownerID))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000") {
		return savepoint.Rollback(ctx)
	}
	if err != nil {
		_ = savepoint.Rollback(ctx)
		return fmt.Errorf("agent lifecycle: create the registry row: %w", err)
	}
	return savepoint.Commit(ctx)
}

// currentPolicy reads the tier table through q: the caller's transaction
// when it holds one (never the pool inside a transaction: see PolicySource).
func (s *AgentLifecycle) currentPolicy(ctx context.Context, q lifecycleQuerier) (agentlifecycle.Policy, error) {
	policy, err := s.policy(ctx, func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return q.Query(ctx, sql, args...)
	})
	if err != nil {
		return agentlifecycle.Policy{}, fmt.Errorf("agent lifecycle: read the tier table: %w", err)
	}
	return policy, nil
}

// event builds one audit event of this package.
func lifecycleEvent(projectID objectids.ProjectID, action string, actorID objectids.UserID, resourceType, resourceID string, reasons ...string) securityaudit.SecurityEvent {
	principal := "system:agent_lifecycle"
	if actorID.Valid() {
		principal = userref.Ref(actorID)
	}
	if reasons == nil {
		reasons = []string{}
	}
	return securityaudit.SecurityEvent{
		Type: securityaudit.TypeAgentLifecycle, Action: action,
		Reasons: reasons, PrincipalRef: principal, ResourceType: resourceType, ResourceID: resourceID,
	}.InProject(uuid.UUID(projectID))
}

func agentRef(applicationID objectids.ApplicationID) string {
	return applicationID.String()
}

func changeRef(applicationID objectids.ApplicationID, changeID objectids.ObjectID) string {
	return applicationID.String() + ":" + changeID.String()
}

func (s *AgentLifecycle) append(ctx context.Context, tx pgx.Tx, event securityaudit.SecurityEvent) error {
	if err := s.audit.Append(ctx, tx, event); err != nil {
		return fmt.Errorf("agent lifecycle: append the audit event %s: %w", event.Action, err)
	}
	return nil
}

func (s *AgentLifecycle) inTx(ctx context.Context, fn func(pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("agent lifecycle: begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("agent lifecycle: commit: %w", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Registry (decision 1)

// Registry reads an agent's registry record, creating it when missing, with
// the agent's name and its active agent suspension.
func (s *AgentLifecycle) Registry(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (agentlifecycle.Registry, error) {
	registry, err := readRegistry(ctx, s.pool, projectID, applicationID, false)
	if err != nil {
		return agentlifecycle.Registry{}, err
	}
	s.decorate(ctx, []*agentlifecycle.Registry{&registry})
	return registry, nil
}

// decorate adds the application names and active agent suspensions. A
// failure leaves the fields empty: they are display fields.
func (s *AgentLifecycle) decorate(ctx context.Context, rows []*agentlifecycle.Registry) {
	byProject := map[objectids.ProjectID][]objectids.ApplicationID{}
	for _, row := range rows {
		byProject[row.ProjectID] = append(byProject[row.ProjectID], row.ApplicationID)
	}
	type agentKey struct {
		project     objectids.ProjectID
		application objectids.ApplicationID
	}
	names := map[agentKey]string{}
	for projectID, ids := range byProject {
		schema, err := tenantschema.Quote(projectID.String())
		if err != nil {
			continue
		}
		result, err := s.pool.Query(ctx, fmt.Sprintf(`SELECT id, name FROM %s.applications WHERE id = ANY($1)`, schema), ids)
		if err != nil {
			continue
		}
		for result.Next() {
			var (
				id   objectids.ApplicationID
				name string
			)
			if result.Scan(&id, &name) == nil {
				names[agentKey{projectID, id}] = name
			}
		}
		result.Close()
	}
	suspensions := map[agentKey]objectids.ObjectID{}
	if result, err := s.pool.Query(ctx, `
SELECT id, project_id, scope_key::uuid FROM elitea_runtime.execution_suspensions
WHERE scope = 'agent' AND resumed_at IS NULL AND project_id IS NOT NULL
  AND scope_key ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'`); err == nil {
		for result.Next() {
			var id objectids.ObjectID
			var projectID objectids.ProjectID
			var applicationID objectids.ApplicationID
			if result.Scan(&id, &projectID, &applicationID) == nil {
				suspensions[agentKey{projectID, applicationID}] = id
			}
		}
		result.Close()
	}
	for _, row := range rows {
		key := agentKey{row.ProjectID, row.ApplicationID}
		row.ApplicationName = names[key]
		row.SuspensionID = suspensions[key]
	}
}

// RegistryActor is the caller of a registry edit.
type RegistryActor struct {
	UserID     objectids.UserID
	Governance bool
}

// UpdateRegistry edits the registry record. Any edit needs an owner or the
// governance role (an agent with no owner yet accepts any caller the route
// admitted); a tier move follows agentlifecycle.CheckTierChange, is
// audited as agent.registry.tier_changed and moves the certification to the
// new tier's cadence (applyTierCadence).
func (s *AgentLifecycle) UpdateRegistry(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, actor RegistryActor, update agentlifecycle.RegistryUpdate) (agentlifecycle.Registry, error) {
	if update.DataClasses != nil {
		classes, err := agentlifecycle.NormalizeDataClasses(*update.DataClasses)
		if err != nil {
			return agentlifecycle.Registry{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, err.Error())
		}
		update.DataClasses = &classes
	}
	for _, text := range []*string{update.IntendedUse, update.OutOfScopeUse} {
		if text != nil && !agentlifecycle.TextWithin(*text, agentlifecycle.MaxUseText) {
			return agentlifecycle.Registry{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
				fmt.Sprintf("intended_use and out_of_scope_use are at most %d characters.", agentlifecycle.MaxUseText))
		}
	}
	for _, owner := range []*objectids.UserID{update.BusinessOwnerID, update.TechnicalOwnerID} {
		if owner != nil {
			return agentlifecycle.Registry{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "An owner id is a user id, or 0 to clear it.")
		}
	}
	var (
		updated agentlifecycle.Registry
		resumed []objectids.ObjectID
	)
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		current, err := readRegistry(ctx, tx, projectID, applicationID, true)
		if err != nil {
			return err
		}
		ownerless := current.BusinessOwnerID.IsZero() && current.TechnicalOwnerID.IsZero()
		isOwner := ownerless || current.IsOwner(actor.UserID)
		if !isOwner && !actor.Governance {
			return agentlifecycle.Refuse(agentlifecycle.OwnerRequiredCode,
				"Only an owner of the agent or a governance role holder can edit its registry record.")
		}
		tier := current.Tier
		if update.Tier != nil {
			if err := agentlifecycle.CheckTierChange(agentlifecycle.TierChange{
				From: current.Tier, To: *update.Tier,
				CallerIsOwner: current.IsOwner(actor.UserID) || ownerless, CallerGovernance: actor.Governance,
			}); err != nil {
				return err
			}
			tier = *update.Tier
		}
		if err := ownersExist(ctx, tx, update.BusinessOwnerID, update.TechnicalOwnerID); err != nil {
			return err
		}
		pick := func(value *objectids.UserID, fallback objectids.UserID) any {
			if value == nil {
				return nullableID(fallback)
			}
			return nullableID(*value)
		}
		text := func(value *string, fallback string) string {
			if value == nil {
				return fallback
			}
			return strings.TrimSpace(*value)
		}
		classes := current.DataClasses
		if update.DataClasses != nil {
			classes = *update.DataClasses
		}
		override := current.CircuitBreaker
		if update.CircuitBreaker != nil {
			encoded, err := checkBreakerOverride(ctx, s.pool, tier, update.CircuitBreaker)
			if err != nil {
				return err
			}
			override = encoded
		}
		if len(override) == 0 {
			override = []byte("{}")
		}
		updated, err = scanRegistry(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET business_owner_id = $3, technical_owner_id = $4, risk_tier = $5, intended_use = $6,
    out_of_scope_use = $7, data_classes = $8::text[], circuit_breaker = $9::jsonb, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2
RETURNING `+registryColumns,
			projectID, applicationID, pick(update.BusinessOwnerID, current.BusinessOwnerID),
			pick(update.TechnicalOwnerID, current.TechnicalOwnerID), string(tier),
			text(update.IntendedUse, current.IntendedUse), text(update.OutOfScopeUse, current.OutOfScopeUse), classes,
			override))
		if err != nil {
			return fmt.Errorf("agent lifecycle: update the registry row: %w", err)
		}
		if update.CircuitBreaker != nil && !jsonEqual(current.CircuitBreaker, updated.CircuitBreaker) {
			if err := s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionRegistryBreakerOverride, actor.UserID,
				"agent", agentRef(applicationID), breakerOverrideReasons(updated.CircuitBreaker)...)); err != nil {
				return err
			}
		}
		if tier != current.Tier {
			if err := s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionRegistryTierChanged, actor.UserID,
				"agent", agentRef(applicationID), "from:"+string(current.Tier), "to:"+string(tier))); err != nil {
				return err
			}
			resumed, err = s.applyTierCadence(ctx, tx, &updated, actor.UserID)
			return err
		}
		return nil
	})
	if err != nil {
		return agentlifecycle.Registry{}, err
	}
	if s.suspensionResumed != nil {
		for _, id := range resumed {
			s.suspensionResumed(id)
		}
	}
	s.decorate(ctx, []*agentlifecycle.Registry{&updated})
	return updated, nil
}

// RaiseNewAgentTierTx sets the risk tier of an agent the same transaction
// created, to the tier its importer chose (the team import's setup step). It
// follows the rule of UpdateRegistry for a raise: the importer owns the new
// agent, so CheckTierChange admits it, and the move is audited as
// agent.registry.tier_changed. A new agent has no certification, so there is
// no cadence to move. The tier of a new agent is low; a lower or equal tier is
// a no-op. A database without the registry table is left as it is: the first
// read creates the row at low.
func (s *AgentLifecycle) RaiseNewAgentTierTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID, actor objectids.UserID, tier agentlifecycle.Tier) error {
	if err := agentlifecycle.CheckTierChange(agentlifecycle.TierChange{
		From: agentlifecycle.TierLow, To: tier, CallerIsOwner: true,
	}); err != nil {
		return err
	}
	if tier == agentlifecycle.TierLow {
		return nil
	}
	if err := EnsureRegistryTx(ctx, tx, projectID, applicationID, actor); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry SET risk_tier = $3, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2 AND risk_tier = 'low'`, projectID, applicationID, string(tier))
	if err != nil {
		return fmt.Errorf("agent lifecycle: set the tier of a new agent: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The agent does not exist.")
	}
	return s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionRegistryTierChanged, actor,
		"agent", agentRef(applicationID), "from:low", "to:"+string(tier)))
}

// applyTierCadence moves a certification to its new tier's cadence, in the
// tier change's transaction: recertify_by becomes certified_at plus the
// cadence, NULL when the tier has none. A due, lapsed or suspended agent
// whose new tier has no cadence has nothing left to lapse: it returns to
// certified with no deadline and its certification suspension is resumed,
// each audited. Otherwise a lowered tier could leave an agent suspended
// with no recertification to clear it. It answers the resumed suspensions.
func (s *AgentLifecycle) applyTierCadence(ctx context.Context, tx pgx.Tx, registry *agentlifecycle.Registry, actorID objectids.UserID) ([]objectids.ObjectID, error) {
	if registry.State == agentlifecycle.StateUncertified || registry.CertifiedAt == nil {
		return nil, nil
	}
	policy, err := s.currentPolicy(ctx, tx)
	if err != nil {
		return nil, err
	}
	deadline := policy.Requirement(registry.Tier).RecertifyBy(*registry.CertifiedAt)
	projectID, applicationID := registry.ProjectID, registry.ApplicationID
	if deadline != nil || !registry.State.AwaitsRecertification() {
		moved, err := scanRegistry(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.agent_registry SET recertify_by = $3, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2
RETURNING `+registryColumns, projectID, applicationID, deadline))
		if err != nil {
			return nil, fmt.Errorf("agent lifecycle: move the recertification deadline: %w", err)
		}
		*registry = moved
		return nil, nil
	}
	from := registry.State
	moved, err := scanRegistry(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET certification_state = 'certified', recertify_by = NULL, state_reason = $3,
    state_changed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2
RETURNING `+registryColumns, projectID, applicationID, agentlifecycle.ReasonTierWithoutCadence))
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: certify the agent at a tier without cadence: %w", err)
	}
	*registry = moved
	if err := s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionCertificationCert, actorID,
		"agent", agentRef(applicationID), agentlifecycle.ReasonTierWithoutCadence, "from:"+string(from),
		"tier:"+string(registry.Tier))); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
UPDATE elitea_runtime.execution_suspensions
SET resumed_at = greatest(clock_timestamp(), created_at), resumed_by = $3, resume_reason = $4
WHERE scope = 'agent' AND project_id = $1 AND scope_key = $2 AND source = 'certification' AND resumed_at IS NULL
RETURNING id`, projectID, agentRef(applicationID), actorID,
		"The agent's tier ("+string(registry.Tier)+") has no recertification cadence.")
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: resume the certification suspension: %w", err)
	}
	var resumed []objectids.ObjectID
	for rows.Next() {
		var id objectids.ObjectID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		resumed = append(resumed, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("agent lifecycle: resume the certification suspension: %w", err)
	}
	signalSuspensionEnds(ctx, tx, resumed, actorID)
	for _, id := range resumed {
		if err := s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionCertificationCert, actorID,
			"agent", agentRef(applicationID), agentlifecycle.ReasonTierWithoutCadence,
			"suspension_resumed:"+id.String())); err != nil {
			return nil, err
		}
	}
	return resumed, nil
}

// ownersExist refuses an owner id that names no user.
func ownersExist(ctx context.Context, tx pgx.Tx, owners ...*objectids.UserID) error {
	for _, owner := range owners {
		if owner == nil || owner.IsZero() {
			continue
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM public.auth_core__user WHERE id = $1)`, *owner).Scan(&exists); err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42P01" {
				return nil // no user table to check against (a bare test schema)
			}
			return fmt.Errorf("agent lifecycle: read the owner: %w", err)
		}
		if !exists {
			return agentlifecycle.Refuse(agentlifecycle.InvalidCode, fmt.Sprintf("User %s does not exist.", *owner))
		}
	}
	return nil
}

// MarkDue sets a certified agent to due, for an external tool (ADR-0040
// "Delegated outside the platform"). A due, lapsed or suspended agent is
// left as it is; an uncertified agent is refused.
func (s *AgentLifecycle) MarkDue(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, actorID objectids.UserID, reason string) (agentlifecycle.Registry, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || !agentlifecycle.TextWithin(reason, agentlifecycle.MaxReason) {
		return agentlifecycle.Registry{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			fmt.Sprintf("A reason of 1 to %d characters is required.", agentlifecycle.MaxReason))
	}
	var updated agentlifecycle.Registry
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		current, err := readRegistry(ctx, tx, projectID, applicationID, true)
		if err != nil {
			return err
		}
		switch current.State {
		case agentlifecycle.StateUncertified:
			return agentlifecycle.Refuse(agentlifecycle.NotReleasedCode, "The agent is not certified, so it cannot become due.")
		case agentlifecycle.StateCertified:
		default:
			updated = current
			return nil
		}
		updated, err = scanRegistry(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET certification_state = 'due', state_reason = $3, state_changed_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2
RETURNING `+registryColumns, projectID, applicationID, reason))
		if err != nil {
			return fmt.Errorf("agent lifecycle: mark the agent due: %w", err)
		}
		return s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionCertificationDue, actorID,
			"agent", agentRef(applicationID), agentlifecycle.ReasonExternal))
	})
	if err != nil {
		return agentlifecycle.Registry{}, err
	}
	s.decorate(ctx, []*agentlifecycle.Registry{&updated})
	return updated, nil
}

// ListRegistry is the cross-project registry view (admin console).
func (s *AgentLifecycle) ListRegistry(ctx context.Context, filter agentlifecycle.RegistryFilter) ([]agentlifecycle.Registry, int, error) {
	limit := filter.Limit
	if limit <= 0 || limit > agentlifecycle.MaxRegistryExportRows {
		limit = agentlifecycle.MaxRegistryListRows
	}
	offset := max(filter.Offset, 0)
	rows, err := s.pool.Query(ctx, `
SELECT `+registryColumns+`, count(*) OVER ()
FROM elitea_lifecycle.agent_registry
WHERE ($1 = '' OR risk_tier = $1)
  AND ($2 = '' OR certification_state = $2)
  AND ($3::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR business_owner_id = $3 OR technical_owner_id = $3)
  AND ($4::uuid IS NULL OR tenant_project_id = $4)
ORDER BY tenant_project_id, application_id
LIMIT $5 OFFSET $6`, string(filter.Tier), string(filter.State), filter.OwnerID, nullableID(filter.ProjectID), limit, offset)
	if err != nil {
		return nil, 0, fmt.Errorf("agent lifecycle: list the registry: %w", err)
	}
	defer rows.Close()
	var (
		out   []agentlifecycle.Registry
		total int
	)
	for rows.Next() {
		var (
			r           agentlifecycle.Registry
			tier, state string
			classes     []string
		)
		if err := rows.Scan(&r.ProjectID, &r.ApplicationID, &r.BusinessOwnerID, &r.TechnicalOwnerID, &tier,
			&r.IntendedUse, &r.OutOfScopeUse, &classes, &state, &r.CertifiedReleaseID, &r.CertifiedAt,
			&r.RecertifyBy, &r.StateReason, &r.StateChangedAt, &r.CreatedAt, &r.UpdatedAt, &r.CircuitBreaker, &total); err != nil {
			return nil, 0, fmt.Errorf("agent lifecycle: scan the registry: %w", err)
		}
		if classes == nil {
			classes = []string{}
		}
		r.Tier, r.State, r.DataClasses = agentlifecycle.Tier(tier), agentlifecycle.CertificationState(state), classes
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("agent lifecycle: list the registry: %w", err)
	}
	rows.Close()
	pointers := make([]*agentlifecycle.Registry, len(out))
	for i := range out {
		pointers[i] = &out[i]
	}
	s.decorate(ctx, pointers)
	if out == nil {
		out = []agentlifecycle.Registry{}
		if offset > 0 {
			// The window is past the end: count without it.
			if err := s.pool.QueryRow(ctx, `
SELECT count(*) FROM elitea_lifecycle.agent_registry
WHERE ($1 = '' OR risk_tier = $1) AND ($2 = '' OR certification_state = $2)
  AND ($3::uuid = '00000000-0000-0000-0000-000000000000'::uuid OR business_owner_id = $3 OR technical_owner_id = $3)
  AND ($4::uuid IS NULL OR tenant_project_id = $4)`,
				string(filter.Tier), string(filter.State), filter.OwnerID, nullableID(filter.ProjectID)).Scan(&total); err != nil {
				return nil, 0, fmt.Errorf("agent lifecycle: count the registry: %w", err)
			}
		}
	}
	return out, total, nil
}

// ---------------------------------------------------------------------------
// Direct publish (decision 3, tiers that need no approval)

// CheckDirectPublish refuses a direct publish of an agent whose tier needs
// an approved change request.
func (s *AgentLifecycle) CheckDirectPublish(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) error {
	registry, err := readRegistry(ctx, s.pool, projectID, applicationID, false)
	if err != nil {
		return err
	}
	return s.directPublishAllowed(ctx, s.pool, registry)
}

func (s *AgentLifecycle) directPublishAllowed(ctx context.Context, q lifecycleQuerier, registry agentlifecycle.Registry) error {
	policy, err := s.currentPolicy(ctx, q)
	if err != nil {
		return err
	}
	requirement := policy.Requirement(registry.Tier)
	if !requirement.RequiresApproval() {
		return nil
	}
	return agentlifecycle.RefuseWith(agentlifecycle.ChangeRequiredCode,
		fmt.Sprintf("This agent is %s risk. Its release needs a change request with %d approval(s).",
			registry.Tier, requirement.Approvals),
		map[string]any{"risk_tier": string(registry.Tier), "required_approvals": requirement.Approvals})
}

// LockRegistryTx takes the registry row's lock, creating the row when it
// is missing, in the direct publish's transaction. It is that
// transaction's first statement (the lock order above).
func (s *AgentLifecycle) LockRegistryTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID) error {
	_, err := readRegistry(ctx, tx, projectID, applicationID, true)
	return err
}

// RecordDirectPublishTx checks the tier under the registry row's lock and
// records the self-approved change request of a direct publish, in the
// publish transaction.
func (s *AgentLifecycle) RecordDirectPublishTx(ctx context.Context, tx pgx.Tx, publish agentlifecycle.DirectPublish) error {
	registry, err := readRegistry(ctx, tx, publish.ProjectID, publish.ApplicationID, true)
	if err != nil {
		return err
	}
	if err := s.directPublishAllowed(ctx, tx, registry); err != nil {
		return err
	}
	if !publish.ReleaseID.Valid() {
		// The deployment records no releases: there is nothing to link.
		return nil
	}
	var changeID objectids.ObjectID
	if err := tx.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.change_requests
    (tenant_project_id, application_id, kind, state, risk_tier, candidate_version_id, version_name,
     category, summary, proposed_by, self_approved, release_id, decided_by, decided_at, submitted_at, published_at)
VALUES ($1, $2, 'release', 'published', $3, $4, $5, $6, $7, $8, true, $9, $8, clock_timestamp(),
        clock_timestamp(), clock_timestamp())
RETURNING id`,
		publish.ProjectID, publish.ApplicationID, string(registry.Tier), publish.SourceVersionID,
		clampText(publish.VersionName, agentlifecycle.MaxVersionName), clampText(publish.Category, agentlifecycle.MaxCategory),
		"Direct publish of "+string(registry.Tier)+"-tier agent (no approval required).",
		nullableID(publish.ActorID), publish.ReleaseID).Scan(&changeID); err != nil {
		return fmt.Errorf("agent lifecycle: record the direct publish: %w", err)
	}
	return s.append(ctx, tx, lifecycleEvent(publish.ProjectID, agentlifecycle.ActionChangePublished, publish.ActorID,
		"agent_change_request", changeRef(publish.ApplicationID, changeID), "self_approved", "tier:"+string(registry.Tier)))
}

func clampText(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}

// ---------------------------------------------------------------------------
// Change requests (decision 3)

const changeRequestColumns = `id, tenant_project_id, application_id, kind, state, risk_tier,
       COALESCE(candidate_version_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(candidate_revision_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(version_name, ''),
       category, summary, COALESCE(proposed_by, '00000000-0000-0000-0000-000000000000'::uuid), self_approved, required_approvals,
       required_governance_approvals, COALESCE(gate_id, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(override_reason, ''),
       COALESCE(overridden_by, '00000000-0000-0000-0000-000000000000'::uuid), overridden_at, COALESCE(current_release_id, '00000000-0000-0000-0000-000000000000'::uuid),
       COALESCE(release_id, '00000000-0000-0000-0000-000000000000'::uuid),
       COALESCE(decided_by, '00000000-0000-0000-0000-000000000000'::uuid), decided_at, decision_reason, created_at, submitted_at, published_at`

func scanChangeRequest(row pgx.Row) (agentlifecycle.ChangeRequest, error) {
	var (
		c                 agentlifecycle.ChangeRequest
		kind, state, tier string
	)
	if err := row.Scan(&c.ID, &c.ProjectID, &c.ApplicationID, &kind, &state, &tier, &c.CandidateVersionID,
		&c.CandidateRevisionID, &c.VersionName, &c.Category, &c.Summary, &c.ProposedBy, &c.SelfApproved,
		&c.RequiredApprovals, &c.RequiredGovernanceApprovals, &c.GateID, &c.OverrideReason, &c.OverriddenBy,
		&c.OverriddenAt, &c.CurrentReleaseID, &c.ReleaseID, &c.DecidedBy, &c.DecidedAt, &c.DecisionReason,
		&c.CreatedAt, &c.SubmittedAt, &c.PublishedAt); err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	c.Kind, c.State, c.Tier = agentlifecycle.ChangeKind(kind), agentlifecycle.ChangeState(state), agentlifecycle.Tier(tier)
	return c, nil
}

func readChangeRequest(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID, lock bool) (agentlifecycle.ChangeRequest, error) {
	statement := `SELECT ` + changeRequestColumns + ` FROM elitea_lifecycle.change_requests
WHERE tenant_project_id = $1 AND application_id = $2 AND id = $3`
	if lock {
		statement += ` FOR UPDATE`
	}
	change, err := scanChangeRequest(q.QueryRow(ctx, statement, projectID, applicationID, changeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The change request is not a change request of this agent.")
	}
	if err != nil {
		return agentlifecycle.ChangeRequest{}, fmt.Errorf("agent lifecycle: read the change request: %w", err)
	}
	approvals, err := readApprovals(ctx, q, changeID)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	change.Approvals = approvals
	return change, nil
}

func readApprovals(ctx context.Context, q lifecycleQuerier, changeID objectids.ObjectID) ([]agentlifecycle.RecordedApproval, error) {
	rows, err := q.Query(ctx, `
SELECT approver_id, holds_governance_role, note, created_at
FROM elitea_lifecycle.change_request_approvals WHERE change_request_id = $1 ORDER BY seq`, changeID)
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: read the approvals: %w", err)
	}
	defer rows.Close()
	approvals := []agentlifecycle.RecordedApproval{}
	for rows.Next() {
		var approval agentlifecycle.RecordedApproval
		if err := rows.Scan(&approval.ApproverID, &approval.Governance, &approval.Note, &approval.CreatedAt); err != nil {
			return nil, fmt.Errorf("agent lifecycle: scan an approval: %w", err)
		}
		approvals = append(approvals, approval)
	}
	return approvals, rows.Err()
}

// GetChangeRequest reads one change request with its approvals.
func (s *AgentLifecycle) GetChangeRequest(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID) (agentlifecycle.ChangeRequest, error) {
	return readChangeRequest(ctx, s.pool, projectID, applicationID, changeID, false)
}

// ListChangeRequests lists an agent's change requests, newest first.
func (s *AgentLifecycle) ListChangeRequests(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]agentlifecycle.ChangeRequest, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+changeRequestColumns+` FROM elitea_lifecycle.change_requests
WHERE tenant_project_id = $1 AND application_id = $2 ORDER BY seq DESC LIMIT $3`,
		projectID, applicationID, agentlifecycle.MaxRegistryListRows)
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: list the change requests: %w", err)
	}
	defer rows.Close()
	out := []agentlifecycle.ChangeRequest{}
	for rows.Next() {
		change, err := scanChangeRequest(rows)
		if err != nil {
			return nil, fmt.Errorf("agent lifecycle: scan a change request: %w", err)
		}
		out = append(out, change)
	}
	return out, rows.Err()
}

var versionNamePattern = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// headRelease is the agent's published release, the zero id when none.
func headRelease(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (objectids.ReleaseID, objectids.ApplicationVersionID, error) {
	var releaseID objectids.ReleaseID
	var versionID objectids.ApplicationVersionID
	err := q.QueryRow(ctx, `
SELECT h.release_id, r.application_version_id
FROM elitea_lifecycle.application_release_heads AS h
JOIN elitea_lifecycle.application_releases AS r ON r.id = h.release_id
WHERE h.tenant_project_id = $1 AND h.application_id = $2`, projectID, applicationID).Scan(&releaseID, &versionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ReleaseID{}, objectids.ApplicationVersionID{}, nil
	}
	if err != nil {
		return objectids.ReleaseID{}, objectids.ApplicationVersionID{}, fmt.Errorf("agent lifecycle: read the published release: %w", err)
	}
	return releaseID, versionID, nil
}

// candidateVersion reads the application and status of a version.
func candidateVersion(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID) (objectids.ApplicationID, string, error) {
	schema, err := tenantschema.Quote(projectID.String())
	if err != nil {
		return objectids.ApplicationID{}, "", agentlifecycle.Refuse(agentlifecycle.InvalidCode, "The project id is invalid.")
	}
	var (
		applicationID objectids.ApplicationID
		status        string
	)
	err = q.QueryRow(ctx, fmt.Sprintf(`SELECT application_id, COALESCE(status, '') FROM %s.application_versions WHERE id = $1`, schema),
		versionID).Scan(&applicationID, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ApplicationID{}, "", agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The version is not a version of this agent.")
	}
	if err != nil {
		return objectids.ApplicationID{}, "", fmt.Errorf("agent lifecycle: read the candidate version: %w", err)
	}
	return applicationID, status, nil
}

// latestRevision is the newest draft revision of a version, the zero id when none.
func latestRevision(ctx context.Context, q lifecycleQuerier, projectID objectids.ProjectID, versionID objectids.ApplicationVersionID) (objectids.ObjectID, error) {
	var id objectids.ObjectID
	err := q.QueryRow(ctx, `
SELECT id FROM elitea_lifecycle.version_revisions
WHERE tenant_project_id = $1 AND application_version_id = $2
ORDER BY seq DESC LIMIT 1`, projectID, versionID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ObjectID{}, nil
	}
	if err != nil {
		return objectids.ObjectID{}, fmt.Errorf("agent lifecycle: read the candidate revision: %w", err)
	}
	return id, nil
}

// CreateChangeRequest creates a draft. A release request names a draft
// version and the name it is published under; a recertification request
// certifies the agent's published release again.
func (s *AgentLifecycle) CreateChangeRequest(ctx context.Context, request agentlifecycle.NewChangeRequest) (agentlifecycle.ChangeRequest, error) {
	request.Summary = strings.TrimSpace(request.Summary)
	request.VersionName = strings.TrimSpace(request.VersionName)
	if !request.ProposedBy.Valid() {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "A change request needs a signed-in user.")
	}
	if request.Summary == "" || !agentlifecycle.TextWithin(request.Summary, agentlifecycle.MaxSummary) {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			fmt.Sprintf("A summary of 1 to %d characters is required.", agentlifecycle.MaxSummary))
	}
	switch request.Kind {
	case agentlifecycle.KindRelease:
		if !request.CandidateVersionID.Valid() || request.VersionName == "" ||
			len(request.VersionName) > agentlifecycle.MaxVersionName || !versionNamePattern.MatchString(request.VersionName) {
			return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
				"A release change request needs version_id and a version_name of letters, digits, '.', '_' and '-'.")
		}
		if !agentlifecycle.TextWithin(request.Category, agentlifecycle.MaxCategory) {
			return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "The category is too long.")
		}
	case agentlifecycle.KindRecertification:
		request.CandidateVersionID, request.VersionName, request.Category = objectids.ApplicationVersionID{}, "", ""
	default:
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "kind must be release or recertification.")
	}
	var created agentlifecycle.ChangeRequest
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		registry, err := readRegistry(ctx, tx, request.ProjectID, request.ApplicationID, true)
		if err != nil {
			return err
		}
		policy, err := s.currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		requirement := changeRequirement(policy, registry, request.Kind)
		if !requirement.RequiresApproval() {
			return agentlifecycle.RefuseWith(agentlifecycle.ChangeNotRequiredCode,
				fmt.Sprintf("A %s-tier agent needs no approval. Publish it directly.", registry.Tier),
				map[string]any{"risk_tier": string(registry.Tier)})
		}
		var candidateVersionID objectids.ApplicationVersionID
		var currentReleaseID objectids.ReleaseID
		head, headVersion, err := headRelease(ctx, tx, request.ProjectID, request.ApplicationID)
		if err != nil {
			return err
		}
		if request.Kind == agentlifecycle.KindRelease {
			applicationID, status, err := candidateVersion(ctx, tx, request.ProjectID, request.CandidateVersionID)
			if err != nil {
				return err
			}
			if applicationID != request.ApplicationID {
				return agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The version is not a version of this agent.")
			}
			if status == "published" || status == "embedded" {
				return agentlifecycle.Refuse(agentlifecycle.InvalidCode, "The version is already published. Choose a draft version.")
			}
			candidateVersionID = request.CandidateVersionID
		} else {
			if !head.Valid() {
				return agentlifecycle.Refuse(agentlifecycle.NotReleasedCode,
					"The agent has no published release to recertify. Publish it through a release change request.")
			}
			candidateVersionID = headVersion
		}
		currentReleaseID = head
		created, err = scanChangeRequest(tx.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.change_requests
    (tenant_project_id, application_id, kind, state, risk_tier, candidate_version_id, version_name,
     category, summary, proposed_by, required_approvals, required_governance_approvals, current_release_id)
VALUES ($1, $2, $3, 'draft', $4, $5, NULLIF($6, ''), $7, $8, $9, $10, $11, $12)
RETURNING `+changeRequestColumns,
			request.ProjectID, request.ApplicationID, string(request.Kind), string(registry.Tier),
			nullableID(candidateVersionID), request.VersionName, request.Category, request.Summary,
			request.ProposedBy, requirement.Approvals, requirement.GovernanceApprovals, nullableID(currentReleaseID)))
		if isUniqueViolation(err, "change_requests_one_open") {
			return agentlifecycle.Refuse(agentlifecycle.OpenChangeCode,
				"The agent already has an open change request. Withdraw it or finish it first.")
		}
		if err != nil {
			return fmt.Errorf("agent lifecycle: create the change request: %w", err)
		}
		created.Approvals = []agentlifecycle.RecordedApproval{}
		return nil
	})
	return created, err
}

// changeRequirement is what a change request of kind asks at the agent's
// live tier. A recertification of a due, lapsed or suspended agent is
// always possible, whatever the tier: it asks at least one approval.
func changeRequirement(policy agentlifecycle.Policy, registry agentlifecycle.Registry, kind agentlifecycle.ChangeKind) agentlifecycle.Requirement {
	requirement := policy.Requirement(registry.Tier)
	if kind == agentlifecycle.KindRecertification && registry.State.AwaitsRecertification() {
		return requirement.RecertificationRequirement()
	}
	return requirement
}

func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

// SubmitChangeRequest submits the proposer's draft: the publish checks run
// on a release candidate, the release gate starts, and the requirement of
// the agent's tier is recorded.
//
// The candidate is pinned before anything runs: its draft revision and its
// candidate digest (definition and attachments), and, for a
// recertification, the version of the release published now. The publish
// checks and the gate then run outside the transaction; inside it the
// revision, the digest and the published release are read again, and any
// change answers change_request_stale without moving to submitted. A gate
// started for a candidate that went stale is not attached: it settles on
// the gate routine's next pass and nothing reads it.
func (s *AgentLifecycle) SubmitChangeRequest(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID, actorID objectids.UserID) (agentlifecycle.ChangeRequest, error) {
	draft, err := readChangeRequest(ctx, s.pool, projectID, applicationID, changeID, false)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	if draft.State != agentlifecycle.ChangeDraft {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.StateConflictCode, "Only a draft change request can be submitted.")
	}
	if actorID != draft.ProposedBy {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.ProposerOnlyCode, "Only the author of a change request can submit it.")
	}
	head, headVersion, err := headRelease(ctx, s.pool, projectID, applicationID)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	candidateVersionID := draft.CandidateVersionID
	if draft.Kind == agentlifecycle.KindRecertification {
		// The release published now, not the one at create time: a publish
		// or a rollback in between moved it.
		if !head.Valid() {
			return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.NotReleasedCode, "The agent has no published release to recertify.")
		}
		candidateVersionID = headVersion
	}
	revision, err := latestRevision(ctx, s.pool, projectID, candidateVersionID)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	var digest []byte
	if err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		digest, err = s.candidateDigest(ctx, tx, projectID, applicationID, candidateVersionID)
		return err
	}); err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	if draft.Kind == agentlifecycle.KindRelease {
		if s.publisher == nil {
			return agentlifecycle.ChangeRequest{}, errors.New("agent lifecycle: no publish path is composed")
		}
		if err := s.publisher.PrecheckCandidate(ctx, agentlifecycle.PublishCandidate{
			ProjectID: projectID, ApplicationID: applicationID, VersionID: candidateVersionID,
			VersionName: draft.VersionName, Category: draft.Category, PublisherID: draft.ProposedBy,
		}); err != nil {
			return agentlifecycle.ChangeRequest{}, err
		}
	}
	// The gate's runs make their model calls for the user of ctx: the
	// proposer, who submits.
	gateID, err := s.gate.StartGate(ctx, projectID, applicationID, candidateVersionID, head)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, fmt.Errorf("agent lifecycle: start the release gate: %w", err)
	}
	var submitted agentlifecycle.ChangeRequest
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		registry, err := readRegistry(ctx, tx, projectID, applicationID, true)
		if err != nil {
			return err
		}
		current, err := readChangeRequest(ctx, tx, projectID, applicationID, changeID, true)
		if err != nil {
			return err
		}
		if !agentlifecycle.CanMove(current.State, agentlifecycle.ChangeSubmitted) {
			return agentlifecycle.Refuse(agentlifecycle.StateConflictCode, "Only a draft change request can be submitted.")
		}
		policy, err := s.currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		requirement := changeRequirement(policy, registry, current.Kind)
		if !requirement.RequiresApproval() {
			return agentlifecycle.RefuseWith(agentlifecycle.ChangeNotRequiredCode,
				fmt.Sprintf("A %s-tier agent needs no approval. Withdraw this request and publish directly.", registry.Tier),
				map[string]any{"risk_tier": string(registry.Tier)})
		}
		// What the checks and the gate saw must still be the candidate.
		stale := agentlifecycle.Refuse(agentlifecycle.StaleCode,
			"The agent changed while this change request was being submitted. Submit it again.")
		nowHead, _, err := headRelease(ctx, tx, projectID, applicationID)
		if err != nil {
			return err
		}
		if nowHead != head {
			return stale
		}
		nowRevision, err := latestRevision(ctx, tx, projectID, candidateVersionID)
		if err != nil {
			return err
		}
		if nowRevision != revision {
			return stale
		}
		nowDigest, err := s.candidateDigest(ctx, tx, projectID, applicationID, candidateVersionID)
		if err != nil {
			return err
		}
		if !bytes.Equal(nowDigest, digest) {
			return stale
		}
		submitted, err = scanChangeRequest(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.change_requests
SET state = 'submitted', submitted_at = clock_timestamp(), updated_at = clock_timestamp(), risk_tier = $4,
    required_approvals = $5, required_governance_approvals = $6, gate_id = $7, candidate_revision_id = $8,
    current_release_id = $9, candidate_version_id = $10, candidate_digest = $11
WHERE tenant_project_id = $1 AND application_id = $2 AND id = $3
RETURNING `+changeRequestColumns,
			projectID, applicationID, changeID, string(registry.Tier), requirement.Approvals,
			requirement.GovernanceApprovals, nullableID(gateID), nullableID(revision), nullableID(head),
			nullableID(candidateVersionID), digest))
		if err != nil {
			return fmt.Errorf("agent lifecycle: submit the change request: %w", err)
		}
		submitted.Approvals = current.Approvals
		reasons := []string{"kind:" + string(current.Kind), "tier:" + string(registry.Tier)}
		if gateID.Valid() {
			reasons = append(reasons, "gate:"+gateID.String())
		}
		return s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionChangeSubmitted, actorID,
			"agent_change_request", changeRef(applicationID, changeID), reasons...))
	})
	return submitted, err
}

// candidateDigest is the candidate digest of versionID in tx, nil when no
// digester is composed.
func (s *AgentLifecycle) candidateDigest(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) ([]byte, error) {
	if s.digester == nil {
		return nil, nil
	}
	digest, err := s.digester.CandidateDigestTx(ctx, tx, projectID, applicationID, versionID)
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: digest the candidate: %w", err)
	}
	return digest[:], nil
}

// Approval is one approval asked for.
type Approval struct {
	ProjectID     objectids.ProjectID
	ApplicationID objectids.ApplicationID
	ChangeID      objectids.ObjectID
	ApproverID    objectids.UserID
	// Governance is whether the approver holds the governance role in the
	// project (the handler resolves it).
	Governance bool
	Note       string
}

// ApprovalOutcome is the change request after an approval, and what the
// final approval published.
type ApprovalOutcome struct {
	Change    agentlifecycle.ChangeRequest
	Complete  bool
	Published *agentlifecycle.PublishedCandidate
}

// ApproveChangeRequest records one approval. It refuses while the release
// gate is pending or failed (not overridden), while a mandatory attestation
// is missing, when the candidate was saved again since submission, and when
// the maker-checker rule refuses the approver. The final approval publishes
// a release candidate through the publish path, or certifies the published
// release again, in the same transaction.
func (s *AgentLifecycle) ApproveChangeRequest(ctx context.Context, approval Approval) (ApprovalOutcome, error) {
	if !agentlifecycle.TextWithin(approval.Note, agentlifecycle.MaxApprovalNote) {
		return ApprovalOutcome{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			fmt.Sprintf("The note is at most %d characters.", agentlifecycle.MaxApprovalNote))
	}
	snapshot, err := readChangeRequest(ctx, s.pool, approval.ProjectID, approval.ApplicationID, approval.ChangeID, false)
	if err != nil {
		return ApprovalOutcome{}, err
	}
	if snapshot.State != agentlifecycle.ChangeSubmitted {
		return ApprovalOutcome{}, agentlifecycle.Refuse(agentlifecycle.StateConflictCode, "Only a submitted change request can be approved.")
	}
	if approval.ApproverID == snapshot.ProposedBy {
		// Refused before the gate is read: the proposer learns the rule,
		// not the gate's state.
		return ApprovalOutcome{}, agentlifecycle.Refuse(agentlifecycle.SelfApprovalCode, "The author of a change request cannot approve it.")
	}
	// The gate runs outside this service: read it before the transaction.
	// A passed gate does not fail later, and an override only releases.
	if snapshot.GateID.Valid() && snapshot.OverriddenBy.IsZero() {
		result, err := s.gate.GateResult(ctx, approval.ProjectID, snapshot.GateID)
		if err != nil {
			return ApprovalOutcome{}, fmt.Errorf("agent lifecycle: read the release gate: %w", err)
		}
		if err := agentlifecycle.CheckGate(snapshot.GateID, result, result.Overridden); err != nil {
			return ApprovalOutcome{}, err
		}
	}
	var (
		outcome ApprovalOutcome
		resumed []objectids.ObjectID
	)
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		registry, err := readRegistry(ctx, tx, approval.ProjectID, approval.ApplicationID, true)
		if err != nil {
			return err
		}
		change, err := readChangeRequest(ctx, tx, approval.ProjectID, approval.ApplicationID, approval.ChangeID, true)
		if err != nil {
			return err
		}
		if change.State != agentlifecycle.ChangeSubmitted {
			return agentlifecycle.Refuse(agentlifecycle.StateConflictCode, "Only a submitted change request can be approved.")
		}
		if err := s.checkFresh(ctx, tx, change); err != nil {
			return err
		}
		policy, err := s.currentPolicy(ctx, tx)
		if err != nil {
			return err
		}
		// The live tier and table: a tier raised after submission asks for
		// more, never less.
		requirement := policy.Requirement(registry.Tier)
		requirement.Approvals = max(requirement.Approvals, change.RequiredApprovals)
		requirement.GovernanceApprovals = max(requirement.GovernanceApprovals, change.RequiredGovernanceApprovals)
		if missing, err := s.missingAttestations(ctx, tx, change, requirement.Attestations); err != nil {
			return err
		} else if len(missing) > 0 {
			kinds := make([]string, len(missing))
			for i, kind := range missing {
				kinds[i] = string(kind)
			}
			return agentlifecycle.RefuseWith(agentlifecycle.AttestationMissingCode,
				"A mandatory attestation is missing, expired or revoked: "+strings.Join(kinds, ", ")+".",
				map[string]any{"missing": kinds})
		}
		existing := make([]agentlifecycle.Approval, len(change.Approvals))
		for i, recorded := range change.Approvals {
			existing[i] = agentlifecycle.Approval{ApproverID: recorded.ApproverID, Governance: recorded.Governance}
		}
		complete, err := agentlifecycle.EvaluateApproval(agentlifecycle.ApprovalRequest{
			Requirement: requirement, ProposerID: change.ProposedBy, ApproverID: approval.ApproverID,
			ApproverGovernance: approval.Governance, Existing: existing,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO elitea_lifecycle.change_request_approvals
    (change_request_id, proposed_by, approver_id, holds_governance_role, note)
VALUES ($1, $2, $3, $4, $5)`, change.ID, change.ProposedBy, approval.ApproverID, approval.Governance,
			strings.TrimSpace(approval.Note)); err != nil {
			return fmt.Errorf("agent lifecycle: record the approval: %w", err)
		}
		reasons := []string{"tier:" + string(registry.Tier)}
		if approval.Governance {
			reasons = append(reasons, "governance_role")
		}
		if err := s.append(ctx, tx, lifecycleEvent(approval.ProjectID, agentlifecycle.ActionChangeApproved, approval.ApproverID,
			"agent_change_request", changeRef(approval.ApplicationID, change.ID), reasons...)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.change_requests
SET required_approvals = $2, required_governance_approvals = $3, updated_at = clock_timestamp()
WHERE id = $1`, change.ID, requirement.Approvals, requirement.GovernanceApprovals); err != nil {
			return fmt.Errorf("agent lifecycle: record the requirement: %w", err)
		}
		outcome.Complete = complete
		if complete {
			resumed, err = s.finalize(ctx, tx, change, registry, requirement, approval.ApproverID, &outcome)
			if err != nil {
				return err
			}
		}
		outcome.Change, err = readChangeRequest(ctx, tx, approval.ProjectID, approval.ApplicationID, change.ID, false)
		return err
	})
	if err != nil {
		return ApprovalOutcome{}, err
	}
	if outcome.Published != nil && s.publisher != nil {
		s.publisher.AnnouncePublished(ctx, approval.ProjectID, *outcome.Published)
	}
	if s.suspensionResumed != nil {
		for _, id := range resumed {
			s.suspensionResumed(id)
		}
	}
	return outcome, nil
}

// checkFresh refuses an approval of a candidate that changed since it was
// submitted: a release candidate saved again or published meanwhile, a
// recertification whose published release moved, or a candidate whose
// digest (its definition with its toolkit, skill and sub-agent attachments
// and the configurations they pin) differs from the one taken at submit.
// The revisions see the version row only; the digest sees the attachments.
func (s *AgentLifecycle) checkFresh(ctx context.Context, tx pgx.Tx, change agentlifecycle.ChangeRequest) error {
	if change.Kind.IsMarketplace() {
		// Pinned to a listing version by id and digest, and checked against the
		// listing when the final approval enables the tools.
		return nil
	}
	if change.Kind.IsDelegation() {
		// Pinned to a grant, whose state the final approval checks.
		return nil
	}
	stale := agentlifecycle.Refuse(agentlifecycle.StaleCode,
		"The agent changed after this change request was submitted. Withdraw it and submit a new one.")
	head, _, err := headRelease(ctx, tx, change.ProjectID, change.ApplicationID)
	if err != nil {
		return err
	}
	if change.Kind == agentlifecycle.KindRecertification {
		if !head.Valid() || head != change.CurrentReleaseID {
			return stale
		}
	} else {
		revision, err := latestRevision(ctx, tx, change.ProjectID, change.CandidateVersionID)
		if err != nil {
			return err
		}
		if revision != change.CandidateRevisionID {
			return stale
		}
		_, status, err := candidateVersion(ctx, tx, change.ProjectID, change.CandidateVersionID)
		if err != nil {
			return err
		}
		if status == "published" || status == "embedded" {
			return stale
		}
	}
	var submitted []byte
	if err := tx.QueryRow(ctx, `SELECT candidate_digest FROM elitea_lifecycle.change_requests WHERE id = $1`,
		change.ID).Scan(&submitted); err != nil {
		return fmt.Errorf("agent lifecycle: read the candidate digest: %w", err)
	}
	if submitted == nil || s.digester == nil {
		// Submitted without a digester: the revisions are the only record.
		return nil
	}
	current, err := s.candidateDigest(ctx, tx, change.ProjectID, change.ApplicationID, change.CandidateVersionID)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, submitted) {
		return stale
	}
	return nil
}

// missingAttestations lists the required kinds with no valid attestation on
// the agent, or, for a recertification, on the release it certifies.
func (s *AgentLifecycle) missingAttestations(ctx context.Context, tx pgx.Tx, change agentlifecycle.ChangeRequest, required []agentlifecycle.AttestationKind) ([]agentlifecycle.AttestationKind, error) {
	if change.Kind.IsDelegation() {
		// An attestation is about a release; a delegation grant has none.
		return nil, nil
	}
	if len(required) == 0 {
		return nil, nil
	}
	releaseRef := ""
	if change.Kind == agentlifecycle.KindRecertification && change.CurrentReleaseID.Valid() {
		releaseRef = change.CurrentReleaseID.String()
	}
	rows, err := tx.Query(ctx, `
SELECT DISTINCT kind FROM elitea_lifecycle.attestations
WHERE tenant_project_id = $1 AND revoked_at IS NULL
  AND (valid_until IS NULL OR valid_until > $4)
  AND ((subject_type = 'agent' AND subject_id = $2) OR (subject_type = 'release' AND subject_id = $3 AND $3 <> ''))`,
		change.ProjectID, agentRef(change.ApplicationID), releaseRef, s.now())
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: read the attestations: %w", err)
	}
	defer rows.Close()
	var present []agentlifecycle.AttestationKind
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			return nil, fmt.Errorf("agent lifecycle: scan an attestation: %w", err)
		}
		present = append(present, agentlifecycle.AttestationKind(kind))
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return agentlifecycle.MissingAttestations(required, present), nil
}

// finalize publishes or certifies after the final approval, in tx.
func (s *AgentLifecycle) finalize(ctx context.Context, tx pgx.Tx, change agentlifecycle.ChangeRequest, registry agentlifecycle.Registry, requirement agentlifecycle.Requirement, approverID objectids.UserID, outcome *ApprovalOutcome) ([]objectids.ObjectID, error) {
	if change.Kind.IsMarketplace() {
		// A hire enables the tools of the hired agent. It publishes nothing
		// and certifies nothing (agent_lifecycle_marketplace.go).
		return nil, s.finalizeMarketplace(ctx, tx, change, approverID)
	}
	if change.Kind.IsDelegation() {
		// A delegation approves its grant. It publishes nothing and certifies
		// nothing (agent_lifecycle_delegation.go).
		return nil, s.finalizeDelegation(ctx, tx, change, approverID)
	}
	releaseID := change.CurrentReleaseID
	state := agentlifecycle.ChangeApproved
	if change.Kind == agentlifecycle.KindRelease {
		if s.publisher == nil {
			return nil, errors.New("agent lifecycle: no publish path is composed")
		}
		published, err := s.publisher.PublishCandidateTx(ctx, tx, agentlifecycle.PublishCandidate{
			ProjectID: change.ProjectID, ApplicationID: change.ApplicationID, VersionID: change.CandidateVersionID,
			VersionName: change.VersionName, Category: change.Category, PublisherID: change.ProposedBy,
			ReleaseNotes: change.Summary,
		})
		if err != nil {
			return nil, err
		}
		outcome.Published = &published
		releaseID, state = published.ReleaseID, agentlifecycle.ChangePublished
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.change_requests
SET state = $2, release_id = $3, decided_by = $4, decided_at = clock_timestamp(), updated_at = clock_timestamp(),
    published_at = CASE WHEN $2 = 'published' THEN clock_timestamp() ELSE published_at END
WHERE id = $1`, change.ID, string(state), releaseID, approverID); err != nil {
		return nil, fmt.Errorf("agent lifecycle: close the change request: %w", err)
	}
	if state == agentlifecycle.ChangePublished {
		if err := s.append(ctx, tx, lifecycleEvent(change.ProjectID, agentlifecycle.ActionChangePublished, approverID,
			"agent_change_request", changeRef(change.ApplicationID, change.ID),
			"release:"+releaseID.String(), "tier:"+string(registry.Tier))); err != nil {
			return nil, err
		}
	}
	now := s.now()
	if _, err := tx.Exec(ctx, `
UPDATE elitea_lifecycle.agent_registry
SET certification_state = 'certified', certified_release_id = $3, certified_at = $4, recertify_by = $5,
    state_reason = '', state_changed_at = clock_timestamp(), drift_checked_at = NULL, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2`,
		change.ProjectID, change.ApplicationID, releaseID, now, requirement.RecertifyBy(now)); err != nil {
		return nil, fmt.Errorf("agent lifecycle: certify the agent: %w", err)
	}
	if err := s.append(ctx, tx, lifecycleEvent(change.ProjectID, agentlifecycle.ActionCertificationCert, approverID,
		"agent", agentRef(change.ApplicationID), "release:"+releaseID.String(),
		"change_request:"+change.ID.String())); err != nil {
		return nil, err
	}
	// A recertified agent runs again: resume the suspension its lapse wrote.
	rows, err := tx.Query(ctx, `
UPDATE elitea_runtime.execution_suspensions
SET resumed_at = greatest(clock_timestamp(), created_at), resumed_by = $3, resume_reason = $4
WHERE scope = 'agent' AND project_id = $1 AND scope_key = $2 AND source = 'certification' AND resumed_at IS NULL
RETURNING id`, change.ProjectID, agentRef(change.ApplicationID), approverID,
		"Recertified by change request "+change.ID.String()+".")
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: resume the certification suspension: %w", err)
	}
	defer rows.Close()
	var resumed []objectids.ObjectID
	for rows.Next() {
		var id objectids.ObjectID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		resumed = append(resumed, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	signalSuspensionEnds(ctx, tx, resumed, approverID)
	return resumed, nil
}

// RejectChangeRequest rejects a submitted change request. The proposer
// withdraws instead.
func (s *AgentLifecycle) RejectChangeRequest(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID, actorID objectids.UserID, reason string) (agentlifecycle.ChangeRequest, error) {
	return s.close(ctx, projectID, applicationID, changeID, actorID, reason, agentlifecycle.ChangeRejected, false)
}

// WithdrawChangeRequest withdraws a draft or submitted change request: the
// proposer, or a governance role holder.
func (s *AgentLifecycle) WithdrawChangeRequest(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID, actorID objectids.UserID, governance bool, reason string) (agentlifecycle.ChangeRequest, error) {
	return s.close(ctx, projectID, applicationID, changeID, actorID, reason, agentlifecycle.ChangeWithdrawn, governance)
}

func (s *AgentLifecycle) close(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID, actorID objectids.UserID, reason string, to agentlifecycle.ChangeState, governance bool) (agentlifecycle.ChangeRequest, error) {
	reason = strings.TrimSpace(reason)
	if !agentlifecycle.TextWithin(reason, agentlifecycle.MaxReason) {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			fmt.Sprintf("The reason is at most %d characters.", agentlifecycle.MaxReason))
	}
	if to == agentlifecycle.ChangeRejected && reason == "" {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "A rejection needs a reason.")
	}
	var closed agentlifecycle.ChangeRequest
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		change, err := readChangeRequest(ctx, tx, projectID, applicationID, changeID, true)
		if err != nil {
			return err
		}
		if !agentlifecycle.CanMove(change.State, to) {
			return agentlifecycle.Refuse(agentlifecycle.StateConflictCode,
				fmt.Sprintf("A %s change request cannot be %s.", change.State, to))
		}
		action := agentlifecycle.ActionChangeWithdrawn
		if to == agentlifecycle.ChangeRejected {
			action = agentlifecycle.ActionChangeRejected
			if actorID == change.ProposedBy {
				return agentlifecycle.Refuse(agentlifecycle.SelfApprovalCode,
					"The author of a change request cannot reject it. Withdraw it instead.")
			}
		} else if actorID != change.ProposedBy && !governance {
			return agentlifecycle.Refuse(agentlifecycle.ProposerOnlyCode,
				"Only the author or a governance role holder can withdraw a change request.")
		}
		closed, err = scanChangeRequest(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.change_requests
SET state = $4, decided_by = $5, decided_at = clock_timestamp(), decision_reason = $6, updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2 AND id = $3
RETURNING `+changeRequestColumns, projectID, applicationID, changeID, string(to), actorID, reason))
		if err != nil {
			return fmt.Errorf("agent lifecycle: close the change request: %w", err)
		}
		closed.Approvals = change.Approvals
		if change.Kind.IsDelegation() {
			// A rejected or withdrawn delegation revokes the grant it asked for.
			if err := s.closeDelegation(ctx, tx, change, actorID); err != nil {
				return err
			}
		}
		return s.append(ctx, tx, lifecycleEvent(projectID, action, actorID,
			"agent_change_request", changeRef(applicationID, changeID), "from:"+string(change.State)))
	})
	return closed, err
}

// OverrideGate releases a failed or stuck release gate: a governance role
// holder who is not the proposer, with a reason. Approval still needs the
// tier's approvers.
func (s *AgentLifecycle) OverrideGate(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, changeID objectids.ObjectID, actorID objectids.UserID, governance bool, reason string) (agentlifecycle.ChangeRequest, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" || !agentlifecycle.TextWithin(reason, agentlifecycle.MaxOverrideReason) {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			fmt.Sprintf("An override needs a reason of 1 to %d characters.", agentlifecycle.MaxOverrideReason))
	}
	if !governance {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.GovernanceRequiredCode,
			"Only a governance role holder ("+agentlifecycle.GovernancePermission+") can override a release gate.")
	}
	snapshot, err := readChangeRequest(ctx, s.pool, projectID, applicationID, changeID, false)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, err
	}
	if snapshot.State != agentlifecycle.ChangeSubmitted {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.StateConflictCode, "Only a submitted change request has a gate to override.")
	}
	if actorID == snapshot.ProposedBy {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.SelfApprovalCode, "The author of a change request cannot override its gate.")
	}
	if !snapshot.GateID.Valid() || !snapshot.OverriddenBy.IsZero() {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.GateNotOverridableCode, "The change request has no failed gate to override.")
	}
	result, err := s.gate.GateResult(ctx, projectID, snapshot.GateID)
	if err != nil {
		return agentlifecycle.ChangeRequest{}, fmt.Errorf("agent lifecycle: read the release gate: %w", err)
	}
	if result.State != agentlifecycle.GateFailed {
		return agentlifecycle.ChangeRequest{}, agentlifecycle.Refuse(agentlifecycle.GateNotOverridableCode,
			"Only a failed release gate can be overridden. This gate is "+string(result.State)+".")
	}
	// The gate may already hold an override (made through the gate's own
	// route); the change request records it all the same.
	if !result.Overridden {
		if err := s.gate.Override(ctx, projectID, snapshot.GateID, actorID, reason); err != nil {
			return agentlifecycle.ChangeRequest{}, fmt.Errorf("agent lifecycle: override the release gate: %w", err)
		}
	}
	var overridden agentlifecycle.ChangeRequest
	err = s.inTx(ctx, func(tx pgx.Tx) error {
		change, err := readChangeRequest(ctx, tx, projectID, applicationID, changeID, true)
		if err != nil {
			return err
		}
		if change.State != agentlifecycle.ChangeSubmitted || !change.OverriddenBy.IsZero() {
			return agentlifecycle.Refuse(agentlifecycle.GateNotOverridableCode, "The change request has no failed gate to override.")
		}
		overridden, err = scanChangeRequest(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.change_requests
SET override_reason = $4, overridden_by = $5, overridden_at = clock_timestamp(), updated_at = clock_timestamp()
WHERE tenant_project_id = $1 AND application_id = $2 AND id = $3
RETURNING `+changeRequestColumns, projectID, applicationID, changeID, reason, actorID))
		if err != nil {
			return fmt.Errorf("agent lifecycle: record the gate override: %w", err)
		}
		overridden.Approvals = change.Approvals
		return s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionChangeGateOverride, actorID,
			"agent_change_request", changeRef(applicationID, changeID),
			"gate:"+change.GateID.String(), "gate_state:"+string(result.State)))
	})
	return overridden, err
}

// GateResult reads the release gate of a change request (display).
func (s *AgentLifecycle) GateResult(ctx context.Context, projectID objectids.ProjectID, gateID objectids.ObjectID) (agentlifecycle.GateResult, error) {
	if !gateID.Valid() {
		return agentlifecycle.GateResult{State: agentlifecycle.GatePassed}, nil
	}
	return s.gate.GateResult(ctx, projectID, gateID)
}

// ---------------------------------------------------------------------------
// Attestations (decision 6)

const attestationColumns = `id, tenant_project_id, kind, custom_kind, subject_type, subject_id, attester,
       COALESCE(attester_user_id, '00000000-0000-0000-0000-000000000000'::uuid), valid_until, evidence_url, note, recorded_by, created_at, revoked_at,
       COALESCE(revoked_by, '00000000-0000-0000-0000-000000000000'::uuid), COALESCE(revoke_reason, '')`

func scanAttestation(row pgx.Row) (agentlifecycle.Attestation, error) {
	var (
		a                 agentlifecycle.Attestation
		kind, subjectType string
	)
	if err := row.Scan(&a.ID, &a.ProjectID, &kind, &a.CustomKind, &subjectType, &a.SubjectID, &a.Attester,
		&a.AttesterUserID, &a.ValidUntil, &a.EvidenceURL, &a.Note, &a.RecordedBy, &a.CreatedAt, &a.RevokedAt,
		&a.RevokedBy, &a.RevokeReason); err != nil {
		return agentlifecycle.Attestation{}, err
	}
	a.Kind, a.SubjectType = agentlifecycle.AttestationKind(kind), agentlifecycle.SubjectType(subjectType)
	return a, nil
}

// RecordAttestation records an attestation. The caller validated the
// evidence URL's scheme; the subject must exist in the project.
func (s *AgentLifecycle) RecordAttestation(ctx context.Context, a agentlifecycle.Attestation) (agentlifecycle.Attestation, error) {
	if !a.Kind.Valid() || !a.SubjectType.Valid() || !agentlifecycle.ValidSubjectID(a.SubjectID) {
		return agentlifecycle.Attestation{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "kind, subject_type and subject_id are required and must be known values.")
	}
	if (a.Kind == agentlifecycle.AttestationCustom) != (a.CustomKind != "") ||
		(a.CustomKind != "" && !agentlifecycle.ValidCustomKind(a.CustomKind)) {
		return agentlifecycle.Attestation{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			"custom_kind names a custom attestation (a short identifier) and is empty for every other kind.")
	}
	a.Attester = strings.TrimSpace(a.Attester)
	if a.Attester == "" || !agentlifecycle.TextWithin(a.Attester, agentlifecycle.MaxAttester) ||
		!agentlifecycle.TextWithin(a.Note, agentlifecycle.MaxNote) || len(a.EvidenceURL) > agentlifecycle.MaxEvidenceURL {
		return agentlifecycle.Attestation{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "attester is required; attester, note and evidence_url have length limits.")
	}
	if !a.RecordedBy.Valid() {
		return agentlifecycle.Attestation{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode, "An attestation needs a signed-in caller.")
	}
	var recorded agentlifecycle.Attestation
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		if err := subjectExists(ctx, tx, a.ProjectID, a.SubjectType, a.SubjectID); err != nil {
			return err
		}
		var err error
		recorded, err = scanAttestation(tx.QueryRow(ctx, `
INSERT INTO elitea_lifecycle.attestations
    (tenant_project_id, kind, custom_kind, subject_type, subject_id, attester, attester_user_id, valid_until,
     evidence_url, note, recorded_by)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)
RETURNING `+attestationColumns, a.ProjectID, string(a.Kind), a.CustomKind, string(a.SubjectType), a.SubjectID,
			a.Attester, nullableID(a.AttesterUserID), a.ValidUntil, a.EvidenceURL, a.Note, a.RecordedBy))
		if err != nil {
			return fmt.Errorf("agent lifecycle: record the attestation: %w", err)
		}
		return s.append(ctx, tx, lifecycleEvent(a.ProjectID, agentlifecycle.ActionAttestationRecorded, a.RecordedBy,
			"agent_attestation", recorded.ID.String(), "kind:"+string(a.Kind),
			"subject:"+string(a.SubjectType)+":"+a.SubjectID))
	})
	return recorded, err
}

// subjectExists refuses an attestation about something the project does
// not have. A toolkit or an index is not checked: their stores differ by
// type and the id is a reference the GRC tool owns.
func subjectExists(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, subjectType agentlifecycle.SubjectType, subjectID string) error {
	switch subjectType {
	case agentlifecycle.SubjectAgent:
		application, ok := objectids.Param[objectids.ApplicationID](subjectID)
		if !ok {
			return agentlifecycle.Refuse(agentlifecycle.InvalidCode, "An agent subject is the agent's GUID.")
		}
		if _, err := readRegistry(ctx, tx, projectID, application, false); err != nil {
			return err
		}
	case agentlifecycle.SubjectRelease:
		release, ok := objectids.Param[objectids.ReleaseID](subjectID)
		if !ok {
			return agentlifecycle.Refuse(agentlifecycle.InvalidCode, "A release subject is the release's GUID.")
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_lifecycle.application_releases
WHERE tenant_project_id = $1 AND id = $2)`, projectID, release).Scan(&exists); err != nil {
			return fmt.Errorf("agent lifecycle: read the release: %w", err)
		}
		if !exists {
			return agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "The release is not a release of this project.")
		}
	case agentlifecycle.SubjectConnector:
		if _, ok := objectids.Param[objectids.ObjectID](subjectID); !ok {
			return agentlifecycle.Refuse(agentlifecycle.InvalidCode, "A connector subject is the connector request's GUID.")
		}
	}
	return nil
}

// ListAttestations lists the attestations of the project, newest first,
// optionally of one subject.
func (s *AgentLifecycle) ListAttestations(ctx context.Context, projectID objectids.ProjectID, subjectType agentlifecycle.SubjectType, subjectID string) ([]agentlifecycle.Attestation, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+attestationColumns+` FROM elitea_lifecycle.attestations
WHERE tenant_project_id = $1 AND ($2 = '' OR subject_type = $2) AND ($3 = '' OR subject_id = $3)
ORDER BY seq DESC LIMIT $4`, projectID, string(subjectType), subjectID, agentlifecycle.MaxRegistryListRows)
	if err != nil {
		return nil, fmt.Errorf("agent lifecycle: list the attestations: %w", err)
	}
	defer rows.Close()
	out := []agentlifecycle.Attestation{}
	for rows.Next() {
		a, err := scanAttestation(rows)
		if err != nil {
			return nil, fmt.Errorf("agent lifecycle: scan an attestation: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// RevokeAttestation stamps a revocation. A revoked attestation no longer
// satisfies a mandatory kind.
func (s *AgentLifecycle) RevokeAttestation(ctx context.Context, projectID objectids.ProjectID, attestationID objectids.ObjectID, actorID objectids.UserID, reason string) (agentlifecycle.Attestation, error) {
	reason = strings.TrimSpace(reason)
	if !agentlifecycle.TextWithin(reason, agentlifecycle.MaxReason) {
		return agentlifecycle.Attestation{}, agentlifecycle.Refuse(agentlifecycle.InvalidCode,
			fmt.Sprintf("The reason is at most %d characters.", agentlifecycle.MaxReason))
	}
	var revoked agentlifecycle.Attestation
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		var err error
		revoked, err = scanAttestation(tx.QueryRow(ctx, `
UPDATE elitea_lifecycle.attestations
SET revoked_at = clock_timestamp(), revoked_by = $3, revoke_reason = $4
WHERE tenant_project_id = $1 AND id = $2 AND revoked_at IS NULL
RETURNING `+attestationColumns, projectID, attestationID, actorID, reason))
		if errors.Is(err, pgx.ErrNoRows) {
			return agentlifecycle.Refuse(agentlifecycle.NotFoundCode, "No active attestation has this id in the project.")
		}
		if err != nil {
			return fmt.Errorf("agent lifecycle: revoke the attestation: %w", err)
		}
		return s.append(ctx, tx, lifecycleEvent(projectID, agentlifecycle.ActionAttestationRevoked, actorID,
			"agent_attestation", attestationID.String(), "kind:"+string(revoked.Kind)))
	})
	return revoked, err
}
