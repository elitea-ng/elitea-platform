package repos

// The store of the grants of "run without asking" for an inbound webhook
// (ADR-0069 decision 14, issue 4560). A grant is the owner's advance answer to
// the questions a run of the webhook would ask: the named tools may run
// without a person, until the grant ends. It lives in the tenant table
// inbound_webhook_grants, keyed by what it binds (a webhook today).
//
// THE STORE IS THE ONLY WRITER, and it enforces what must hold at every write:
//
//   - a grant is made only when the platform switch approvals.webhook_grants
//     says `allowed` AND the project switch is on. The project switch row is
//     read with a lock in the same transaction as the insert, so a switch that
//     goes off cannot be passed by a grant that is being made at the same time;
//   - at most one grant of a binding is active (a unique index decides a race);
//   - the tools and the limits are inside the bounds the platform set;
//   - the end of a grant is a state (lapsed or withdrawn) with a reason, and the
//     row stays as evidence. Nothing deletes a grant.
//
// A switch going off lapses every grant it covers in the same transaction as
// the switch (project) or through LapseAll (platform). The run-time check of
// the grant (is it active, not expired, are both switches on) is made again at
// every delivery by the caller; the lapse here makes the STATE agree, so a
// screen and the audit log tell the truth.
//
// This is not the grant of ADR-0045 that a person gives when they start a run
// (run_chains). The two share the worker's mechanism and the ledger, not a
// table, and not the switch approvals.unattended_grants.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

// The states of a grant.
const (
	WebhookGrantActive    = "active"
	WebhookGrantLapsed    = "lapsed"
	WebhookGrantWithdrawn = "withdrawn"
)

// WebhookGrantBindingWebhook is the only binding kind today.
const WebhookGrantBindingWebhook = "webhook"

// The reasons a grant lapses. A lapse is always a pause-and-ask for the next
// run: the webhook goes on, and its runs ask as they did before the grant.
const (
	WebhookGrantLapseOwnerChange    = "owner_change"
	WebhookGrantLapseOwnerAccess    = "owner_lost_access"
	WebhookGrantLapseVersionMoved   = "version_moved"
	WebhookGrantLapseToolsChanged   = "tools_changed"
	WebhookGrantLapseSuspended      = "webhook_suspended"
	WebhookGrantLapseRevoked        = "webhook_revoked"
	WebhookGrantLapseSecretChanged  = "secret_changed"
	WebhookGrantLapseAuthMode       = "auth_mode_changed"
	WebhookGrantLapseExpired        = "expired"
	WebhookGrantLapsePlatformOff    = "platform_switch_off"
	WebhookGrantLapseProjectOff     = "project_switch_off"
	WebhookGrantLapseAgentSuspended = "agent_suspended"
	WebhookGrantLapseMandateEnded   = "mandate_ended"
	// WebhookGrantLapsePolicyChanged: a rule of the platform now keeps the
	// tool from running without a person (the tier, the approval policy, a
	// withheld category, or the "read untrusted, then act" rule).
	WebhookGrantLapsePolicyChanged = "policy_changed"
)

var webhookGrantLapseReasons = map[string]bool{
	WebhookGrantLapseOwnerChange: true, WebhookGrantLapseOwnerAccess: true, WebhookGrantLapseVersionMoved: true,
	WebhookGrantLapseToolsChanged: true, WebhookGrantLapseSuspended: true, WebhookGrantLapseRevoked: true,
	WebhookGrantLapseSecretChanged: true, WebhookGrantLapseAuthMode: true, WebhookGrantLapseExpired: true,
	WebhookGrantLapsePlatformOff: true, WebhookGrantLapseProjectOff: true, WebhookGrantLapseAgentSuspended: true,
	WebhookGrantLapseMandateEnded: true, WebhookGrantLapsePolicyChanged: true,
}

// KnownWebhookGrantLapseReason reports whether reason is one the store writes.
func KnownWebhookGrantLapseReason(reason string) bool { return webhookGrantLapseReasons[reason] }

