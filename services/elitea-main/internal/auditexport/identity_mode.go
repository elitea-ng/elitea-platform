package auditexport

// The rules around a sink's identity mode (ADR-0058 decision 7 "Default
// identity mode", story E0.9b, issue 2634). E0.9a (identity_sink.go) applies
// the mode; this file decides which mode a new sink gets, who may change it,
// and how a sink's pseudonym key is rotated.
//
//   - A platform sink (operator or administrator) is identified, unless the
//     deployment default security_signals.default_identity_mode
//     (main.securitySignals.defaultIdentityMode) is pseudonymous: then every
//     new platform sink starts pseudonymous.
//   - A project sink has pseudonymous as its default ceiling; the platform
//     administrator can raise it (E4.13 stores the raised ceiling).
//   - The two implicit environment sinks (otlp, webhook) stay identified,
//     whatever the deployment default says, so an upgrade does not change
//     what an existing receiver gets.
//
// SetIdentityMode changes one sink's mode. Under a pseudonymous deployment
// default a change to identified is a deliberate act on one sink: it needs
// security.signals.reidentify and a stated reason, and is refused (changing
// nothing) without either. Every change writes a config.changed security
// audit event in the transaction of the change. A change to identified (a
// widening) is marked so that the audit observer
// (securitysignal.InstallAuditSignals) raises platform.sink_changed (high)
// in the same transaction; a change to pseudonymous narrows what the
// receiver gets and raises nothing, as every narrowing
// (securityaudit/sink_widened.go); the stated reason is kept in the admin
// audit row of the change, never in the security audit event, which carries
// codes only (ADR-0059 decision 6).
//
// RotatePseudonymKey moves a sink to a newer pseudonym key through a
// PseudonymKeyStore and pins it on the sink record (pseudonym_key_id): from
// the next batch every pseudonym of that sink has the new key id prefix and
// a new value. It writes a config.changed security audit event and the admin
// audit row with the reason; it narrows nothing a receiver gets, so it
// raises no signal. The sealed-in-record store of
// administrator sinks is E4.3 (#2390, #2662); FilePseudonymKeyStore is the
// mounted key file of an operator sink (E0.14a/b).
//
// The service always answers the mode of the sink it read or changed: the
// sink form (E4.3) shows it and never a hidden default.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signalconfig"
	"github.com/google/uuid"
)

// The origins of a sink record (audit_export_sinks.origin).
const (
	SinkOriginOperator      = "operator"
	SinkOriginAdministrator = "administrator"
	SinkOriginProject       = "project"
)

// EnvironmentSinkNames are the two implicit environment sinks, configured
// by the ELITEA_AUDIT_EXPORT_* variables.
var EnvironmentSinkNames = []string{"otlp", "webhook"}

// IsEnvironmentSink reports whether an operator sink is one of the two
// implicit environment sinks.
func IsEnvironmentSink(origin, name string) bool {
	return origin == SinkOriginOperator && slices.Contains(EnvironmentSinkNames, name)
}

// DefaultProjectIdentityCeiling is the default ceiling of a project sink.
const DefaultProjectIdentityCeiling = IdentityPseudonymous

// IdentityModes is the closed set of a sink's identity mode.
func IdentityModes() []string { return securitysignal.IdentityModes() }

// ErrUnknownSinkOrigin: an origin outside the closed set.
var ErrUnknownSinkOrigin = errors.New("unknown export sink origin")

// DefaultIdentityMode is the mode of a new sink when none is stated:
// identified for the two environment sinks; the deployment default for any
// other operator sink and for an administrator sink (identified unless it is
// pseudonymous); the project ceiling for a project sink, which is
// pseudonymous unless the platform administrator raised it. An unreadable
// deployment default or ceiling reads as pseudonymous: a mode that cannot be
// read is never widened to identified.
func DefaultIdentityMode(origin, name, deploymentDefault, projectCeiling string) (string, error) {
	switch origin {
	case SinkOriginOperator:
		if IsEnvironmentSink(origin, name) {
			return IdentityIdentified, nil
		}
		return platformDefault(deploymentDefault), nil
	case SinkOriginAdministrator:
		return platformDefault(deploymentDefault), nil
	case SinkOriginProject:
		if projectCeiling == IdentityIdentified {
			return IdentityIdentified, nil
		}
		return DefaultProjectIdentityCeiling, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownSinkOrigin, origin)
	}
}

func platformDefault(deploymentDefault string) string {
	if deploymentDefault == IdentityIdentified {
		return IdentityIdentified
	}
	return IdentityPseudonymous
}

