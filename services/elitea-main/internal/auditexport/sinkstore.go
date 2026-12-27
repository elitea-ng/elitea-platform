package auditexport

// The administrator export sinks (ADR-0058 section 6 "Sink registry",
// story E4.3a, issue 2390): the service functions below the admin routes
// (E4.3b, #2662).
//
// SinkService creates, changes, deletes and reads the records of origin
// administrator in elitea_runtime.audit_export_sinks, and their sealed
// secrets (sinkstore_seal.go). Every write is one transaction that:
//
//   - validates the definition through the sink type registry
//     (checkDefinitionFor), the filter (CheckFilter) and the operator
//     allowlist of targets (TargetPolicy.Check, E4.2), with the credentials
//     the sink would send with;
//   - writes the record, and its sealed secrets in the same transaction, so
//     the version that the relay rebuilds the sink on moves with them;
//   - writes one config.changed security audit event for the change, with
//     the names of the changed fields (never a value), marked with every
//     widening or narrowing change of the change table (RaiseSinkChange's
//     path), so platform.sink_changed or platform.control_disabled commit
//     with it; and one more event when a secret changed;
//   - applies the identity mode through the identity service's one path of
//     a mode change (setModeTx, E0.9b): under a pseudonymous deployment
//     default a sink set to identified needs security.signals.reidentify and
//     a stated reason, and a refusal writes nothing.
//
// The admin audit row (with the stated reason) is recorded after the
// commit, as every Recorder user does.
//
// The operator switch main.auditExport.administratorSinks.enabled
// (ELITEA_AUDIT_EXPORT_ADMIN_SINKS_ENABLED, default true): with it off,
// Create and Update answer administrator_sinks_disabled, the records are
// not delivered (the export's sink source leaves the origin out), and every
// read says so. Delete stays possible: it only narrows.
//
// A secret is write-only: a read says which secret names are set and when
// each changed, never a value. No error, log line or audit event carries a
// secret, a header value, a key or a ciphertext.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
)

// The actions of the administrator sink writes (config.changed events whose
// ResourceType is audit_export_sink and ResourceID the sink id).
const (
	ActionSinkCreated       = "audit_export.sink.created"
	ActionSinkUpdated       = "audit_export.sink.updated"
	ActionSinkDeleted       = "audit_export.sink.deleted"
	ActionSinkSecretChanged = "audit_export.sink.secret_changed"
)

// The stable codes of a SinkError.
const (
	SinkErrAdministratorSinksDisabled = "administrator_sinks_disabled"
	SinkErrNoActor                    = "sink_no_actor"
	SinkErrNotFound                   = "sink_not_found"
	SinkErrNotAdministrator           = "sink_not_administrator"
	SinkErrNameInvalid                = "sink_name_invalid"
	SinkErrNameTaken                  = "sink_name_taken"
	SinkErrTypeImmutable              = "sink_type_immutable"
	SinkErrInvalidDefinition          = "invalid_sink_definition"
	SinkErrTargetNotAllowed           = "sink_target_not_allowed"
	SinkErrCredentialNotApproved      = "sink_credential_not_approved"
	SinkErrFingerprintKeyUnavailable  = "sink_fingerprint_key_unavailable"
	SinkErrSecretUnknown              = "sink_secret_unknown"
	SinkErrSecretInvalid              = "sink_secret_invalid"
	SinkErrSecretRequired             = "sink_secret_required"
	SinkErrSecretKeyUnavailable       = "sink_secret_key_unavailable"
	SinkErrInvalidIdentityMode        = "invalid_identity_mode"
	SinkErrReidentifyForbidden        = "reidentify_forbidden"
	SinkErrReidentifyNeedsReason      = "reidentify_reason_required"
	SinkErrReasonTooLong              = "sink_reason_too_long"
)

// ErrSinkRefused is what every SinkError matches with errors.Is.
var ErrSinkRefused = errors.New("export sink change refused")

// SinkError is a refusal of the sink service with a stable code the routes
// map and the form shows (E4.3b, E4.17). Its message names the field or the
// secret, never a value.
type SinkError struct {
	Code    string
	Message string
	cause   error
}

func (e *SinkError) Error() string { return e.Message }

// Is makes every SinkError match ErrSinkRefused.
func (e *SinkError) Is(target error) bool { return target == ErrSinkRefused }

// Unwrap answers the sentinel behind the refusal (ErrReidentifyForbidden,
// ErrTargetNotAllowed, ...), nil for none.
func (e *SinkError) Unwrap() error { return e.cause }

func sinkError(code, message string, cause error) *SinkError {
	return &SinkError{Code: code, Message: message, cause: cause}
}

// SinkServiceDB is what the sink service needs of the pool.
type SinkServiceDB interface {
	TxBeginner
	RowQuerier
	RowsQuerier
}

// SinkService is the administrator sink service.
type SinkService struct {
	DB SinkServiceDB
	// Sealer seals the secrets; nil (no vault master key) refuses every
	// write that carries a secret with sink_secret_key_unavailable.
	Sealer *SinkSecretSealer
	// Identity is the identity-mode service (E0.9b): its guard and its one
	// path of a mode change, and its admin audit Recorder. Required.
	Identity *IdentityService
	// Targets is the current operator allowlist (E4.2); nil admits nothing.
	Targets func() TargetPolicy
	// Enabled is the operator switch; nil is on.
	Enabled func() bool
	// OperatorNames are the names the operator configuration defines (the
	// sinks file): an administrator cannot take one, even before the
	// operator record exists.
	OperatorNames func() []string
	// Appender defaults to securityaudit.NewPostgresAppender("elitea-main").
	Appender auditAppender
	// Now is the clock of a generated pseudonym key (tests).
	Now func() time.Time

	// backlogs keeps each sink's lag and backlog for a few seconds
	// (sink_backlog.go); nil reads them on every read.
	backlogs *backlogCache
}

// ErrSinkServiceIncomplete refuses a service without its database or an
// identity service built by NewIdentityService (which holds the admin
// audit Recorder).
var ErrSinkServiceIncomplete = errors.New("auditexport: the sink service needs a database and a complete identity service")

// NewSinkService answers svc when its database and identity service are
// set, else ErrSinkServiceIncomplete.
func NewSinkService(svc SinkService) (*SinkService, error) {
	if err := svc.complete(); err != nil {
		return nil, err
	}
	svc.backlogs = newBacklogCache(nil)
	return &svc, nil
}

func (s *SinkService) complete() error {
	if s == nil || s.DB == nil || s.Identity.complete() != nil {
		return ErrSinkServiceIncomplete
	}
	return nil
}

func (s *SinkService) enabled() bool { return s.Enabled == nil || s.Enabled() }