// The refusals of a write. A caller maps each to its own answer.
var (
	// ErrWebhookGrantsForbidden: the platform switch is not `allowed`.
	ErrWebhookGrantsForbidden = errors.New("repos: webhook grants are forbidden on this platform")
	// ErrWebhookGrantsProjectOff: the project switch is off.
	ErrWebhookGrantsProjectOff = errors.New("repos: webhook grants are off in this project")
	// ErrWebhookGrantActive: the webhook already has an active grant.
	ErrWebhookGrantActive = errors.New("repos: the webhook already has an active grant")
	// ErrWebhookGrantInvalid: the grant is outside the bounds. The message says which.
	ErrWebhookGrantInvalid = errors.New("repos: the webhook grant is not valid")
	// ErrWebhookGrantNotFound: no such grant, or it is not active.
	ErrWebhookGrantNotFound = errors.New("repos: no active grant for this webhook")
)

// WebhookGrantTool is one tool the owner named. Targets are the places the
// owner confirmed for a toolkit that has a target list (a repository, a
// project); empty for a toolkit with none.
type WebhookGrantTool struct {
	ToolkitName string `json:"toolkit_name"`
	// ToolkitID is the id of the toolkit row the grant was made for. The run
	// matches tools by name, so the grant also holds the id: a toolkit that is
	// renamed, or another one given its name, does not take the grant.
	ToolkitID string   `json:"toolkit_id"`
	ToolName  string   `json:"tool_name"`
	Category  string   `json:"category"`
	Targets   []string `json:"targets,omitempty"`
}

// WebhookGrant is one row of inbound_webhook_grants.
type WebhookGrant struct {
	ID            uuid.UUID
	WebhookID     uuid.UUID
	VersionID     objectids.ApplicationVersionID
	OwnerID       objectids.UserID
	CreatedBy     objectids.UserID
	Tools         []WebhookGrantTool
	ToolSetDigest string
	// Confirmations is what the owner confirmed, as the screen asked it.
	Confirmations map[string]any
	State         string
	LapseReason   string
	ExpiresAt     time.Time
	// SecretRotatedAt is the rotated_at of the secret the grant was made under.
	SecretRotatedAt time.Time
	MaxRunsPerHour  int
	MaxUsesPerDay   int
	MaxSpendPerDay  float64
	CreatedAt       time.Time
	RenewedAt       *time.Time
	EndedAt         *time.Time
	EndedBy         *objectids.UserID
}

// Active reports whether the grant is active and not past its end.
func (g WebhookGrant) Active(now time.Time) bool {
	return g.State == WebhookGrantActive && now.Before(g.ExpiresAt)
}

// HasTool reports whether the grant names the pair, exactly.
func (g WebhookGrant) HasTool(toolkitName, toolName string) bool {
	for _, tool := range g.Tools {
		if tool.ToolkitName == toolkitName && tool.ToolName == toolName {
			return true
		}
	}
	return false
}

// NewWebhookGrant is a grant to make.
type NewWebhookGrant struct {
	ProjectID     objectids.ProjectID
	WebhookID     uuid.UUID
	VersionID     objectids.ApplicationVersionID
	OwnerID       objectids.UserID
	CreatedBy     objectids.UserID
	Tools         []WebhookGrantTool
	ToolSetDigest string
	Confirmations map[string]any
	ExpiresAt     time.Time
	// SecretRotatedAt is the rotated_at of the secret the grant is made under.
	SecretRotatedAt time.Time
	// The limits; zero takes the platform maximum. A value above it is refused.
	MaxRunsPerHour int
	MaxUsesPerDay  int
	MaxSpendPerDay float64
}

// LapsedWebhookGrant is a grant that a lapse ended, with the project it is in,
// so a caller can tell the owner and write the audit row.
type LapsedWebhookGrant struct {
	ProjectID objectids.ProjectID
	Grant     WebhookGrant
}

// WebhookGrantSettingsReader reads the platform settings of the grants.
type WebhookGrantSettingsReader interface {
	Get(ctx context.Context) (platformconfig.WebhookGrantSettings, error)
}

// WebhookGrantStore is the store of the grants.
type WebhookGrantStore struct {
	pool     *pgxpool.Pool
	settings WebhookGrantSettingsReader
	now      func() time.Time
	// world judges a granted call of a run that is going against the world as
	// it is now (webhook_grant_world.go). Without it the check of a call is an
	// error, which the worker reads as "ask a person".
	world WebhookGrantWorld
}