// Refusals of SetIdentityMode and RotatePseudonymKey.
var (
	ErrSinkNotFound          = errors.New("export sink not found")
	ErrInvalidIdentityMode   = errors.New("identity mode must be identified or pseudonymous")
	ErrReidentifyNeedsReason = errors.New("setting a sink to identified under a pseudonymous deployment default needs a reason")
	ErrReidentifyForbidden   = errors.New("setting a sink to identified under a pseudonymous deployment default needs the permission " + securitysignal.PermissionReidentify)
	ErrAboveProjectCeiling   = errors.New("a project sink cannot be more identified than its ceiling")
	ErrRotationNeedsReason   = errors.New("a pseudonym key rotation needs a reason")
	ErrNoNewerPseudonymKey   = errors.New("the sink's key store holds no newer pseudonym key")
	ErrNotPseudonymous       = errors.New("only a pseudonymous sink has a pseudonym key to rotate")
	ErrNoActor               = errors.New("an identity mode change needs the acting user")
)

// MaxIdentityReasonLength bounds the stated reason, in characters.
const MaxIdentityReasonLength = 500

// IdentityActor is the person who changes a sink.
type IdentityActor struct {
	UserID objectids.UserID
}

func (a IdentityActor) principal() string { return userref.Ref(a.UserID) }

// PermissionChecker answers whether a user holds a central permission.
type PermissionChecker interface {
	HasPermission(ctx context.Context, userID objectids.UserID, permission string) (bool, error)
}

// SinkRecord is a sink record's identity, as the service reads it.
type SinkRecord struct {
	ID        string
	Name      string
	Origin    string
	ProjectID objectids.ProjectID
	Mode      string
	// KeyID is the pinned pseudonym key id, "" for the newest key.
	KeyID string
}

// PseudonymKeyStore holds a sink's pseudonym keys and moves it to a newer
// one. NextKey answers the id of the key a rotation moves the sink to, in
// tx (a store that keeps keys in the record writes there); it never answers
// key material.
type PseudonymKeyStore interface {
	NextKey(ctx context.Context, tx pgx.Tx, sink SinkRecord) (keyID string, err error)
}

// auditAppender appends a security audit event in a transaction.
type auditAppender interface {
	AppendRecord(ctx context.Context, tx pgx.Tx, e securityaudit.SecurityEvent) (securityaudit.Record, error)
}

// IdentityService changes the identity mode and the pseudonym key of a sink.
type IdentityService struct {
	DB          TxBeginner
	Permissions PermissionChecker
	Keys        PseudonymKeyStore
	// Appender defaults to securityaudit.NewPostgresAppender("elitea-main").
	Appender auditAppender
	// ProjectCeiling reads a project's identity ceiling; nil means the
	// default ceiling (pseudonymous) for every project (E4.13 stores it).
	ProjectCeiling func(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID) (string, error)
	// AdminAudit records the admin audit row of a change, with the stated
	// reason, after the change committed, as every Recorder user does (the
	// Recorder gives the row its trace identity and chain fields; it cannot
	// join the transaction). Required: NewIdentityService refuses nil, and
	// a change on a service without it is refused, so no change goes
	// unaudited because the wiring was missed.
	AdminAudit audit.Recorder
}

// ErrIdentityServiceIncomplete refuses a service built without its
// database or its admin audit Recorder.
var ErrIdentityServiceIncomplete = errors.New("auditexport: the identity service needs a database and an admin audit recorder")

// NewIdentityService answers svc when its database and its admin audit
// Recorder are set, else ErrIdentityServiceIncomplete.
func NewIdentityService(svc IdentityService) (*IdentityService, error) {
	if err := svc.complete(); err != nil {
		return nil, err
	}
	return &svc, nil
}

func (s *IdentityService) complete() error {
	if s == nil || s.DB == nil || s.AdminAudit == nil {
		return ErrIdentityServiceIncomplete
	}
	return nil
}

// Actions of the config.changed events of a sink's identity.
const (
	ActionSinkIdentityModeChanged = "audit_export.sink.identity_mode.changed"
	ActionSinkPseudonymKeyRotated = "audit_export.sink.pseudonym_key.rotated"
	sinkResourceType              = securitysignal.ResourceTypeExportSink
)

// SinkChangeIdentityIdentified is the platform.sink_changed change kind of
// a sink widened to identified.
const SinkChangeIdentityIdentified = "identity_mode_identified"