// SecretStatus says whether a sink secret is set and when it changed.
type SecretStatus struct {
	Name      string
	Set       bool
	UpdatedAt *time.Time
}

// The delivery states of a sink, as a read shows them.
const (
	SinkDeliveryActive                     = "active"
	SinkDeliveryDisabled                   = "disabled"
	SinkDeliveryAdministratorSinksDisabled = "administrator_sinks_disabled"
)

// AdminSink is a sink record as the service reads it: every field but the
// secret values, and the identity mode.
type AdminSink struct {
	ID             string
	Name           string
	Type           string
	Origin         string
	Target         string
	Format         string
	Framing        string
	MaxBatchBytes  *int
	AuthMode       string
	Options        map[string]any
	Enabled        bool
	Filter         StoredFilter
	SignalsEnabled *bool
	// IdentityMode is the record's identity mode, on every read.
	IdentityMode   string
	PseudonymKeyID string
	Version        int64
	// Secrets lists every secret name the type takes, set or not.
	Secrets   []SecretStatus
	CreatedBy *objectids.UserID
	UpdatedBy *objectids.UserID
	CreatedAt time.Time
	UpdatedAt time.Time
	// Delivery says whether the export delivers to the sink: active,
	// disabled (the record), or administrator_sinks_disabled (the operator
	// switch is off).
	Delivery string
	// Health is ok or paused (a refused credential, E4.16).
	Health         string
	PausedReason   *string
	PausedSince    *time.Time
	LastErrorClass *string
	LastErrorAt    *time.Time
	LastSuccessAt  *time.Time
	// DeadLetters is how many dead letters the sink holds; Redriving how
	// many of them wait for a re-drive.
	DeadLetters int64
	Redriving   int64
	// Backlog is the events waiting across the sink's stream positions and
	// LagSeconds the age of the oldest of them (sink_backlog.go), with the
	// detail per stream; nil while the sink has no position yet.
	Backlog        *int64
	LagSeconds     *int64
	BacklogStreams []SinkStreamBacklog
}

// SinkInput is a new administrator sink.
type SinkInput struct {
	Name          string
	Type          string
	Target        string
	Format        string
	Framing       string
	AuthMode      string
	MaxBatchBytes *int
	Options       map[string]any
	// Enabled nil is true.
	Enabled        *bool
	Filter         *StoredFilter
	ContentLevel   string
	SignalsEnabled *bool
	// IdentityMode "" is the default of an administrator sink
	// (DefaultIdentityMode over the deployment default).
	IdentityMode string
	// Secrets are the sealed secrets to store, by name.
	Secrets map[string]SinkSecret
	// Reason is the stated reason (required for identified under a
	// pseudonymous default); kept in the admin audit row only.
	Reason string
}

// FilterPatch is a change of a sink's filter: a nil field is left as it
// is, an empty list admits every value.
type FilterPatch struct {
	Sources     *[]string
	MinSeverity *string
	Categories  *[]string
	Projects    *[]objectids.ProjectID
	Types       *[]string
}

// apply returns f with the non-nil fields of p.
func (p FilterPatch) apply(f StoredFilter) StoredFilter {
	if p.Sources != nil {
		f.Sources = slices.Clone(*p.Sources)
	}
	if p.MinSeverity != nil {
		f.MinSeverity = *p.MinSeverity
	}
	if p.Categories != nil {
		f.Categories = slices.Clone(*p.Categories)
	}
	if p.Projects != nil {
		f.Projects = slices.Clone(*p.Projects)
	}
	if p.Types != nil {
		f.Types = slices.Clone(*p.Types)
	}
	return f
}

// SinkPatch is a change of an administrator sink: a nil field is left as
// it is. The name and the type do not change.
type SinkPatch struct {
	Type     *string
	Target   *string
	Format   *string
	Framing  *string
	AuthMode *string
	Options  *map[string]any
	Enabled  *bool
	// Filter changes only its non-nil fields; the other fields are kept.
	Filter         *FilterPatch
	ContentLevel   *string
	SignalsEnabled *bool
	IdentityMode   *string
	// Secrets are set or replaced; ClearSecrets are removed.
	Secrets      map[string]SinkSecret
	ClearSecrets []string
	Reason       string
}

const adminSinkColumns = `id::text, name, type, origin, coalesce(target, ''), format, framing, max_batch_bytes, auth_mode, options,
       enabled, coalesce(filter_sources, '{}'), min_severity, coalesce(filter_categories, '{}'), coalesce(filter_projects, '{}'),
       coalesce(filter_types, '{}'), content_level, signals_enabled, identity_mode, coalesce(pseudonym_key_id, ''), version,
       created_by, updated_by, created_at, updated_at, coalesce(project_id, '00000000-0000-0000-0000-000000000000'::uuid),
       health, paused_reason, paused_since, last_error_class, last_error_at, last_success_at,
       (SELECT count(*) FROM elitea_runtime.audit_export_dead_letters d WHERE d.sink = audit_export_sinks.name),
       (SELECT count(*) FROM elitea_runtime.audit_export_dead_letters d WHERE d.sink = audit_export_sinks.name
           AND d.redrive_requested_at IS NOT NULL)`

type sinkRow struct {
	AdminSink
	project objectids.ProjectID
}

// sinkRowID is the value that binds the id of a sink, as a caller names it, to the
// uuid column of the sink table. An id that is not a canonical GUID gives the nil
// GUID, which no sink has, so the read finds no row (as it did for any text) and
// never reaches the uuid cast of the database, which would raise an error.
func sinkRowID(id string) objectids.ObjectID {
	key, _ := objectids.Param[objectids.ObjectID](id)
	return key
}

func scanSinkRow(row interface{ Scan(dest ...any) error }) (sinkRow, error) {
	var (
		r         sinkRow
		options   []byte
		createdBy *objectids.UserID
		updated   *objectids.UserID
	)
	err := row.Scan(&r.ID, &r.Name, &r.Type, &r.Origin, &r.Target, &r.Format, &r.Framing, &r.MaxBatchBytes, &r.AuthMode, &options,
		&r.Enabled, &r.Filter.Sources, &r.Filter.MinSeverity, &r.Filter.Categories, &r.Filter.Projects,
		&r.Filter.Types, &r.Filter.ContentLevel, &r.SignalsEnabled, &r.IdentityMode, &r.PseudonymKeyID, &r.Version,
		&createdBy, &updated, &r.CreatedAt, &r.UpdatedAt, &r.project,
		&r.Health, &r.PausedReason, &r.PausedSince, &r.LastErrorClass, &r.LastErrorAt, &r.LastSuccessAt,
		&r.DeadLetters, &r.Redriving)
	if err != nil {
		return sinkRow{}, err
	}
	r.Options = map[string]any{}
	if len(options) > 0 {
		if err := json.Unmarshal(options, &r.Options); err != nil {
			return sinkRow{}, fmt.Errorf("sink %q: options are not a JSON object", r.Name)
		}
	}
	r.CreatedBy, r.UpdatedBy = createdBy, updated
	return r, nil
}