// NewWebhookGrantStore builds the store. Without a reader of the settings the
// platform answers `forbidden`: the store never guesses a yes.
func NewWebhookGrantStore(pool *pgxpool.Pool, settings WebhookGrantSettingsReader) *WebhookGrantStore {
	return &WebhookGrantStore{pool: pool, settings: settings, now: time.Now}
}

// WithWorld sets the judge of a granted call (webhook_grant_world.go).
func (s *WebhookGrantStore) WithWorld(world WebhookGrantWorld) *WebhookGrantStore {
	s.world = world
	return s
}

// WithClock replaces the clock. For tests.
func (s *WebhookGrantStore) WithClock(now func() time.Time) *WebhookGrantStore {
	s.now = now
	return s
}

// PlatformSettings reads the platform settings; forbidden when there is no reader.
func (s *WebhookGrantStore) PlatformSettings(ctx context.Context) (platformconfig.WebhookGrantSettings, error) {
	if s == nil || s.settings == nil {
		return platformconfig.DefaultWebhookGrantSettings(), nil
	}
	return s.settings.Get(ctx)
}

const webhookGrantColumns = `id, binding_id, version_id, owner_id, created_by, tools, tool_set_digest, confirmations,
	state, COALESCE(lapse_reason, ''), expires_at, secret_rotated_at, max_runs_per_hour, max_uses_per_day, max_spend_per_day::float8,
	created_at, renewed_at, ended_at, ended_by`

func scanWebhookGrant(row pgx.Row) (WebhookGrant, error) {
	var grant WebhookGrant
	var tools, confirmations []byte
	if err := row.Scan(&grant.ID, &grant.WebhookID, &grant.VersionID, &grant.OwnerID, &grant.CreatedBy, &tools,
		&grant.ToolSetDigest, &confirmations, &grant.State, &grant.LapseReason, &grant.ExpiresAt, &grant.SecretRotatedAt,
		&grant.MaxRunsPerHour, &grant.MaxUsesPerDay, &grant.MaxSpendPerDay, &grant.CreatedAt, &grant.RenewedAt,
		&grant.EndedAt, &grant.EndedBy); err != nil {
		return WebhookGrant{}, err
	}
	if err := json.Unmarshal(tools, &grant.Tools); err != nil {
		return WebhookGrant{}, fmt.Errorf("repos: read the tools of a webhook grant: %w", err)
	}
	if len(confirmations) > 0 {
		if err := json.Unmarshal(confirmations, &grant.Confirmations); err != nil {
			return WebhookGrant{}, fmt.Errorf("repos: read the confirmations of a webhook grant: %w", err)
		}
	}
	return grant, nil
}

// grantTableAbsent is the tenant table or its schema being absent: a project
// that was never given the migration has no grant.
func grantTableAbsent(err error) bool {
	var pgErr *pgconn.PgError
	return undefinedTable(err) || (errors.As(err, &pgErr) && pgErr.Code == "3F000")
}

// Create makes the grant of a webhook. See CheckNew and CreateTx: a caller that
// also changes something else in the same step (the secret of the webhook) uses
// those two, so that nothing is changed when the grant is refused.
func (s *WebhookGrantStore) Create(ctx context.Context, in NewWebhookGrant) (WebhookGrant, error) {
	if err := s.CheckNew(ctx, in); err != nil {
		return WebhookGrant{}, err
	}
	var grant WebhookGrant
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var createErr error
		grant, createErr = s.CreateTx(ctx, tx, in)
		return createErr
	})
	if err != nil {
		return WebhookGrant{}, mapGrantCreateError(err)
	}
	return grant, nil
}