const sinkRecordSQL = `
SELECT id::text, name, origin, coalesce(project_id, '00000000-0000-0000-0000-000000000000'::uuid), identity_mode, COALESCE(pseudonym_key_id, '')
  FROM elitea_runtime.audit_export_sinks
 WHERE id = $1
   FOR UPDATE`

// Identity reads a sink's identity mode and key id.
func (s *IdentityService) Identity(ctx context.Context, sinkID string) (SinkRecord, error) {
	var out SinkRecord
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		r, err := readSinkRecord(ctx, tx, sinkID)
		out = r
		return err
	})
	return out, err
}

func readSinkRecord(ctx context.Context, tx pgx.Tx, sinkID string) (SinkRecord, error) {
	var r SinkRecord
	err := tx.QueryRow(ctx, sinkRecordSQL, sinkRowID(sinkID)).Scan(&r.ID, &r.Name, &r.Origin, &r.ProjectID, &r.Mode, &r.KeyID)
	if errors.Is(err, pgx.ErrNoRows) {
		return SinkRecord{}, ErrSinkNotFound
	}
	if err != nil {
		return SinkRecord{}, fmt.Errorf("read the export sink: %w", err)
	}
	return r, nil
}

// SetIdentityMode sets a sink's identity mode and answers the record as
// changed. Setting the mode the sink already has changes nothing and writes
// nothing. Every refusal changes nothing.
func (s *IdentityService) SetIdentityMode(ctx context.Context, sinkID, mode string, actor IdentityActor, reason string) (SinkRecord, error) {
	if err := s.complete(); err != nil {
		return SinkRecord{}, err
	}
	if !slices.Contains(IdentityModes(), mode) {
		return SinkRecord{}, ErrInvalidIdentityMode
	}
	if !actor.UserID.Valid() {
		return SinkRecord{}, ErrNoActor
	}
	reason = strings.TrimSpace(reason)
	if utf8.RuneCountInString(reason) > MaxIdentityReasonLength {
		return SinkRecord{}, fmt.Errorf("the reason is longer than %d characters", MaxIdentityReasonLength)
	}
	appender, err := s.appender()
	if err != nil {
		return SinkRecord{}, err
	}
	var (
		out         SinkRecord
		adminAction string
	)
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		record, err := readSinkRecord(ctx, tx, sinkID)
		if err != nil {
			return err
		}
		out = record
		adminAction, err = s.setModeTx(ctx, tx, appender, record, mode, actor, reason)
		if err != nil {
			return err
		}
		out.Mode = mode
		return nil
	})
	if err != nil {
		return SinkRecord{}, err
	}
	s.recordAdminAudit(ctx, actor, out, adminAction, reason)
	return out, nil
}