func (r sinkRow) state() SinkState {
	return SinkState{
		ID: r.ID, Name: r.Name, Origin: r.Origin, Project: r.project, Enabled: r.Enabled,
		Type: r.Type, Target: r.Target, Options: r.Options, Filter: r.Filter, SignalsEnabled: r.SignalsEnabled,
	}
}

func (r sinkRow) identity() SinkRecord {
	return SinkRecord{ID: r.ID, Name: r.Name, Origin: r.Origin, ProjectID: r.project, Mode: r.IdentityMode, KeyID: r.PseudonymKeyID}
}

// Get reads one sink record (any origin but the internal decode label).
func (s *SinkService) Get(ctx context.Context, sinkID string) (AdminSink, error) {
	if err := s.complete(); err != nil {
		return AdminSink{}, err
	}
	row, err := scanSinkRow(s.DB.QueryRow(ctx, `SELECT `+adminSinkColumns+`
  FROM elitea_runtime.audit_export_sinks WHERE id = $1 AND type <> 'internal'`, sinkRowID(sinkID)))
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminSink{}, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	if err != nil {
		return AdminSink{}, fmt.Errorf("read the export sink: %w", err)
	}
	out, err := s.withSecrets(ctx, []sinkRow{row})
	if err != nil {
		return AdminSink{}, err
	}
	return out[0], nil
}

// List reads every sink record (operator and administrator; not the
// internal decode label), by name.
func (s *SinkService) List(ctx context.Context) ([]AdminSink, error) {
	if err := s.complete(); err != nil {
		return nil, err
	}
	rows, err := s.DB.Query(ctx, `SELECT `+adminSinkColumns+`
  FROM elitea_runtime.audit_export_sinks WHERE type <> 'internal' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("read the export sinks: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sinkRow, error) { return scanSinkRow(row) })
	if err != nil {
		return nil, fmt.Errorf("read the export sinks: %w", err)
	}
	return s.withSecrets(ctx, records)
}

// withSecrets adds the secret status and the delivery state.
func (s *SinkService) withSecrets(ctx context.Context, records []sinkRow) ([]AdminSink, error) {
	ids := make([]string, len(records))
	for i, r := range records {
		ids[i] = r.ID
	}
	rows, err := s.DB.Query(ctx, `
SELECT sink_id::text, name, updated_at FROM elitea_runtime.audit_export_sink_secrets
 WHERE sink_id = ANY($1::text[]::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the export sink secrets: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedSecret, error) {
		var v storedSecret
		return v, row.Scan(&v.sink, &v.name, &v.at)
	})
	if err != nil {
		return nil, fmt.Errorf("read the export sink secrets: %w", err)
	}
	backlogs := sinkBacklogs(ctx, s.DB, s.backlogs, ids)
	enabled := s.enabled()
	out := make([]AdminSink, len(records))
	projectSinks := false
	for i, r := range records {
		out[i] = withBacklog(sinkView(r.AdminSink, stored, enabled), backlogs[r.ID])
		projectSinks = projectSinks || r.Origin == SinkOriginProject
	}
	if projectSinks {
		// A project sink is delivered only while the platform setting is on
		// (E4.13a): the administrator's list says so, as the project's does.
		settings, err := ReadProjectSinkSettings(ctx, s.DB)
		if err != nil {
			return nil, err
		}
		for i := range out {
			if out[i].Origin == SinkOriginProject && out[i].Delivery == SinkDeliveryActive && !settings.Enabled {
				out[i].Delivery = SinkDeliveryProjectSinksDisabled
			}
		}
	}
	return out, nil
}

// storedSecret is one stored secret's name and change time, never its
// value.
type storedSecret struct {
	sink, name string
	at         time.Time
}

// sinkView is the read model of one record: the record as stored (its
// identity mode included), the status of every secret its type takes, and
// whether the export delivers to it.
func sinkView(view AdminSink, stored []storedSecret, administratorSinks bool) AdminSink {
	view.Secrets = nil
	for _, name := range SealedSecretNames(view.Type) {
		status := SecretStatus{Name: name}
		for _, v := range stored {
			if v.sink == view.ID && v.name == name {
				at := v.at
				status.Set, status.UpdatedAt = true, &at
			}
		}
		view.Secrets = append(view.Secrets, status)
	}
	switch {
	case !view.Enabled:
		view.Delivery = SinkDeliveryDisabled
	case view.Origin == SinkOriginAdministrator && !administratorSinks:
		view.Delivery = SinkDeliveryAdministratorSinksDisabled
	default:
		view.Delivery = SinkDeliveryActive
	}
	return view
}

// checkActor refuses a write without an acting user or with a reason that
// is too long; it answers the trimmed reason.
func checkActor(actor SinkActor, reason string) (string, error) {
	if !actor.UserID.Valid() {
		return "", sinkError(SinkErrNoActor, "an export sink change needs the acting user", ErrNoActor)
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxIdentityReasonLength {
		return "", sinkError(SinkErrReasonTooLong, fmt.Sprintf("the reason is longer than %d characters", MaxIdentityReasonLength), nil)
	}
	return reason, nil
}

// checkSecrets validates the secrets of a write for def: known names, read
// by its auth mode, a value that parses (static headers by
// CheckStaticHeaders), and the sealer when any is set. It answers their
// plaintexts.
func (s *SinkService) checkSecrets(def SinkDefinition, set map[string]SinkSecret, cleared []string) (map[string][]byte, error) {
	typ := def.Type
	allowed := SealedSecretNames(typ)
	out := map[string][]byte{}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if !slices.Contains(allowed, name) {
			return nil, sinkError(SinkErrSecretUnknown, fmt.Sprintf("a sink of type %s takes the secrets %s, not %s", typ, strings.Join(allowed, ", "), safeName(name)), nil)
		}
		if sealedSecretUnread(def, name) {
			return nil, sinkError(SinkErrSecretUnknown, fmt.Sprintf("the secret %s is not read by authMode %s of type %s", name, def.AuthMode, typ), nil)
		}
		value := set[name].Reveal()
		if len(value) == 0 {
			return nil, sinkError(SinkErrSecretInvalid, fmt.Sprintf("the secret %s is empty; clear it instead", name), nil)
		}
		if err := parseSealedSecret(name, value); err != nil {
			return nil, sinkError(SinkErrSecretInvalid, fmt.Sprintf("the secret %s is not valid: %s", name, err.Error()), nil)
		}
		out[name] = value
	}
	for _, name := range cleared {
		if !slices.Contains(allowed, name) {
			return nil, sinkError(SinkErrSecretUnknown, fmt.Sprintf("a sink of type %s takes the secrets %s, not %s", typ, strings.Join(allowed, ", "), safeName(name)), nil)
		}
		if slices.Contains(requiredSealedSecretNames(def), name) {
			return nil, sinkError(SinkErrSecretRequired, fmt.Sprintf("the secret %s is required for type %s with authMode %s; replace it instead", name, typ, def.AuthMode), nil)
		}
		if _, ok := set[name]; ok {
			return nil, sinkError(SinkErrSecretInvalid, fmt.Sprintf("the secret %s is both set and cleared", name), nil)
		}
	}
	if len(out) > 0 && s.Sealer == nil {
		return nil, sinkError(SinkErrSecretKeyUnavailable, ErrSinkSecretKeyUnavailable.Error(), ErrSinkSecretKeyUnavailable)
	}
	return out, nil
}