// CheckNew applies every rule that can be read without writing: the platform
// switch, the bounds of the limits and the end date, the project switch and
// whether the webhook already has an active grant. It changes nothing. The
// caller runs it BEFORE it changes anything else, so a refusal leaves no trace;
// CreateTx decides the same rules again under the lock, for the race.
func (s *WebhookGrantStore) CheckNew(ctx context.Context, in NewWebhookGrant) error {
	settings, err := s.PlatformSettings(ctx)
	if err != nil {
		return fmt.Errorf("repos: read the webhook grant settings: %w", err)
	}
	if !settings.Allowed {
		return ErrWebhookGrantsForbidden
	}
	schema, err := currentProjectSchema(in.ProjectID)
	if err != nil {
		return err
	}
	probe := in
	if probe.SecretRotatedAt.IsZero() {
		probe.SecretRotatedAt = s.now() // the real one is known when the secret is written
	}
	if err := validateNewWebhookGrant(&probe, settings, s.now()); err != nil {
		return err
	}
	var on bool
	switchErr := s.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT webhook_grants FROM %s.inbound_webhook_project_settings WHERE singleton`, schema)).Scan(&on)
	if errors.Is(switchErr, pgx.ErrNoRows) || grantTableAbsent(switchErr) || (switchErr == nil && !on) {
		return ErrWebhookGrantsProjectOff
	}
	if switchErr != nil {
		return switchErr
	}
	if _, err := s.Active(ctx, in.ProjectID, in.WebhookID); err == nil {
		return ErrWebhookGrantActive
	} else if !errors.Is(err, ErrWebhookGrantNotFound) {
		return err
	}
	return nil
}

// CreateTx inserts the grant in the transaction of the caller. The project
// switch is read FOR SHARE (a save of the switch takes the row for update, so
// the two cannot interleave) and the one-active-grant index decides a race of
// two makers. An error aborts the transaction; the caller rolls back.
func (s *WebhookGrantStore) CreateTx(ctx context.Context, tx pgx.Tx, in NewWebhookGrant) (WebhookGrant, error) {
	settings, err := s.PlatformSettings(ctx)
	if err != nil {
		return WebhookGrant{}, fmt.Errorf("repos: read the webhook grant settings: %w", err)
	}
	if !settings.Allowed {
		return WebhookGrant{}, ErrWebhookGrantsForbidden
	}
	schema, err := currentProjectSchema(in.ProjectID)
	if err != nil {
		return WebhookGrant{}, err
	}
	if err := validateNewWebhookGrant(&in, settings, s.now()); err != nil {
		return WebhookGrant{}, err
	}
	tools, err := json.Marshal(in.Tools)
	if err != nil {
		return WebhookGrant{}, err
	}
	confirmations, err := json.Marshal(nonNilMap(in.Confirmations))
	if err != nil {
		return WebhookGrant{}, err
	}
	var on bool
	switchErr := tx.QueryRow(ctx, fmt.Sprintf(
		`SELECT webhook_grants FROM %s.inbound_webhook_project_settings WHERE singleton FOR SHARE`, schema)).Scan(&on)
	if errors.Is(switchErr, pgx.ErrNoRows) || (switchErr == nil && !on) {
		return WebhookGrant{}, ErrWebhookGrantsProjectOff
	}
	if switchErr != nil {
		return WebhookGrant{}, switchErr
	}
	grant, err := scanWebhookGrant(tx.QueryRow(ctx, fmt.Sprintf(`
INSERT INTO %s.inbound_webhook_grants
	(id, binding_kind, binding_id, version_id, owner_id, created_by, tools, tool_set_digest, confirmations,
	 expires_at, secret_rotated_at, max_runs_per_hour, max_uses_per_day, max_spend_per_day)
VALUES ($1, 'webhook', $2, $3, $4, $5, $6::jsonb, $7, $8::jsonb, $9, $10, $11, $12, $13)
RETURNING %s`, schema, webhookGrantColumns),
		uuid.New(), in.WebhookID, in.VersionID, in.OwnerID, in.CreatedBy, string(tools), in.ToolSetDigest,
		string(confirmations), in.ExpiresAt, in.SecretRotatedAt, in.MaxRunsPerHour, in.MaxUsesPerDay, in.MaxSpendPerDay))
	if err != nil {
		return WebhookGrant{}, mapGrantCreateError(err)
	}
	return grant, nil
}

// mapGrantCreateError turns the two database refusals of an insert into the
// errors of the store.
func mapGrantCreateError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return ErrWebhookGrantActive
	}
	if grantTableAbsent(err) {
		return ErrWebhookGrantsProjectOff
	}
	return err
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

// validateNewWebhookGrant applies the bounds and fills the limits that were left
// at zero with the platform maximum.
func validateNewWebhookGrant(in *NewWebhookGrant, settings platformconfig.WebhookGrantSettings, now time.Time) error {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrWebhookGrantInvalid, fmt.Sprintf(format, args...))
	}
	if in.WebhookID == uuid.Nil || !in.VersionID.Valid() || !in.OwnerID.Valid() || !in.CreatedBy.Valid() {
		return invalid("the webhook, the version, the owner and the maker are required")
	}
	if len(in.Tools) == 0 || len(in.Tools) > platformconfig.MaxWebhookGrantTools {
		return invalid("name from 1 to %d tools", platformconfig.MaxWebhookGrantTools)
	}
	seen := map[string]bool{}
	for _, tool := range in.Tools {
		if strings.TrimSpace(tool.ToolkitName) == "" || strings.TrimSpace(tool.ToolName) == "" {
			return invalid("a tool needs a toolkit name and a tool name")
		}
		key := tool.ToolkitName + "\x00" + tool.ToolName
		if seen[key] {
			return invalid("a tool is named twice")
		}
		seen[key] = true
	}
	if in.SecretRotatedAt.IsZero() {
		return invalid("the time the secret was made is required")
	}
	if in.ToolSetDigest == "" {
		return invalid("the digest of the tool set is required")
	}
	if in.MaxRunsPerHour == 0 {
		in.MaxRunsPerHour = settings.MaxRunsPerHour
	}
	if in.MaxUsesPerDay == 0 {
		in.MaxUsesPerDay = settings.MaxUsesPerDay
	}
	if in.MaxRunsPerHour < 1 || in.MaxRunsPerHour > settings.MaxRunsPerHour {
		return invalid("runs per hour must be from 1 to %d", settings.MaxRunsPerHour)
	}
	if in.MaxUsesPerDay < 1 || in.MaxUsesPerDay > settings.MaxUsesPerDay {
		return invalid("uses per day must be from 1 to %d", settings.MaxUsesPerDay)
	}
	if in.MaxSpendPerDay < 0 {
		return invalid("spend per day cannot be negative")
	}
	if !in.ExpiresAt.After(now) || in.ExpiresAt.After(now.Add(time.Duration(settings.MaxDays)*24*time.Hour+time.Minute)) {
		return invalid("the grant must end in the future and within %d days", settings.MaxDays)
	}
	return nil
}

// Active reads the active grant of a webhook; ErrWebhookGrantNotFound when it
// has none. A grant whose end has passed is still "active" in the row until
// the next lapse: the caller reads Grant.Active(now) too.
func (s *WebhookGrantStore) Active(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID,
) (WebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return WebhookGrant{}, err
	}
	grant, err := scanWebhookGrant(s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT %s FROM %s.inbound_webhook_grants
 WHERE binding_kind = 'webhook' AND binding_id = $1 AND state = 'active'`, webhookGrantColumns, schema), webhookID))
	if errors.Is(err, pgx.ErrNoRows) || grantTableAbsent(err) {
		return WebhookGrant{}, ErrWebhookGrantNotFound
	}
	return grant, err
}

