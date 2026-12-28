package adminaccess

// The registered sources of the Access history (history.go), each over its
// generated queries (internal/db/queries/admin_access_history.sql):
//
//   - role grants: elitea_auth.admin_role_grants (shared 0260, story R0.10);
//   - elevations: elitea_auth.admin_elevations (shared 0269 and 0280, stories
//     R2.1 and R2.2);
//   - central overrides: the rows of centry.audit_events with
//     central_override (shared 0268, stories R0.6 and R1.4);
//   - access review exports: the rows of centry.audit_events with
//     entity_type access_review (story R4.3, issues 2549 and 3188).

import (
	"context"
	"math"
	"strconv"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess/rolegrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
)

// NewPostgresHistorySources registers the sources over pool, in the order
// that decides between kinds at one instant. A nil pool registers none.
// settings gives the lifetime after which an unanswered elevation request
// reads as expired.
func NewPostgresHistorySources(pool *pgxpool.Pool, settings BreakGlassSettingsReader) []HistorySource {
	if pool == nil {
		return nil
	}
	queries := sqlcgen.New(pool)
	return []HistorySource{
		roleGrantHistory{queries: queries},
		elevationHistory{queries: queries, settings: settings, now: time.Now},
		centralOverrideHistory{queries: queries},
		accessReviewHistory{queries: queries},
	}
}

/* ── the bounds ────────────────────────────────────────────────────────── */

// periodOf is the filter's period as the queries take it: open ends are
// -infinity and infinity, so one query serves every combination.
func periodOf(filter HistoryFilter) (pgtype.Timestamptz, pgtype.Timestamptz) {
	from := pgtype.Timestamptz{InfinityModifier: pgtype.NegativeInfinity, Valid: true}
	if !filter.From.IsZero() {
		from = pgtype.Timestamptz{Time: filter.From, Valid: true}
	}
	to := pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	if !filter.To.IsZero() {
		to = pgtype.Timestamptz{Time: filter.To, Valid: true}
	}
	return from, to
}

func boundTime(bound HistoryBound) pgtype.Timestamptz {
	if bound.Open {
		return pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	}
	return pgtype.Timestamptz{Time: bound.At, Valid: true}
}

// numberBound is the (time, id) position of a source with positive integer
// ids: every id of the instant is below the largest, none is below zero.
func numberBound(bound HistoryBound) (pgtype.Timestamptz, int64) {
	if bound.Open || bound.AllAt {
		return boundTime(bound), math.MaxInt64
	}
	id, err := strconv.ParseInt(bound.ID, 10, 64)
	if err != nil {
		id = 0
	}
	return boundTime(bound), id
}

// uuidBound is numberBound for uuid ids.
func uuidBound(bound HistoryBound) (pgtype.Timestamptz, pgtype.UUID) {
	if bound.Open || bound.AllAt {
		return boundTime(bound), pgtype.UUID{Bytes: uuid.Max, Valid: true}
	}
	id, err := uuid.Parse(bound.ID)
	if err != nil {
		id = uuid.Nil
	}
	return boundTime(bound), pgtype.UUID{Bytes: id, Valid: true}
}

func validNumberID(id string) bool {
	value, err := strconv.ParseInt(id, 10, 64)
	return err == nil && value > 0
}

func validGUID(id string) bool {
	_, ok := objectids.Param[objectids.ObjectID](id)
	return ok
}

/* ── role grants ───────────────────────────────────────────────────────── */

// roleGrantEntry is the wire shape of one assignment change (v2.yaml
// AdministrationRoleGrant): the fields of R0.10b, and the kind.
type roleGrantEntry struct {
	Kind        string             `json:"kind"`
	ID          objectids.ObjectID `json:"id"`
	UserID      objectids.UserID   `json:"user_id"`
	UserName    *string            `json:"user_name"`
	UserEmail   *string            `json:"user_email"`
	RoleName    string             `json:"role_name"`
	RoleMode    string             `json:"role_mode"`
	Action      string             `json:"action"`
	ActorUserID *objectids.UserID  `json:"actor_user_id"`
	ActorName   *string            `json:"actor_name"`
	ActorEmail  *string            `json:"actor_email"`
	OccurredAt  time.Time          `json:"occurred_at"`
	Reason      *string            `json:"reason"`
	Source      string             `json:"source"`
	SourceRef   *string            `json:"source_ref"`
}