// checkRequiredSecrets refuses a write that leaves def without a secret its
// auth mode reads.
func checkRequiredSecrets(def SinkDefinition, secrets map[string][]byte) error {
	for _, name := range requiredSealedSecretNames(def) {
		if len(secrets[name]) == 0 {
			return sinkError(SinkErrSecretRequired, fmt.Sprintf("the secret %s is required for type %s with authMode %s", name, def.Type, def.AuthMode), nil)
		}
	}
	return nil
}

// safeName is a refused secret name for an error: the name if it is in the
// name grammar, else a placeholder (a caller could put a value there).
func safeName(name string) string {
	if secretNameRe(name) {
		return name
	}
	return "an unknown name"
}

func secretNameRe(name string) bool {
	if name == "" || len(name) > 32 || name[0] < 'a' || name[0] > 'z' {
		return false
	}
	for _, c := range name {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// checkTarget runs the operator allowlist check of E4.2.
func (s *SinkService) checkTarget(origin string, def SinkDefinition, secrets map[string][]byte) error {
	policy := TargetPolicy{}
	if s.Targets != nil {
		policy = s.Targets()
	}
	err := policy.Check(TargetSink{Origin: origin, Type: def.Type, Target: def.Target, AuthMode: def.AuthMode, Options: def.Options,
		Credentials: sinkCredentials(def, secrets)})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrTargetNotAllowed):
		return sinkError(SinkErrTargetNotAllowed, err.Error(), ErrTargetNotAllowed)
	case errors.Is(err, ErrCredentialNotApproved):
		return sinkError(SinkErrCredentialNotApproved, err.Error(), ErrCredentialNotApproved)
	case errors.Is(err, ErrNoFingerprintKey):
		return sinkError(SinkErrFingerprintKeyUnavailable, err.Error(), ErrNoFingerprintKey)
	case errors.Is(err, errDefinition):
		return sinkError(SinkErrInvalidDefinition, err.Error(), errDefinition)
	default:
		return err
	}
}

func definitionRefusal(err error) error {
	if errors.Is(err, errDefinition) {
		return sinkError(SinkErrInvalidDefinition, err.Error(), errDefinition)
	}
	return err
}

// identityRefusal maps a refusal of the identity guard to its code.
func identityRefusal(err error) error {
	switch {
	case errors.Is(err, ErrReidentifyForbidden):
		return sinkError(SinkErrReidentifyForbidden, err.Error(), ErrReidentifyForbidden)
	case errors.Is(err, ErrReidentifyNeedsReason):
		return sinkError(SinkErrReidentifyNeedsReason, err.Error(), ErrReidentifyNeedsReason)
	default:
		return err
	}
}

const insertAdminSinkSQL = `
INSERT INTO elitea_runtime.audit_export_sinks
    (name, type, enabled, seeded_fresh, target, format, framing, max_batch_bytes, auth_mode, options,
     identity_mode, signals_enabled, filter_sources, min_severity, filter_categories, filter_projects, filter_types,
     content_level, created_by, updated_by, origin, project_id)
VALUES ($1, $2, $3, NULL, $4, $5, $6, $7, $8, $9::jsonb, $10, $11, $12, $13, $14, $15, $16, $17, $18, $18, $19, nullif($20::uuid, '00000000-0000-0000-0000-000000000000'::uuid))
RETURNING ` + adminSinkColumns

// sinkOwner is who a record belongs to: the administrator (project 0) or
// one project (origin project, E4.13a).
type sinkOwner struct {
	origin  string
	project objectids.ProjectID
}

var administratorOwner = sinkOwner{origin: SinkOriginAdministrator}

// matches reports whether a stored record belongs to o.
func (o sinkOwner) matches(r sinkRow) bool {
	return r.Origin == o.origin && r.project == o.project
}

// Create creates an administrator sink and answers it as stored.
func (s *SinkService) Create(ctx context.Context, in SinkInput, actor SinkActor) (AdminSink, error) {
	if err := s.complete(); err != nil {
		return AdminSink{}, err
	}
	if _, err := checkActor(actor, in.Reason); err != nil {
		return AdminSink{}, err
	}
	if !s.enabled() {
		return AdminSink{}, sinkError(SinkErrAdministratorSinksDisabled, "administrator export sinks are disabled by the operator (main.auditExport.administratorSinks.enabled)", nil)
	}
	if !sinkNameRe.MatchString(in.Name) {
		return AdminSink{}, sinkError(SinkErrNameInvalid, "the sink name must be 1 to 64 lower-case letters, digits or '_'", nil)
	}
	if IsProjectSinkName(in.Name) {
		// The stored names of project sinks (p<project>_<name>, E4.13a):
		// an administrator sink never takes one, so a name in a listing
		// never passes for a project's sink.
		return AdminSink{}, sinkError(SinkErrNameInvalid, "the sink name must not start with p, digits and '_': that form names project sinks", nil)
	}
	var operator []string
	if s.OperatorNames != nil {
		operator = s.OperatorNames()
	}
	if isReservedSinkName(in.Name, operator) {
		return AdminSink{}, sinkError(SinkErrNameTaken, fmt.Sprintf("the sink name %s is taken by an operator sink", in.Name), nil)
	}
	return s.create(ctx, administratorOwner, in, actor, "")
}