// ActiveInProject lists the active grants of a project, oldest first, at most
// limit of them. The sweep reads them to check what a delivery cannot (a
// mandate that ended on a webhook that gets no delivery).
func (s *WebhookGrantStore) ActiveInProject(ctx context.Context, projectID objectids.ProjectID, limit int) ([]WebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, fmt.Sprintf(`
SELECT %s FROM %s.inbound_webhook_grants WHERE state = 'active' ORDER BY created_at LIMIT $1`, webhookGrantColumns, schema), limit)
	if grantTableAbsent(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WebhookGrant
	for rows.Next() {
		grant, err := scanWebhookGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, grant)
	}
	return out, rows.Err()
}

// Renew moves the end of the active grant to expiresAt. It does NOT widen the
// grant: tools, version, digest and limits stay as they were made, and the
// caller has checked that the world still matches them. The new end must be in
// the future and within the platform maximum from now.
func (s *WebhookGrantStore) Renew(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, expiresAt time.Time,
) (WebhookGrant, error) {
	settings, err := s.PlatformSettings(ctx)
	if err != nil {
		return WebhookGrant{}, fmt.Errorf("repos: read the webhook grant settings: %w", err)
	}
	if !settings.Allowed {
		return WebhookGrant{}, ErrWebhookGrantsForbidden
	}
	now := s.now()
	if !expiresAt.After(now) || expiresAt.After(now.Add(time.Duration(settings.MaxDays)*24*time.Hour+time.Minute)) {
		return WebhookGrant{}, fmt.Errorf("%w: the grant must end in the future and within %d days",
			ErrWebhookGrantInvalid, settings.MaxDays)
	}
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return WebhookGrant{}, err
	}
	grant, err := scanWebhookGrant(s.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET expires_at = $2, renewed_at = now()
 WHERE binding_kind = 'webhook' AND binding_id = $1 AND state = 'active'
RETURNING %s`, schema, webhookGrantColumns), webhookID, expiresAt))
	if errors.Is(err, pgx.ErrNoRows) || grantTableAbsent(err) {
		return WebhookGrant{}, ErrWebhookGrantNotFound
	}
	return grant, err
}

// Latest reads the newest grant of a webhook in any state, for a screen that
// says how the last one ended.
func (s *WebhookGrantStore) Latest(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID,
) (WebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return WebhookGrant{}, err
	}
	grant, err := scanWebhookGrant(s.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT %s FROM %s.inbound_webhook_grants
 WHERE binding_kind = 'webhook' AND binding_id = $1
 ORDER BY created_at DESC LIMIT 1`, webhookGrantColumns, schema), webhookID))
	if errors.Is(err, pgx.ErrNoRows) || grantTableAbsent(err) {
		return WebhookGrant{}, ErrWebhookGrantNotFound
	}
	return grant, err
}