type roleGrantHistory struct{ queries *sqlcgen.Queries }

func (roleGrantHistory) Kind() string               { return HistoryKindRoleGrant }
func (roleGrantHistory) Matches(HistoryFilter) bool { return true }
func (roleGrantHistory) ValidID(id string) bool     { return validGUID(id) }

func (s roleGrantHistory) Count(ctx context.Context, filter HistoryFilter) (int64, error) {
	from, to := periodOf(filter)
	return s.queries.CountAccessHistoryRoleGrants(ctx, sqlcgen.CountAccessHistoryRoleGrantsParams{
		UserID: objectids.PGOpt(filter.UserID), RoleName: filter.Role, FromTime: from, ToTime: to,
	})
}

func (s roleGrantHistory) Page(ctx context.Context, filter HistoryFilter, bound HistoryBound, limit int) ([]HistoryEntry, error) {
	from, to := periodOf(filter)
	beforeTime, beforeID := boundTime(bound), (*objectids.ObjectID)(nil)
	if !bound.Open && !bound.AllAt {
		id, _ := objectids.Param[objectids.ObjectID](bound.ID) // ValidID read it already
		beforeID = &id
	}
	rows, err := s.queries.ListAccessHistoryRoleGrants(ctx, sqlcgen.ListAccessHistoryRoleGrantsParams{
		UserID: objectids.PGOpt(filter.UserID), RoleName: filter.Role, FromTime: from, ToTime: to,
		BeforeTime: beforeTime, BeforeID: objectids.PGOpt(beforeID), RowLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]HistoryEntry, 0, len(rows))
	for _, row := range rows {
		at := row.OccurredAt.Time.UTC()
		entries = append(entries, HistoryEntry{At: at, ID: row.ID.String(), Body: roleGrantEntry{
			Kind: HistoryKindRoleGrant, ID: row.ID, UserID: row.UserID, UserName: row.UserName, UserEmail: row.UserEmail,
			RoleName: row.RoleName, RoleMode: row.RoleMode, Action: row.Action,
			ActorUserID: row.ActorUserID, ActorName: row.ActorName, ActorEmail: row.ActorEmail,
			OccurredAt: at, Reason: row.Reason, Source: row.Source, SourceRef: row.SourceRef,
		}})
	}
	return entries, nil
}

/* ── elevations ────────────────────────────────────────────────────────── */

// elevationEntry is the wire shape of one elevation (v2.yaml
// AdministrationElevationHistoryEntry). Reason is null for a caller who may
// not read it.
type elevationEntry struct {
	Kind           string            `json:"kind"`
	ID             string            `json:"id"`
	OccurredAt     time.Time         `json:"occurred_at"`
	UserID         objectids.UserID  `json:"user_id"`
	UserName       *string           `json:"user_name"`
	UserEmail      *string           `json:"user_email"`
	ActorUserID    objectids.UserID  `json:"actor_user_id"`
	ActorName      *string           `json:"actor_name"`
	ActorEmail     *string           `json:"actor_email"`
	ApproverUserID *objectids.UserID `json:"approver_user_id"`
	ApproverName   *string           `json:"approver_name"`
	ApproverEmail  *string           `json:"approver_email"`
	Level          *string           `json:"level"`
	Path           string            `json:"path"`
	State          string            `json:"state"`
	ReasonCode     string            `json:"reason_code"`
	Reason         *string           `json:"reason"`
	RequestedAt    time.Time         `json:"requested_at"`
	StartedAt      *time.Time        `json:"started_at"`
	EndedAt        *time.Time        `json:"ended_at"`
	EndReason      *string           `json:"end_reason"`
	ReviewState    *string           `json:"review_state"`
}