// create writes a new record of owner, after the checks every origin
// shares. projectCeiling is the identity ceiling of a project sink ("" for
// an administrator sink).
func (s *SinkService) create(ctx context.Context, owner sinkOwner, in SinkInput, actor SinkActor, projectCeiling string) (AdminSink, error) {
	reason, err := checkActor(actor, in.Reason)
	if err != nil {
		return AdminSink{}, err
	}
	def := SinkDefinition{Name: in.Name, Type: in.Type, Target: in.Target, Format: in.Format, Framing: in.Framing,
		AuthMode: in.AuthMode, MaxBatchBytes: in.MaxBatchBytes, Options: maps.Clone(in.Options)}
	if err := checkDefinitionFor(owner.origin, &def); err != nil {
		return AdminSink{}, definitionRefusal(err)
	}
	filter := DefaultStoredFilter()
	if in.Filter != nil {
		filter = *in.Filter
	}
	filter.ContentLevel = in.ContentLevel
	if err := CheckFilter(&filter); err != nil {
		return AdminSink{}, definitionRefusal(err)
	}
	if in.IdentityMode != "" && !slices.Contains(IdentityModes(), in.IdentityMode) {
		return AdminSink{}, sinkError(SinkErrInvalidIdentityMode, ErrInvalidIdentityMode.Error(), ErrInvalidIdentityMode)
	}
	secrets, err := s.checkSecrets(def, in.Secrets, nil)
	if err != nil {
		return AdminSink{}, err
	}
	if err := checkRequiredSecrets(def, secrets); err != nil {
		return AdminSink{}, err
	}
	if err := s.checkTarget(owner.origin, def, secrets); err != nil {
		return AdminSink{}, err
	}
	deploymentDefault, err := DeploymentDefaultIdentityMode(ctx, s.DB)
	if err != nil {
		return AdminSink{}, err
	}
	newMode, err := DefaultIdentityMode(owner.origin, def.Name, deploymentDefault, projectCeiling)
	if err != nil {
		return AdminSink{}, err
	}
	mode := newMode
	if in.IdentityMode != "" {
		mode = in.IdentityMode
	}
	// A project sink always holds a sealed pseudonym key: a lowered identity
	// ceiling makes it pseudonymous at send (E4.13a), whatever its mode.
	needsKey := mode == IdentityPseudonymous || owner.origin == SinkOriginProject
	if needsKey && s.Sealer == nil {
		return AdminSink{}, sinkError(SinkErrSecretKeyUnavailable, "a pseudonymous sink needs a sealed pseudonym key: "+ErrSinkSecretKeyUnavailable.Error(), ErrSinkSecretKeyUnavailable)
	}
	options, err := json.Marshal(def.Options)
	if err != nil {
		return AdminSink{}, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	appender, err := s.Identity.appender()
	if err != nil {
		return AdminSink{}, err
	}
	var (
		created  sinkRow
		modeNote string
	)
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		created, err = scanSinkRow(tx.QueryRow(ctx, insertAdminSinkSQL, def.Name, def.Type, enabled, def.Target, def.Format,
			def.Framing, def.MaxBatchBytes, def.AuthMode, string(options), newMode, in.SignalsEnabled,
			filter.Sources, filter.MinSeverity, filter.Categories, filter.Projects, filter.Types, filter.ContentLevel, actor.UserID,
			owner.origin, owner.project))
		if isUniqueViolation(err) {
			return sinkError(SinkErrNameTaken, fmt.Sprintf("the sink name %s is taken", def.Name), nil)
		}
		if err != nil {
			return fmt.Errorf("create the export sink: %w", err)
		}
		changed, err := s.writeSecrets(ctx, tx, created.ID, secrets, nil, actor)
		if err != nil {
			return err
		}
		if needsKey {
			generated, err := s.ensurePseudonymKey(ctx, tx, created.ID, secrets, actor)
			if err != nil {
				return err
			}
			changed = append(changed, generated...)
		}
		fields := []string{"name", "type", "target", "format", "framing", "auth_mode", "options", "enabled", "filter", "content_level", "identity_mode"}
		if in.SignalsEnabled != nil {
			fields = append(fields, "signals_enabled")
		}
		after := created.state()
		if _, err := appendSinkWrite(ctx, tx, appender, sinkWrite{action: ActionSinkCreated, actor: actor, after: &after,
			always: true, reasonStated: reason != "", codes: fieldCodes(fields)}); err != nil {
			return err
		}
		if err := s.secretEvent(ctx, tx, appender, after, actor, changed); err != nil {
			return err
		}
		if mode != newMode {
			modeNote, err = s.Identity.setModeTx(ctx, tx, appender, created.identity(), mode, actor, reason)
			if err != nil {
				return identityRefusal(err)
			}
		}
		return nil
	})
	if err != nil {
		return AdminSink{}, err
	}
	s.Identity.recordAdminAudit(ctx, actor, created.identity(), "created export sink "+created.Name, reason)
	s.Identity.recordAdminAudit(ctx, actor, created.identity(), modeNote, reason)
	return s.Get(ctx, created.ID)
}