// setModeTx changes record's identity mode to mode in tx, after the guard
// of a change to identified, and appends its config.changed event: the one
// path of a mode change, for SetIdentityMode and for the administrator sink
// service (sinkstore.go), whose create and update change the mode in their
// own transaction. It answers the admin audit action, "" when the mode is
// already mode (nothing written).
func (s *IdentityService) setModeTx(ctx context.Context, tx pgx.Tx, appender auditAppender, record SinkRecord, mode string, actor IdentityActor, reason string) (string, error) {
	if record.Mode == mode {
		return "", nil
	}
	if mode == IdentityIdentified {
		if err := s.allowIdentified(ctx, tx, record, actor, reason); err != nil {
			return "", err
		}
	}
	if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sinks
   SET identity_mode = $2, updated_at = clock_timestamp()
 WHERE id = $1::uuid`, record.ID, mode); err != nil {
		return "", fmt.Errorf("set the identity mode: %w", err)
	}
	event := sinkIdentityEvent(ActionSinkIdentityModeChanged, record, actor, reason,
		"mode:"+mode, "previous_mode:"+record.Mode)
	if mode == IdentityIdentified {
		securityaudit.MarkSinkWidened(&event, SinkChangeIdentityIdentified)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return "", fmt.Errorf("append the audit event: %w", err)
	}
	return fmt.Sprintf("set the identity mode of export sink %s from %s to %s", record.Name, record.Mode, mode), nil
}

// allowIdentified refuses a change to identified that needs what the actor
// does not have: under a pseudonymous deployment default the permission
// security.signals.reidentify and a reason; for a project sink a ceiling
// that allows it.
func (s *IdentityService) allowIdentified(ctx context.Context, tx pgx.Tx, record SinkRecord, actor IdentityActor, reason string) error {
	if record.Origin == SinkOriginProject {
		ceiling := DefaultProjectIdentityCeiling
		if s.ProjectCeiling != nil {
			c, err := s.ProjectCeiling(ctx, tx, record.ProjectID)
			if err != nil {
				return fmt.Errorf("read the project ceiling: %w", err)
			}
			ceiling = c
		}
		if ceiling != IdentityIdentified {
			return ErrAboveProjectCeiling
		}
	}
	deploymentDefault, err := DeploymentDefaultIdentityMode(ctx, tx)
	if err != nil {
		return err
	}
	if deploymentDefault != IdentityPseudonymous {
		return nil
	}
	if reason == "" {
		return ErrReidentifyNeedsReason
	}
	if s.Permissions == nil {
		return ErrReidentifyForbidden
	}
	ok, err := s.Permissions.HasPermission(ctx, actor.UserID, securitysignal.PermissionReidentify)
	if err != nil {
		return fmt.Errorf("check %s: %w", securitysignal.PermissionReidentify, err)
	}
	if !ok {
		return ErrReidentifyForbidden
	}
	return nil
}

// RotatePseudonymKey moves a pseudonymous sink to the next key of its key
// store and pins it on the record; it answers the record as changed. A
// rotation needs a reason. From the next batch the sink's pseudonyms carry
// the new key id and have new values: the receiver cannot join pseudonyms
// across the rotation, which is its purpose.
func (s *IdentityService) RotatePseudonymKey(ctx context.Context, sinkID string, actor IdentityActor, reason string) (SinkRecord, error) {
	if err := s.complete(); err != nil {
		return SinkRecord{}, err
	}
	if !actor.UserID.Valid() {
		return SinkRecord{}, ErrNoActor
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return SinkRecord{}, ErrRotationNeedsReason
	}
	if utf8.RuneCountInString(reason) > MaxIdentityReasonLength {
		return SinkRecord{}, fmt.Errorf("the reason is longer than %d characters", MaxIdentityReasonLength)
	}
	if s.Keys == nil {
		return SinkRecord{}, ErrNoNewerPseudonymKey
	}
	appender, err := s.appender()
	if err != nil {
		return SinkRecord{}, err
	}
	var (
		out         SinkRecord
		adminAction string
	)
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		record, err := readSinkRecord(ctx, tx, sinkID)
		if err != nil {
			return err
		}
		if record.Mode != IdentityPseudonymous {
			return ErrNotPseudonymous
		}
		next, err := s.Keys.NextKey(ctx, tx, record)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
UPDATE elitea_runtime.audit_export_sinks
   SET pseudonym_key_id = $2, updated_at = clock_timestamp()
 WHERE id = $1::uuid`, record.ID, next); err != nil {
			return fmt.Errorf("pin the pseudonym key: %w", err)
		}
		reasons := []string{"key:" + next}
		if record.KeyID != "" {
			reasons = append(reasons, "previous_key:"+record.KeyID)
		}
		event := sinkIdentityEvent(ActionSinkPseudonymKeyRotated, record, actor, reason, reasons...)
		if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
			return fmt.Errorf("append the audit event: %w", err)
		}
		adminAction = fmt.Sprintf("rotated the pseudonym key of export sink %s to %s", record.Name, next)
		out = record
		out.KeyID = next
		return nil
	})
	if err != nil {
		return SinkRecord{}, err
	}
	s.recordAdminAudit(ctx, actor, out, adminAction, reason)
	return out, nil
}

func (s *IdentityService) appender() (auditAppender, error) {
	if s.Appender != nil {
		return s.Appender, nil
	}
	a, err := securityaudit.NewPostgresAppender("elitea-main")
	if err != nil {
		return nil, fmt.Errorf("the audit appender: %w", err)
	}
	return a, nil
}

// sinkIdentityEvent is the config.changed event of a sink identity change.
// It carries codes only: the mode, the key ids and whether a reason was
// stated, never the reason itself.
func sinkIdentityEvent(action string, record SinkRecord, actor IdentityActor, reason string, reasons ...string) securityaudit.SecurityEvent {
	if reason != "" {
		reasons = append(reasons, "reason_stated")
	}
	kept := reasons[:0]
	for _, r := range reasons {
		if securityaudit.IsReasonCode(r) {
			kept = append(kept, r)
		}
	}
	return securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       action,
		Effect:       securityaudit.EffectAllow,
		Reasons:      kept,
		PrincipalRef: actor.principal(),
		ResourceType: sinkResourceType,
		ResourceID:   record.ID,
	}.InProject(uuid.UUID(record.ProjectID))
}