// Lapse ends the active grant of a webhook because something it depends on
// changed. It returns the grant it ended, or false when there was none. A
// reason the store does not know is refused: a lapse always says why.
func (s *WebhookGrantStore) Lapse(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, reason string,
) (WebhookGrant, bool, error) {
	if !webhookGrantLapseReasons[reason] {
		return WebhookGrant{}, false, fmt.Errorf("repos: %q is not a webhook grant lapse reason", reason)
	}
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return WebhookGrant{}, false, err
	}
	grant, err := scanWebhookGrant(s.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET state = 'lapsed', lapse_reason = $2, ended_at = now()
 WHERE binding_kind = 'webhook' AND binding_id = $1 AND state = 'active'
RETURNING %s`, schema, webhookGrantColumns), webhookID, reason))
	if errors.Is(err, pgx.ErrNoRows) || grantTableAbsent(err) {
		return WebhookGrant{}, false, nil
	}
	if err != nil {
		return WebhookGrant{}, false, err
	}
	return grant, true, nil
}

// Withdraw ends the active grant of a webhook at the request of a person.
func (s *WebhookGrantStore) Withdraw(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, by objectids.UserID,
) (WebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return WebhookGrant{}, err
	}
	grant, err := scanWebhookGrant(s.pool.QueryRow(ctx, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET state = 'withdrawn', ended_at = now(), ended_by = $2
 WHERE binding_kind = 'webhook' AND binding_id = $1 AND state = 'active'
RETURNING %s`, schema, webhookGrantColumns), webhookID, by))
	if errors.Is(err, pgx.ErrNoRows) || grantTableAbsent(err) {
		return WebhookGrant{}, ErrWebhookGrantNotFound
	}
	return grant, err
}

// WithdrawProject ends every active grant of a project at the request of a
// person, and returns them.
func (s *WebhookGrantStore) WithdrawProject(
	ctx context.Context, projectID objectids.ProjectID, by objectids.UserID,
) ([]LapsedWebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	return s.endMany(ctx, projectID, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET state = 'withdrawn', ended_at = now(), ended_by = $1
 WHERE binding_kind = 'webhook' AND state = 'active'
RETURNING %s`, schema, webhookGrantColumns), by)
}

// VoidWebhookGrants lapses the active grant of a webhook. It is the
// pipelinetriggers.GrantVoider: a change of owner calls it with its reason.
func (s *WebhookGrantStore) VoidWebhookGrants(
	ctx context.Context, projectID objectids.ProjectID, webhookID uuid.UUID, reason string,
) error {
	_, _, err := s.Lapse(ctx, projectID, webhookID, reason)
	return err
}

// ProjectSwitch reads the project switch webhook_grants; off when the project
// never saved it.
func (s *WebhookGrantStore) ProjectSwitch(ctx context.Context, projectID objectids.ProjectID) (bool, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return false, err
	}
	var on bool
	err = s.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT webhook_grants FROM %s.inbound_webhook_project_settings WHERE singleton`, schema)).Scan(&on)
	if errors.Is(err, pgx.ErrNoRows) || grantTableAbsent(err) {
		return false, nil
	}
	return on, err
}