// lockOwnedSink reads owner's record for a write. A project sink of
// another project, or any record that is not a project's, reads as not
// found to a project owner: its existence is not told.
func lockOwnedSink(ctx context.Context, tx pgx.Tx, sinkID string, owner sinkOwner) (sinkRow, error) {
	row, err := scanSinkRow(tx.QueryRow(ctx, `SELECT `+adminSinkColumns+`
  FROM elitea_runtime.audit_export_sinks WHERE id = $1 AND type <> 'internal' FOR UPDATE`, sinkRowID(sinkID)))
	if errors.Is(err, pgx.ErrNoRows) {
		return sinkRow{}, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	if err != nil {
		return sinkRow{}, fmt.Errorf("read the export sink: %w", err)
	}
	if owner.origin == SinkOriginProject && !owner.matches(row) {
		return sinkRow{}, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	if !owner.matches(row) {
		return sinkRow{}, sinkError(SinkErrNotAdministrator, "only an administrator sink is changed here; an operator sink is changed in the chart values, a project sink by its project", nil)
	}
	return row, nil
}

// updateAdminSinkSQL changes a record's columns but enabled: the app role
// has no UPDATE of enabled (shared 0392, issue 3683), so Update sets it through
// audit_export_sink_enable or audit_export_sink_disable after the change's
// security audit event.
const updateAdminSinkSQL = `
UPDATE elitea_runtime.audit_export_sinks
   SET target = $2, format = $3, framing = $4, auth_mode = $5, options = $6::jsonb,
       filter_sources = $7, min_severity = $8, filter_categories = $9, filter_projects = $10, filter_types = $11,
       content_level = $12, signals_enabled = $13, updated_by = $14, updated_at = clock_timestamp(),
       version = version + CASE WHEN $15::boolean THEN 1 ELSE 0 END,
       pseudonym_key_id = CASE WHEN $16::boolean THEN NULL ELSE pseudonym_key_id END
 WHERE id = $1::uuid
RETURNING ` + adminSinkColumns

// Update changes an administrator sink and answers it as stored. A patch
// that changes nothing writes nothing.
func (s *SinkService) Update(ctx context.Context, sinkID string, patch SinkPatch, actor SinkActor) (AdminSink, error) {
	if err := s.complete(); err != nil {
		return AdminSink{}, err
	}
	if _, err := checkActor(actor, patch.Reason); err != nil {
		return AdminSink{}, err
	}
	if !s.enabled() {
		return AdminSink{}, sinkError(SinkErrAdministratorSinksDisabled, "administrator export sinks are disabled by the operator (main.auditExport.administratorSinks.enabled)", nil)
	}
	return s.update(ctx, administratorOwner, sinkID, patch, actor, nil)
}

// sinkWriteCheck refuses a change of a locked record before anything is
// written (a project sink's ceilings, E4.13a); nil checks nothing.
type sinkWriteCheck func(ctx context.Context, tx pgx.Tx, before sinkRow, def SinkDefinition, filter StoredFilter, mode string) error

// update changes owner's record, after the checks every origin shares.
func (s *SinkService) update(ctx context.Context, owner sinkOwner, sinkID string, patch SinkPatch, actor SinkActor, check sinkWriteCheck) (AdminSink, error) {
	reason, err := checkActor(actor, patch.Reason)
	if err != nil {
		return AdminSink{}, err
	}
	if patch.IdentityMode != nil && !slices.Contains(IdentityModes(), *patch.IdentityMode) {
		return AdminSink{}, sinkError(SinkErrInvalidIdentityMode, ErrInvalidIdentityMode.Error(), ErrInvalidIdentityMode)
	}
	if len(patch.Secrets) > 0 && s.Sealer == nil {
		// Fail closed before the transaction: nothing is read or written.
		return AdminSink{}, sinkError(SinkErrSecretKeyUnavailable, ErrSinkSecretKeyUnavailable.Error(), ErrSinkSecretKeyUnavailable)
	}
	appender, err := s.Identity.appender()
	if err != nil {
		return AdminSink{}, err
	}
	var (
		before, after sinkRow
		fields        []string
		modeNote      string
		wrote         bool
	)
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		before, err = lockOwnedSink(ctx, tx, sinkID, owner)
		if err != nil {
			return err
		}
		if patch.Type != nil && *patch.Type != before.Type {
			return sinkError(SinkErrTypeImmutable, "the type of a sink does not change; create a new sink", nil)
		}
		def, filter, enabled, signals := applyPatch(before, patch)
		if err := checkDefinitionFor(owner.origin, &def); err != nil {
			return definitionRefusal(err)
		}
		if err := CheckFilter(&filter); err != nil {
			return definitionRefusal(err)
		}
		if check != nil {
			mode := before.IdentityMode
			if patch.IdentityMode != nil {
				mode = *patch.IdentityMode
			}
			if err := check(ctx, tx, before, def, filter, mode); err != nil {
				return err
			}
		}
		set, err := s.checkSecrets(def, patch.Secrets, patch.ClearSecrets)
		if err != nil {
			return err
		}
		merged, err := s.mergedSecrets(ctx, tx, before.ID, set, patch.ClearSecrets)
		if err != nil {
			return err
		}
		defer clearSecrets(merged)
		// A changed auth mode must find every secret it reads (a switch to
		// static_header with no sealed headers is refused, never half-built).
		// Without the sealer the stored secrets cannot be opened, so the
		// check reads which ones are stored: a disable still works while the
		// vault master key is missing.
		present := merged
		if s.Sealer == nil {
			if present, err = storedSecretNames(ctx, tx, before.ID, patch.ClearSecrets); err != nil {
				return err
			}
		}
		if err := checkRequiredSecrets(def, present); err != nil {
			return err
		}
		// The allowlist is checked when the write changes where or how the
		// sink sends and the sink stays enabled. A narrowing write (disable, a
		// tighter filter) of a sink whose target left the list still works:
		// the export refuses its sends anyway.
		if enabled && (deliveryChanged(before, def) || len(set) > 0 || len(patch.ClearSecrets) > 0 || !before.Enabled) {
			if err := s.checkTarget(owner.origin, def, merged); err != nil {
				return err
			}
		}
		fields = changedFields(before, def, filter, enabled, signals)
		changedSecrets, err := s.writeSecrets(ctx, tx, before.ID, set, patch.ClearSecrets, actor)
		if err != nil {
			return err
		}
		mode := before.IdentityMode
		if patch.IdentityMode != nil {
			mode = *patch.IdentityMode
		}
		if mode == IdentityPseudonymous || owner.origin == SinkOriginProject {
			if s.Sealer == nil && len(merged[SecretPseudonymKey]) == 0 {
				return sinkError(SinkErrSecretKeyUnavailable, "a pseudonymous sink needs a sealed pseudonym key: "+ErrSinkSecretKeyUnavailable.Error(), ErrSinkSecretKeyUnavailable)
			}
			generated, err := s.ensurePseudonymKey(ctx, tx, before.ID, merged, actor)
			if err != nil {
				return err
			}
			changedSecrets = append(changedSecrets, generated...)
		}
		if len(fields) == 0 && len(changedSecrets) == 0 && mode == before.IdentityMode {
			after = before
			return nil
		}
		wrote = true
		options, err := json.Marshal(def.Options)
		if err != nil {
			return err
		}
		after, err = scanSinkRow(tx.QueryRow(ctx, updateAdminSinkSQL, before.ID, def.Target, def.Format, def.Framing, def.AuthMode,
			string(options), filter.Sources, filter.MinSeverity, filter.Categories, filter.Projects, filter.Types,
			filter.ContentLevel, signals, actor.UserID, len(changedSecrets) > 0, pseudonymKeyReplaced(changedSecrets)))
		if err != nil {
			return fmt.Errorf("change the export sink: %w", err)
		}
		after.Enabled = enabled
		b, a := before.state(), after.state()
		if len(fields) > 0 {
			if _, err := appendSinkWrite(ctx, tx, appender, sinkWrite{action: ActionSinkUpdated, actor: actor, before: &b, after: &a,
				always: true, reasonStated: reason != "", codes: fieldCodes(fields)}); err != nil {
				return err
			}
		}
		if enabled != before.Enabled {
			// After the event: a disable needs it in this transaction. The
			// record is locked (lockOwnedSink) and not internal, so the
			// function changes it; one that does not is refused, never
			// answered as changed.
			statement := disableSinkSQL
			if enabled {
				statement = enableSinksByIDSQL
			}
			var changed bool
			if err := tx.QueryRow(ctx, statement, before.ID).Scan(&changed); err != nil {
				return fmt.Errorf("change the export sink: %w", err)
			}
			if !changed {
				return fmt.Errorf("change the export sink: the record's enabled flag did not change")
			}
			if after, err = scanSinkRow(tx.QueryRow(ctx, sinkRowByIDSQL, before.ID)); err != nil {
				return fmt.Errorf("read the changed export sink: %w", err)
			}
		}
		if err := s.secretEvent(ctx, tx, appender, a, actor, changedSecrets); err != nil {
			return err
		}
		if mode != before.IdentityMode {
			modeNote, err = s.Identity.setModeTx(ctx, tx, appender, after.identity(), mode, actor, reason)
			if err != nil {
				return identityRefusal(err)
			}
		}
		return nil
	})
	if err != nil {
		return AdminSink{}, err
	}
	if wrote {
		action := "changed export sink " + after.Name
		if len(fields) > 0 {
			action += " (" + strings.Join(fields, ", ") + ")"
		}
		s.Identity.recordAdminAudit(ctx, actor, after.identity(), action, reason)
		s.Identity.recordAdminAudit(ctx, actor, after.identity(), modeNote, reason)
	}
	return s.Get(ctx, after.ID)
}