// maxAdminAuditAction bounds the admin audit row's action text.
const maxAdminAuditAction = 512

// recordAdminAudit records the admin audit row of a committed change, with
// the stated reason (the text stays in the admin audit, ADR-0059 decision
// 6). action "" (nothing changed) records nothing.
func (s *IdentityService) recordAdminAudit(ctx context.Context, actor IdentityActor, record SinkRecord, action, reason string) {
	if action == "" {
		return
	}
	if reason != "" {
		action += "; reason: " + reason
	}
	if utf8.RuneCountInString(action) > maxAdminAuditAction {
		action = string([]rune(action)[:maxAdminAuditAction])
	}
	status := int32(200)
	s.AdminAudit.Record(ctx, audit.Event{
		Timestamp: time.Now().UTC(), UserGUID: audit.UserGUID(actor.UserID), EventType: audit.EventTypeAPI,
		Action: action, StatusCode: &status, EntityType: sinkResourceType, EntityName: record.Name,
	})
}

const deploymentDefaultSQL = `SELECT value FROM centry.platform_config WHERE section = $1 AND key = $2`

// DeploymentDefaultIdentityMode reads the deployment default
// (security_signals.default_identity_mode): the saved value, else the
// chart's boot default. A database without the configuration table reads
// the boot default; any other error is returned, so a pseudonymous default
// is never read as identified by accident.
func DeploymentDefaultIdentityMode(ctx context.Context, db RowQuerier) (string, error) {
	values := platformconfig.Values{}
	var raw []byte
	err := db.QueryRow(ctx, deploymentDefaultSQL, signalconfig.SectionSecuritySignals, signalconfig.KeySecuritySignalsDefaultIdentityMode).Scan(&raw)
	switch {
	case errors.Is(err, pgx.ErrNoRows), platformconfig.UndefinedTable(err):
	case err != nil:
		return "", fmt.Errorf("read the default identity mode: %w", err)
	default:
		var decoded any
		if err := json.Unmarshal(raw, &decoded); err == nil {
			values[signalconfig.KeySecuritySignalsDefaultIdentityMode] = decoded
		}
	}
	return signalconfig.SecuritySignalSettingsFromValues(values).DefaultIdentityMode, nil
}

// FilePseudonymKeyStore is the key store of an operator sink: the mounted
// key file named after the sink (E0.14a). The operator adds a newer key to
// the file first; a rotation then pins the sink to it. The keys already in
// the file are read through Keys; the file is never written.
type FilePseudonymKeyStore struct {
	Keys PseudonymKeySource
}

// NextKey answers the newest key of the sink's key file that is newer than
// the key in effect (the pinned key, else the newest one): with no such key
// ErrNoNewerPseudonymKey.
func (f FilePseudonymKeyStore) NextKey(_ context.Context, _ pgx.Tx, sink SinkRecord) (string, error) {
	if f.Keys == nil {
		return "", fmt.Errorf("sink %s: %w", sink.Name, ErrPseudonymKeyUnavailable)
	}
	all, err := f.Keys.PseudonymKeys(sink.Name)
	if err != nil || len(all) == 0 {
		return "", fmt.Errorf("sink %s: %w", sink.Name, ErrPseudonymKeyUnavailable)
	}
	current, ok := keyInEffect(all, sink.KeyID)
	var next *keys.SymmetricKey
	for i := range all {
		k := &all[i]
		if ok && !k.Created.After(current.Created) {
			continue
		}
		if k.ID == sink.KeyID {
			continue
		}
		if next == nil || k.Created.After(next.Created) {
			next = k
		}
	}
	if next == nil {
		return "", fmt.Errorf("sink %s: %w", sink.Name, ErrNoNewerPseudonymKey)
	}
	return next.ID, nil
}

// keyInEffect is the pinned key, else the newest key; false when the pinned
// key is not held (any held key is then newer than nothing).
func keyInEffect(all []keys.SymmetricKey, pinned string) (keys.SymmetricKey, bool) {
	if pinned != "" {
		for _, k := range all {
			if k.ID == pinned {
				return k, true
			}
		}
		return keys.SymmetricKey{}, false
	}
	if len(all) == 0 {
		return keys.SymmetricKey{}, false
	}
	newest := all[0]
	for _, k := range all[1:] {
		if k.Created.After(newest.Created) {
			newest = k
		}
	}
	return newest, true
}