// SetProjectSwitch saves the project switch. Turning it off lapses every active
// grant of the project in the same transaction, and returns them.
func (s *WebhookGrantStore) SetProjectSwitch(
	ctx context.Context, projectID objectids.ProjectID, on bool, by objectids.UserID,
) ([]LapsedWebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	var lapsed []LapsedWebhookGrant
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, execErr := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO %s.inbound_webhook_project_settings AS settings (singleton, webhook_grants, updated_by, updated_at)
VALUES (true, $1, $2, now())
ON CONFLICT (singleton) DO UPDATE SET webhook_grants = EXCLUDED.webhook_grants,
	updated_by = EXCLUDED.updated_by, updated_at = now()`, schema), on, by); execErr != nil {
			return execErr
		}
		if on {
			return nil
		}
		var lapseErr error
		lapsed, lapseErr = lapseInTx(ctx, tx, projectID, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET state = 'lapsed', lapse_reason = $1, ended_at = now()
 WHERE binding_kind = 'webhook' AND state = 'active'
RETURNING %s`, schema, webhookGrantColumns), WebhookGrantLapseProjectOff)
		return lapseErr
	})
	if err != nil {
		return nil, err
	}
	return lapsed, nil
}

// LapseProjectExpired ends the active grants of a project whose end has passed.
func (s *WebhookGrantStore) LapseProjectExpired(
	ctx context.Context, projectID objectids.ProjectID,
) ([]LapsedWebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	return s.endMany(ctx, projectID, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET state = 'lapsed', lapse_reason = $1, ended_at = now()
 WHERE binding_kind = 'webhook' AND state = 'active' AND expires_at <= now()
RETURNING %s`, schema, webhookGrantColumns), WebhookGrantLapseExpired)
}

// LapseProjectForPlatform ends every active grant of a project because the
// platform switch is not `allowed`.
func (s *WebhookGrantStore) LapseProjectForPlatform(
	ctx context.Context, projectID objectids.ProjectID,
) ([]LapsedWebhookGrant, error) {
	schema, err := currentProjectSchema(projectID)
	if err != nil {
		return nil, err
	}
	return s.endMany(ctx, projectID, fmt.Sprintf(`
UPDATE %s.inbound_webhook_grants
   SET state = 'lapsed', lapse_reason = $1, ended_at = now()
 WHERE binding_kind = 'webhook' AND state = 'active'
RETURNING %s`, schema, webhookGrantColumns), WebhookGrantLapsePlatformOff)
}

// ProjectsWithWebhooks lists the projects that have an inbound webhook, from
// the shared directory. A grant can exist only in one of them.
func (s *WebhookGrantStore) ProjectsWithWebhooks(ctx context.Context) ([]objectids.ProjectID, error) {
	rows, err := s.pool.Query(ctx, `SELECT DISTINCT project_id FROM elitea_runtime.inbound_webhook_directory`)
	if err != nil {
		if grantTableAbsent(err) {
			return nil, nil
		}
		return nil, err
	}
	defer rows.Close()
	var projects []objectids.ProjectID
	for rows.Next() {
		var project objectids.ProjectID
		if err := rows.Scan(&project); err != nil {
			return nil, err
		}
		projects = append(projects, project)
	}
	return projects, rows.Err()
}

func (s *WebhookGrantStore) endMany(
	ctx context.Context, projectID objectids.ProjectID, query string, arg any,
) ([]LapsedWebhookGrant, error) {
	var out []LapsedWebhookGrant
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var inner error
		out, inner = lapseInTx(ctx, tx, projectID, query, arg)
		return inner
	})
	if grantTableAbsent(err) {
		return nil, nil
	}
	return out, err
}

func lapseInTx(
	ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, query string, arg any,
) ([]LapsedWebhookGrant, error) {
	rows, err := tx.Query(ctx, query, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LapsedWebhookGrant
	for rows.Next() {
		grant, err := scanWebhookGrant(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, LapsedWebhookGrant{ProjectID: projectID, Grant: grant})
	}
	return out, rows.Err()
}