// deliveryChanged reports whether def changes where or how the sink sends:
// its target, options (the private egress names), auth mode, format or
// framing.
func deliveryChanged(before sinkRow, def SinkDefinition) bool {
	if before.Target != def.Target || before.AuthMode != def.AuthMode || before.Format != def.Format || before.Framing != def.Framing {
		return true
	}
	b, _ := json.Marshal(before.Options)
	a, _ := json.Marshal(def.Options)
	return string(b) != string(a)
}

// pseudonymKeyReplaced reports whether a write set, cleared or generated
// the sealed pseudonym key document. The pinned key id of an earlier
// rotation then names a key the new document may not hold, so the pin is
// released: the sink uses the newest key of its document.
func pseudonymKeyReplaced(changes []secretChange) bool {
	return slices.ContainsFunc(changes, func(c secretChange) bool { return c.name == SecretPseudonymKey })
}

// storedSecretNames answers the secrets a sink stores, after cleared, as
// present markers with no value (for the required check without the
// sealer).
func storedSecretNames(ctx context.Context, tx pgx.Tx, sinkID string, cleared []string) (map[string][]byte, error) {
	rows, err := tx.Query(ctx, `SELECT name FROM elitea_runtime.audit_export_sink_secrets WHERE sink_id = $1::uuid`, sinkID)
	if err != nil {
		return nil, fmt.Errorf("read the export sink secret names: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the export sink secret names: %w", err)
	}
	out := map[string][]byte{}
	for _, name := range names {
		if !slices.Contains(cleared, name) {
			out[name] = []byte{1}
		}
	}
	return out, nil
}

// applyPatch answers the definition, filter, switch and signal switch a
// patch gives over before.
func applyPatch(before sinkRow, patch SinkPatch) (SinkDefinition, StoredFilter, bool, *bool) {
	def := SinkDefinition{Name: before.Name, Type: before.Type, Target: before.Target, Format: before.Format,
		Framing: before.Framing, AuthMode: before.AuthMode, MaxBatchBytes: before.MaxBatchBytes, Options: maps.Clone(before.Options)}
	pick := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	pick(&def.Target, patch.Target)
	pick(&def.Format, patch.Format)
	pick(&def.Framing, patch.Framing)
	if patch.Format != nil && patch.Framing == nil && *patch.Format == FormatOCSF && def.Framing == FramingEnvelope {
		// A switch to ocsf that names no framing takes ocsf's default: the
		// stored envelope (elitea's default) cannot hold OCSF events.
		def.Framing = FramingJSONArray
	}
	pick(&def.AuthMode, patch.AuthMode)
	if patch.Options != nil {
		def.Options = maps.Clone(*patch.Options)
	}
	filter := before.Filter
	if patch.Filter != nil {
		filter = patch.Filter.apply(filter)
	}
	pick(&filter.ContentLevel, patch.ContentLevel)
	enabled := before.Enabled
	if patch.Enabled != nil {
		enabled = *patch.Enabled
	}
	signals := before.SignalsEnabled
	if patch.SignalsEnabled != nil {
		v := *patch.SignalsEnabled
		signals = &v
	}
	return def, filter, enabled, signals
}

// changedFields names the fields a write changes, in a fixed order.
func changedFields(before sinkRow, def SinkDefinition, filter StoredFilter, enabled bool, signals *bool) []string {
	var out []string
	add := func(name string, changed bool) {
		if changed {
			out = append(out, name)
		}
	}
	add("target", before.Target != def.Target)
	add("format", before.Format != def.Format)
	add("framing", before.Framing != def.Framing)
	add("auth_mode", before.AuthMode != def.AuthMode)
	beforeOptions, _ := json.Marshal(before.Options)
	afterOptions, _ := json.Marshal(def.Options)
	add("options", string(beforeOptions) != string(afterOptions))
	add("enabled", before.Enabled != enabled)
	b := before.Filter
	add("filter", b.MinSeverity != filter.MinSeverity || !slices.Equal(nonNil(b.Sources), nonNil(filter.Sources)) ||
		!slices.Equal(nonNil(b.Categories), nonNil(filter.Categories)) || !slices.Equal(nonNil(b.Projects), nonNil(filter.Projects)) ||
		!slices.Equal(nonNil(b.Types), nonNil(filter.Types)))
	add("content_level", b.ContentLevel != filter.ContentLevel)
	add("signals_enabled", (before.SignalsEnabled == nil) != (signals == nil) ||
		(before.SignalsEnabled != nil && signals != nil && *before.SignalsEnabled != *signals))
	return out
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func fieldCodes(fields []string) []string {
	out := make([]string, len(fields))
	for i, f := range fields {
		out[i] = "field:" + f
	}
	return out
}

// mergedSecrets answers the secrets a sink holds after a write: the stored
// ones (opened), with set replacing and cleared removing.
func (s *SinkService) mergedSecrets(ctx context.Context, tx pgx.Tx, sinkID string, set map[string][]byte, cleared []string) (map[string][]byte, error) {
	out := map[string][]byte{}
	if s.Sealer != nil {
		stored, err := s.Sealer.openSinkSecrets(ctx, tx, sinkID)
		if err != nil {
			return nil, err
		}
		out = stored
	}
	for _, name := range cleared {
		clear(out[name])
		delete(out, name)
	}
	for name, value := range set {
		clear(out[name])
		out[name] = append([]byte(nil), value...)
	}
	return out, nil
}

// secretChange is one secret write: its name and what happened to it.
type secretChange struct {
	name string
	kind string // set, cleared, generated
}

// writeSecrets seals and stores set and deletes cleared, in tx.
func (s *SinkService) writeSecrets(ctx context.Context, tx pgx.Tx, sinkID string, set map[string][]byte, cleared []string, actor SinkActor) ([]secretChange, error) {
	var out []secretChange
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if err := s.Sealer.putSinkSecret(ctx, tx, sinkID, name, set[name], actor.UserID); err != nil {
			if errors.Is(err, ErrSinkSecretKeyUnavailable) {
				return nil, sinkError(SinkErrSecretKeyUnavailable, err.Error(), err)
			}
			return nil, err
		}
		out = append(out, secretChange{name: name, kind: "set"})
	}
	for _, name := range cleared {
		tag, err := tx.Exec(ctx, `DELETE FROM elitea_runtime.audit_export_sink_secrets WHERE sink_id = $1::uuid AND name = $2`, sinkID, name)
		if err != nil {
			return nil, fmt.Errorf("clear the export sink secret %s: %w", name, err)
		}
		if tag.RowsAffected() > 0 {
			out = append(out, secretChange{name: name, kind: "cleared"})
		}
	}
	return out, nil
}