type elevationHistory struct {
	queries  *sqlcgen.Queries
	settings BreakGlassSettingsReader
	now      func() time.Time
}

func (elevationHistory) Kind() string { return HistoryKindElevation }

// Matches: an elevation has no role name, so a role filter leaves it out.
func (elevationHistory) Matches(filter HistoryFilter) bool { return filter.Role == nil }

func (elevationHistory) ValidID(id string) bool {
	_, err := uuid.Parse(id)
	return err == nil
}

func (s elevationHistory) Count(ctx context.Context, filter HistoryFilter) (int64, error) {
	from, to := periodOf(filter)
	return s.queries.CountAccessHistoryElevations(ctx, sqlcgen.CountAccessHistoryElevationsParams{
		UserID: objectids.PGOpt(filter.UserID), FromTime: from, ToTime: to,
	})
}

func (s elevationHistory) Page(ctx context.Context, filter HistoryFilter, bound HistoryBound, limit int) ([]HistoryEntry, error) {
	lifetime := time.Duration(0)
	if s.settings != nil {
		settings, err := s.settings(ctx)
		if err != nil {
			return nil, err
		}
		lifetime = settings.RequestLifetime
	}
	from, to := periodOf(filter)
	beforeTime, beforeID := uuidBound(bound)
	rows, err := s.queries.ListAccessHistoryElevations(ctx, sqlcgen.ListAccessHistoryElevationsParams{
		UserID: objectids.PGOpt(filter.UserID), FromTime: from, ToTime: to,
		BeforeTime: beforeTime, BeforeID: beforeID, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	entries := make([]HistoryEntry, 0, len(rows))
	for _, row := range rows {
		entry := elevationEntryOf(row, now, lifetime)
		if filter.ElevationReason {
			entry.Reason = &row.Reason
		}
		entries = append(entries, HistoryEntry{At: entry.OccurredAt, ID: entry.ID, Body: entry})
	}
	return entries, nil
}

// elevationEntryOf renders a row without its reason text.
func elevationEntryOf(row sqlcgen.ListAccessHistoryElevationsRow, now time.Time, lifetime time.Duration) elevationEntry {
	record := registry.ElevationRecord{
		RequestedAt: row.RequestedAt.Time.UTC(),
		Decision:    deref(row.Decision),
		StartedAt:   row.StartedAt.Time,
		ExpiresAt:   row.ExpiresAt.Time,
		EndedAt:     row.EndedAt.Time,
		ReviewState: deref(row.ReviewState),
	}
	return elevationEntry{
		Kind: HistoryKindElevation, ID: uuid.UUID(row.ID.Bytes).String(), OccurredAt: record.RequestedAt,
		UserID: row.UserID, UserName: row.UserName, UserEmail: row.UserEmail,
		ActorUserID: row.RequesterUserID, ActorName: row.RequesterName, ActorEmail: row.RequesterEmail,
		ApproverUserID: row.ApproverUserID, ApproverName: row.ApproverName, ApproverEmail: row.ApproverEmail,
		Level: row.Level, Path: row.Path, State: registry.RequestStateAt(record, now, lifetime),
		ReasonCode: row.ReasonCode, RequestedAt: record.RequestedAt,
		StartedAt: timeOf(row.StartedAt), EndedAt: timeOf(row.EndedAt),
		EndReason: row.EndReason, ReviewState: row.ReviewState,
	}
}

/* ── central overrides ─────────────────────────────────────────────────── */

// centralOverrideEntry is the wire shape of one central override write
// (v2.yaml AdministrationCentralOverrideEntry). It carries the reason code
// and never the reason text.
type centralOverrideEntry struct {
	Kind           string               `json:"kind"`
	ID             int64                `json:"id"`
	OccurredAt     time.Time            `json:"occurred_at"`
	ActorUserID    *objectids.UserID    `json:"actor_user_id"`
	ActorName      *string              `json:"actor_name"`
	ActorEmail     *string              `json:"actor_email"`
	Source         *string              `json:"source"`
	CredentialKind *string              `json:"credential_kind"`
	Action         string               `json:"action"`
	HTTPMethod     *string              `json:"http_method"`
	HTTPRoute      *string              `json:"http_route"`
	StatusCode     *int16               `json:"status_code"`
	ProjectID      *objectids.ProjectID `json:"project_id"`
	ElevationID    *string              `json:"elevation_id"`
	ReasonCode     *string              `json:"reason_code"`
}

type centralOverrideHistory struct{ queries *sqlcgen.Queries }

func (centralOverrideHistory) Kind() string           { return HistoryKindCentralOverride }
func (centralOverrideHistory) ValidID(id string) bool { return validNumberID(id) }

// Matches: an override has no role name, so a role filter leaves it out.
func (centralOverrideHistory) Matches(filter HistoryFilter) bool { return filter.Role == nil }

func (s centralOverrideHistory) Count(ctx context.Context, filter HistoryFilter) (int64, error) {
	from, to := periodOf(filter)
	return s.queries.CountAccessHistoryCentralOverrides(ctx, sqlcgen.CountAccessHistoryCentralOverridesParams{
		UserID: objectids.PGOpt(filter.UserID), FromTime: from, ToTime: to,
	})
}

func (s centralOverrideHistory) Page(ctx context.Context, filter HistoryFilter, bound HistoryBound, limit int) ([]HistoryEntry, error) {
	from, to := periodOf(filter)
	beforeTime, beforeID := numberBound(bound)
	rows, err := s.queries.ListAccessHistoryCentralOverrides(ctx, sqlcgen.ListAccessHistoryCentralOverridesParams{
		UserID: objectids.PGOpt(filter.UserID), FromTime: from, ToTime: to,
		BeforeTime: beforeTime, BeforeID: beforeID, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]HistoryEntry, 0, len(rows))
	for _, row := range rows {
		at := row.Timestamp.Time.UTC()
		entry := centralOverrideEntry{
			Kind: HistoryKindCentralOverride, ID: row.ID, OccurredAt: at,
			ActorUserID: row.UserID, ActorName: row.ActorName, ActorEmail: row.ActorEmail,
			Source: sourceOfCredential(row.CredentialKind), CredentialKind: row.CredentialKind,
			Action: row.Action, HTTPMethod: row.HttpMethod, HTTPRoute: row.HttpRoute, StatusCode: row.StatusCode,
			ProjectID: objectids.FromPGOpt[objectids.ProjectID](row.ProjectGuid), ReasonCode: row.ReasonCode,
		}
		// A row with no account to resolve names its actor by the stored
		// label: actor_label from shared 0336 on (ADR-0058 E11.1b), the
		// user_email copy on an older row.
		if entry.ActorEmail == nil {
			entry.ActorEmail = row.ActorLabel
		}
		if entry.ActorEmail == nil {
			entry.ActorEmail = row.UserEmail
		}
		if row.ElevationID.Valid {
			id := uuid.UUID(row.ElevationID.Bytes).String()
			entry.ElevationID = &id
		}
		entries = append(entries, HistoryEntry{At: at, ID: strconv.FormatInt(row.ID, 10), Body: entry})
	}
	return entries, nil
}

/* ── access review exports ─────────────────────────────────────────────── */

// accessReviewEntry is the wire shape of one run of the access review export
// (v2.yaml AdministrationAccessReviewExportEntry): who ran it and when, the
// format, the sets with their row counts and the period, read from its audit
// row. An audit row whose action text this build cannot read keeps its row
// with no format and no sets.
type accessReviewEntry struct {
	Kind           string                              `json:"kind"`
	ID             int64                               `json:"id"`
	OccurredAt     time.Time                           `json:"occurred_at"`
	ActorUserID    *objectids.UserID                   `json:"actor_user_id"`
	ActorName      *string                             `json:"actor_name"`
	ActorEmail     *string                             `json:"actor_email"`
	Source         *string                             `json:"source"`
	CredentialKind *string                             `json:"credential_kind"`
	ActingRoles    []string                            `json:"acting_roles"`
	Format         *string                             `json:"format"`
	Sets           []entitlements.AccessReviewSetCount `json:"sets"`
	PeriodFrom     *time.Time                          `json:"period_from"`
	PeriodTo       *time.Time                          `json:"period_to"`
}

type accessReviewHistory struct{ queries *sqlcgen.Queries }

func (accessReviewHistory) Kind() string           { return HistoryKindAccessReviewExport }
func (accessReviewHistory) ValidID(id string) bool { return validNumberID(id) }

// Matches: an export has no role name, so a role filter leaves it out.
func (accessReviewHistory) Matches(filter HistoryFilter) bool { return filter.Role == nil }

func (s accessReviewHistory) Count(ctx context.Context, filter HistoryFilter) (int64, error) {
	from, to := periodOf(filter)
	return s.queries.CountAccessHistoryAccessReviews(ctx, sqlcgen.CountAccessHistoryAccessReviewsParams{
		UserID: objectids.PGOpt(filter.UserID), FromTime: from, ToTime: to,
	})
}

func (s accessReviewHistory) Page(ctx context.Context, filter HistoryFilter, bound HistoryBound, limit int) ([]HistoryEntry, error) {
	from, to := periodOf(filter)
	beforeTime, beforeID := numberBound(bound)
	rows, err := s.queries.ListAccessHistoryAccessReviews(ctx, sqlcgen.ListAccessHistoryAccessReviewsParams{
		UserID: objectids.PGOpt(filter.UserID), FromTime: from, ToTime: to,
		BeforeTime: beforeTime, BeforeID: beforeID, RowLimit: int32(limit),
	})
	if err != nil {
		return nil, err
	}
	entries := make([]HistoryEntry, 0, len(rows))
	for _, row := range rows {
		at := row.Timestamp.Time.UTC()
		entry := accessReviewEntry{
			Kind: HistoryKindAccessReviewExport, ID: row.ID, OccurredAt: at,
			ActorUserID: row.UserID, ActorName: row.ActorName, ActorEmail: row.ActorEmail,
			Source: sourceOfCredential(row.CredentialKind), CredentialKind: row.CredentialKind,
			ActingRoles: row.ActingRoles, Sets: []entitlements.AccessReviewSetCount{},
		}
		if entry.ActingRoles == nil {
			entry.ActingRoles = []string{}
		}
		if entry.ActorEmail == nil {
			entry.ActorEmail = row.ActorLabel
		}
		if summary, ok := entitlements.ParseAccessReviewAction(row.Action); ok {
			entry.Format, entry.Sets = &summary.Format, summary.Sets
			entry.PeriodFrom, entry.PeriodTo = summary.From, summary.To
		}
		entries = append(entries, HistoryEntry{At: at, ID: strconv.FormatInt(row.ID, 10), Body: entry})
	}
	return entries, nil
}

// sourceOfCredential names the credential of a write in the words of the grant
// history: `console` for a browser session, `scim` for a SCIM client and
// `api` for every other credential. An unrecorded kind is null, never a
// guess.
func sourceOfCredential(kind *string) *string {
	if kind == nil {
		return nil
	}
	source := rolegrants.SourceAPI
	switch *kind {
	case audit.CredentialKindSession, audit.CredentialKindForm, audit.CredentialKindSealed:
		source = rolegrants.SourceConsole
	case audit.CredentialKindSCIM:
		source = rolegrants.SourceSCIM
	}
	return &source
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func timeOf(at pgtype.Timestamptz) *time.Time {
	if !at.Valid {
		return nil
	}
	utc := at.Time.UTC()
	return &utc
}