// ensurePseudonymKey stores a generated pseudonym key for a pseudonymous
// sink that has none (held answers the secrets the sink holds or is given
// in this write).
func (s *SinkService) ensurePseudonymKey(ctx context.Context, tx pgx.Tx, sinkID string, held map[string][]byte, actor SinkActor) ([]secretChange, error) {
	if len(held[SecretPseudonymKey]) > 0 {
		return nil, nil
	}
	document, _, err := newPseudonymKeyDocument(nil, s.now())
	if err != nil {
		return nil, err
	}
	defer clear(document)
	if err := s.Sealer.putSinkSecret(ctx, tx, sinkID, SecretPseudonymKey, document, actor.UserID); err != nil {
		if errors.Is(err, ErrSinkSecretKeyUnavailable) {
			return nil, sinkError(SinkErrSecretKeyUnavailable, err.Error(), err)
		}
		return nil, err
	}
	return []secretChange{{name: SecretPseudonymKey, kind: "generated"}}, nil
}

func (s *SinkService) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// secretEvent writes the one config.changed event of a write's secret
// changes: the names and what happened, never a value.
func (s *SinkService) secretEvent(ctx context.Context, tx pgx.Tx, appender auditAppender, state SinkState, actor SinkActor, changes []secretChange) error {
	if len(changes) == 0 {
		return nil
	}
	codes := []string{reasonSinkOrigin + state.Origin}
	for _, c := range changes {
		codes = append(codes, "secret:"+c.name, "secret_"+c.kind+":"+c.name)
	}
	event := sinkChangeEvent(ActionSinkSecretChanged, state, actor, codes)
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("append the sink secret audit event: %w", err)
	}
	return nil
}

// Delete deletes an administrator sink: the row first, so its positions
// (and so any hold on retention), checkpoints and secrets go with it in the
// same transaction (ON DELETE CASCADE). Its dead letters stay and follow
// the retention of their class (E11.3).
func (s *SinkService) Delete(ctx context.Context, sinkID string, actor SinkActor, reason string) error {
	if err := s.complete(); err != nil {
		return err
	}
	return s.delete(ctx, administratorOwner, sinkID, actor, reason)
}

// delete deletes owner's record (row first; its positions, checkpoints
// and secrets cascade).
func (s *SinkService) delete(ctx context.Context, owner sinkOwner, sinkID string, actor SinkActor, reason string) error {
	reason, err := checkActor(actor, reason)
	if err != nil {
		return err
	}
	appender, err := s.Identity.appender()
	if err != nil {
		return err
	}
	var gone sinkRow
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		gone, err = lockOwnedSink(ctx, tx, sinkID, owner)
		if err != nil {
			return err
		}
		// The event first: the owner function deletes the record only with
		// it in this transaction (shared 0392, issue 3683).
		before := gone.state()
		if _, err := appendSinkWrite(ctx, tx, appender, sinkWrite{action: ActionSinkDeleted, actor: actor, before: &before,
			always: true, reasonStated: reason != ""}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, deleteSinkSQL, gone.ID); err != nil {
			return fmt.Errorf("delete the export sink: %w", err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	s.Identity.recordAdminAudit(ctx, actor, gone.identity(), "deleted export sink "+gone.Name, reason)
	return nil
}

// pseudonymKeyBytes is the size of a generated pseudonym key.
const pseudonymKeyBytes = 32

// newPseudonymKeyDocument answers a pseudonym key document holding a new
// random key and the newest key of keep (at most two keys, as a key file
// holds), and the new key's id. The caller clears the document.
func newPseudonymKeyDocument(keep []keys.SymmetricKey, now time.Time) ([]byte, string, error) {
	raw := make([]byte, pseudonymKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return nil, "", fmt.Errorf("generate a pseudonym key: %w", err)
	}
	defer clear(raw)
	idBytes := make([]byte, 6)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, "", fmt.Errorf("generate a pseudonym key id: %w", err)
	}
	type entry struct {
		ID      string `json:"id"`
		Secret  string `json:"secret"`
		Created string `json:"created"`
	}
	created := now.UTC().Truncate(time.Second)
	var doc struct {
		Keys []entry `json:"keys"`
	}
	if len(keep) > 0 {
		newest := keep[0]
		for _, k := range keep[1:] {
			if k.Created.After(newest.Created) {
				newest = k
			}
		}
		doc.Keys = append(doc.Keys, entry{ID: newest.ID, Secret: string(newest.Secret), Created: newest.Created.UTC().Format(time.RFC3339)})
		if !created.After(newest.Created) {
			created = newest.Created.UTC().Truncate(time.Second).Add(time.Second)
		}
	}
	id := "pk-" + hex.EncodeToString(idBytes)
	doc.Keys = append(doc.Keys, entry{ID: id, Secret: hex.EncodeToString(raw), Created: created.Format(time.RFC3339)})
	out, err := json.Marshal(doc)
	for i := range doc.Keys {
		doc.Keys[i].Secret = ""
	}
	if err != nil {
		return nil, "", err
	}
	return out, id, nil
}

// rotateSealedPseudonymKey stores a document with a new key beside the one
// in effect, for a rotation (SealedPseudonymKeyStore.NextKey), and answers
// the new key's id.
func rotateSealedPseudonymKey(ctx context.Context, tx pgx.Tx, sealer *SinkSecretSealer, sink SinkRecord, held []keys.SymmetricKey, now time.Time) (string, error) {
	keep := held
	if len(held) > 0 {
		if current, ok := keyInEffect(held, sink.KeyID); ok {
			keep = []keys.SymmetricKey{current}
		}
	}
	document, id, err := newPseudonymKeyDocument(keep, now)
	if err != nil {
		return "", err
	}
	defer clear(document)
	if err := sealer.putSinkSecret(ctx, tx, sink.ID, SecretPseudonymKey, document, objectids.UserID{}); err != nil {
		return "", err
	}
	// The relay rebuilds the sink with its new key (the version moves).
	if _, err := tx.Exec(ctx, `UPDATE elitea_runtime.audit_export_sinks SET version = version + 1 WHERE id = $1::uuid`, sink.ID); err != nil {
		return "", fmt.Errorf("move the export sink version: %w", err)
	}
	return id, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}
