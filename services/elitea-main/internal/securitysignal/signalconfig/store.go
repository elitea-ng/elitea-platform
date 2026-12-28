package signalconfig

// The security signal configuration (ADR-0058 decision 8, story E0.10a,
// issue 2337): the config.changed event of a security_signals section save,
// and the project severity override store (shared 0303,
// elitea_runtime.security_signal_project_settings). Every change is one
// security audit event in the transaction of the write, carrying the keys
// (or the type and row) changed and never a value that could hold text.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// Actions of the config.changed events of the security signal configuration.
const (
	ActionSecuritySignalsConfigChanged  = "config.security_signals.changed"
	ActionSecuritySignalsProjectSet     = "config.security_signals.project_override.set"
	ActionSecuritySignalsProjectDeleted = "config.security_signals.project_override.deleted"
)

// Resource types of those events.
const (
	securitySignalsConfigResource  = "platform_config"
	securitySignalsProjectResource = "security_signal_project_settings"
)

var (
	securitySignalsAuditOnce     sync.Once
	securitySignalsAuditAppender *securityaudit.PostgresAppender
	securitySignalsAuditErr      error
)

func securitySignalsAppender() (*securityaudit.PostgresAppender, error) {
	securitySignalsAuditOnce.Do(func() {
		securitySignalsAuditAppender, securitySignalsAuditErr = securityaudit.NewPostgresAppender("elitea-main")
	})
	return securitySignalsAuditAppender, securitySignalsAuditErr
}

// auditReasonPart keeps a reason code inside the audit grammar.
var auditReasonPart = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,100}$`)

// RecordSecuritySignalsConfigChangeTx appends the one config.changed event
// of a security_signals save, in its transaction. prior is the section as
// stored before the save, saved the keys of the save. The reasons name the
// keys whose value changed ("key:<name>"), or "no_change", then each
// severity override the save set or changed ("override:<severity>:<type>"
// or "override:<severity>:<type>:<row>") and removed
// ("override_removed:<type>[:<row>]"). Type names, rows and severities are
// registry values, never free text. Past maxOverrideReasons the rest is one
// "override_changes_more:<n>".
func RecordSecuritySignalsConfigChangeTx(ctx context.Context, tx pgx.Tx, prior platformconfig.Values, saved map[string]any, author string) error {
	changed := make([]string, 0, len(saved))
	for key, value := range saved {
		if old, ok := prior[key]; ok && decodedJSONEqual(old, value) {
			continue
		}
		if auditReasonPart.MatchString(key) {
			changed = append(changed, "key:"+key)
		}
	}
	sort.Strings(changed)
	if len(changed) == 0 {
		changed = []string{"no_change"}
	}
	if _, ok := saved[KeySecuritySignalsSeverityOverrides]; ok {
		changed = append(changed, overrideChangeReasons(prior, platformconfig.Values(saved))...)
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("security signals config: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionSecuritySignalsConfigChanged,
		Effect:       securityaudit.EffectAllow,
		Reasons:      changed,
		PrincipalRef: author,
		ResourceType: securitySignalsConfigResource,
		ResourceID:   securitySignalsConfigResource + ":" + SectionSecuritySignals,
	}
	// ADR-0058 decision 8 (E0.15a, #2561): a save that switches a category
	// off, lowers a severity or widens the coalescing window raises
	// platform.control_disabled, one per change kind, with this event.
	securityaudit.MarkControlDisabled(&event, SectionWeakening(securitysignal.Builtin(), prior, saved)...)
	if WidensAddressExport(prior, saved) {
		// ADR-0058 E7.4 (#2432): full addresses in the export widen what
		// every sink receives, so the event raises platform.sink_changed.
		securityaudit.MarkSinkWidened(&event, securitysignal.SinkChangeAddressFull)
	}
	// ADR-0058 E4.13a (#2400): allowing project sinks, or raising one of
	// their ceilings, widens what can leave the deployment through a
	// receiver the platform administrator does not control. Turning them
	// off or lowering a ceiling narrows and raises platform.control_disabled.
	widened, narrowed := ProjectSinkSettingChanges(prior, saved)
	securityaudit.MarkSinkWidened(&event, widened...)
	securityaudit.MarkControlDisabled(&event, narrowed...)
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("security signals config: append the audit event: %w", err)
	}
	return nil
}

// WidensAddressExport reports whether a save switches the export from
// truncated to full addresses: the value in effect after the save is full
// and the value in effect before it was not. "In effect" is the stored key,
// else the chart's boot default, so a save that leaves the key without a
// readable value (and with it the boot default) is measured by the value
// that then applies, not by what the save wrote. A save that keeps full, or
// switches back to truncated, widens nothing.
func WidensAddressExport(prior platformconfig.Values, saved map[string]any) bool {
	if _, touched := saved[KeySecuritySignalsAddressTruncation]; !touched {
		return false
	}
	after := platformconfig.Values{}
	for k, v := range prior {
		after[k] = v
	}
	for k, v := range saved {
		after[k] = v
	}
	return SecuritySignalSettingsFromValues(after).AddressTruncation == AddressFull &&
		SecuritySignalSettingsFromValues(prior).AddressTruncation != AddressFull
}

// ProjectSinkSettingChanges answers the change kinds of a save of the
// project sink keys, in a fixed order, measured on the values in effect
// before and after (the stored key, else the boot default): widened are
// platform.sink_changed kinds (project_sinks_enabled,
// project_sink_identity_ceiling_raised, project_sink_content_ceiling_raised),
// narrowed the platform.control_disabled kinds (project_sinks_disabled).
// A lowered ceiling clamps every project sink at send and refuses a save
// above it; it narrows only what a project receives and is a config.changed
// event only.
func ProjectSinkSettingChanges(prior platformconfig.Values, saved map[string]any) (widened, narrowed []string) {
	after := platformconfig.Values{}
	for k, v := range prior {
		after[k] = v
	}
	for k, v := range saved {
		after[k] = v
	}
	b, a := SecuritySignalSettingsFromValues(prior), SecuritySignalSettingsFromValues(after)
	if a.ProjectSinksEnabled && !b.ProjectSinksEnabled {
		widened = append(widened, securitysignal.SinkChangeProjectSinksEnabled)
	}
	if a.ProjectSinkIdentityCeiling == IdentityModeIdentified && b.ProjectSinkIdentityCeiling != IdentityModeIdentified {
		widened = append(widened, securitysignal.SinkChangeProjectIdentityCeilingRaised)
	}
	if contentRank(a.ProjectSinkContentCeiling) > contentRank(b.ProjectSinkContentCeiling) {
		widened = append(widened, securitysignal.SinkChangeProjectContentCeilingRaised)
	}
	if b.ProjectSinksEnabled && !a.ProjectSinksEnabled {
		narrowed = append(narrowed, securitysignal.ChangeProjectSinksDisabled)
	}
	return widened, narrowed
}

func contentRank(level string) int { return slices.Index(ContentLevels(), level) }

// SectionWeakening answers the detection-weakening change kinds of a save
// of the section, in a fixed order: category_disabled when a category in
// effect before is not after, severity_lowered when any registry row's
// platform severity is lower after, coalescing_widened when the window is
// longer. "In effect" is the stored key, else the chart's boot default, as
// for WidensAddressExport. A change in the other direction answers nothing.
func SectionWeakening(reg *securitysignal.Registry, prior platformconfig.Values, saved map[string]any) []string {
	after := platformconfig.Values{}
	for k, v := range prior {
		after[k] = v
	}
	for k, v := range saved {
		after[k] = v
	}
	b, a := SecuritySignalSettingsFromValues(prior), SecuritySignalSettingsFromValues(after)
	var kinds []string
	for _, c := range b.EnabledCategories {
		if !slices.Contains(a.EnabledCategories, c) {
			kinds = append(kinds, securitysignal.ChangeCategoryDisabled)
			break
		}
	}
	if severityLowered(reg, NewSeverityOverrideSet(reg, b.SeverityOverrides, nil), NewSeverityOverrideSet(reg, a.SeverityOverrides, nil), objectids.ProjectID{}, nil) {
		kinds = append(kinds, securitysignal.ChangeSeverityLowered)
	}
	if a.CoalescingWindow > b.CoalescingWindow {
		kinds = append(kinds, securitysignal.ChangeCoalescingWidened)
	}
	return kinds
}

// severityLowered reports whether any row's effective severity for
// projectID (0: the platform value) is lower in after than in before. With
// only set, just the rows of that override are compared.
func severityLowered(reg *securitysignal.Registry, before, after *SeverityOverrideSet, projectID objectids.ProjectID, only *SeverityOverride) bool {
	for _, t := range reg.Types() {
		if only != nil && t.Name != only.Type {
			continue
		}
		for _, row := range t.Severity {
			if only != nil && only.RowKey != "" && severityRowKey(row) != only.RowKey {
				continue
			}
			was, errB := before.EffectiveSeverity(t.Name, row.Disposition, row.Value, projectID)
			is, errA := after.EffectiveSeverity(t.Name, row.Disposition, row.Value, projectID)
			if errB == nil && errA == nil && is.Rank() < was.Rank() {
				return true
			}
		}
	}
	return false
}

// maxOverrideReasons keeps the event within the audit list bound (32) next
// to the key reasons (at most 6), the count reason, the detection-weakening
// reasons (at most 3) and the sink-widened reason (at most 1).
const maxOverrideReasons = 20

// overrideChangeReasons lists the overrides a save set, changed or removed.
func overrideChangeReasons(prior, saved platformconfig.Values) []string {
	index := func(v platformconfig.Values) map[string]securitysignal.Severity {
		out := map[string]securitysignal.Severity{}
		for _, o := range SecuritySignalSettingsFromValues(v).SeverityOverrides {
			target := o.Type
			if o.RowKey != "" {
				target += ":" + o.RowKey
			}
			out[target] = o.Severity
		}
		return out
	}
	before, after := index(prior), index(saved)
	var reasons []string
	for target, sev := range after {
		if old, ok := before[target]; !ok || old != sev {
			reasons = append(reasons, "override:"+string(sev)+":"+target)
		}
	}
	for target := range before {
		if _, ok := after[target]; !ok {
			reasons = append(reasons, "override_removed:"+target)
		}
	}
	sort.Strings(reasons)
	kept := reasons[:0]
	more := 0
	for _, r := range reasons {
		if len(kept) < maxOverrideReasons && auditReasonCode.MatchString(r) {
			kept = append(kept, r)
		} else {
			more++
		}
	}
	if more > 0 {
		kept = append(kept, "override_changes_more:"+strconv.Itoa(more))
	}
	return kept
}

// auditReasonCode is the audit grammar of one reason.
var auditReasonCode = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,127}$`)

// decodedJSONEqual compares two decoded JSON values after one encoding round, so a
// stored float64 and a saved float64 of the same number are equal.
func decodedJSONEqual(a, b any) bool {
	var na, nb any
	ea, errA := json.Marshal(a)
	eb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	_ = json.Unmarshal(ea, &na)
	_ = json.Unmarshal(eb, &nb)
	return reflect.DeepEqual(na, nb)
}

// ErrSecuritySignalProjectOverride refuses a project override.
var ErrSecuritySignalProjectOverride = errors.New("security signal project override refused")

// ListSecuritySignalProjectOverridesVia reads every project override row
// (ProjectOverrideLoader).
func ListSecuritySignalProjectOverridesVia(ctx context.Context, query platformconfig.QueryFunc) ([]ProjectSeverityOverride, error) {
	return listProjectOverrides(ctx, query, `
SELECT project_id, signal_type, row_key, severity, updated_by, updated_at
FROM elitea_runtime.security_signal_project_settings
ORDER BY signal_type, row_key, project_id`)
}

// ListSecuritySignalProjectOverridesTx reads one project's rows.
func ListSecuritySignalProjectOverridesTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID) ([]ProjectSeverityOverride, error) {
	return listProjectOverrides(ctx, txQuery(tx), `
SELECT project_id, signal_type, row_key, severity, updated_by, updated_at
FROM elitea_runtime.security_signal_project_settings
WHERE project_id = $1
ORDER BY signal_type, row_key`, projectID)
}

func txQuery(tx pgx.Tx) platformconfig.QueryFunc {
	return func(ctx context.Context, sql string, args ...any) (platformconfig.Rows, error) {
		return tx.Query(ctx, sql, args...)
	}
}

func listProjectOverrides(ctx context.Context, query platformconfig.QueryFunc, sql string, args ...any) ([]ProjectSeverityOverride, error) {
	rows, err := query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectSeverityOverride
	for rows.Next() {
		var (
			o        ProjectSeverityOverride
			severity string
			by       *objectids.UserID
			at       time.Time
		)
		if err := rows.Scan(&o.ProjectID, &o.Type, &o.RowKey, &severity, &by, &at); err != nil {
			return nil, err
		}
		o.Severity = securitysignal.Severity(severity)
		// A NULL author is a deleted account (shared 0363, issue 3346): the
		// override stays in force and names nobody.
		if by != nil {
			o.UpdatedBy = by.String()
		}
		o.UpdatedAt = at
		out = append(out, o)
	}
	return out, rows.Err()
}

// SetSecuritySignalProjectOverrideTx writes one project override and its
// config.changed event. It refuses an unknown type or row, a severity below
// the platform's effective value of any row it changes (read in tx), and a
// new row past MaxSeverityOverrides for the project.
func SetSecuritySignalProjectOverrideTx(ctx context.Context, tx pgx.Tx, reg *securitysignal.Registry, projectID objectids.ProjectID, o SeverityOverride, authorID objectids.UserID) error {
	if !projectID.Valid() || !authorID.Valid() {
		return fmt.Errorf("%w: a project and an author are required", ErrSecuritySignalProjectOverride)
	}
	if reg == nil {
		reg = securitysignal.Builtin()
	}
	// One writer per project at a time: the cap and the check see the rows
	// of the project as they are.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2::text))`, int32(0x0303_2337), projectID.String()); err != nil {
		return fmt.Errorf("security signal project override: lock: %w", err)
	}
	values, err := platformconfig.LoadVia(ctx, txQuery(tx), SectionSecuritySignals)
	if err != nil {
		return fmt.Errorf("security signal project override: read the platform section: %w", err)
	}
	platform := SecuritySignalSettingsFromValues(values).SeverityOverrides
	existing, err := ListSecuritySignalProjectOverridesTx(ctx, tx, projectID)
	if err != nil {
		return fmt.Errorf("security signal project override: read the project rows: %w", err)
	}
	set := NewSeverityOverrideSet(reg, platform, existing)
	if err := set.CheckProjectOverride(o); err != nil {
		return fmt.Errorf("%w: %w", ErrSecuritySignalProjectOverride, err)
	}
	if !set.HasProjectOverride(projectID, o) && len(existing) >= MaxSeverityOverrides {
		return fmt.Errorf("%w: a project holds at most %d overrides", ErrSecuritySignalProjectOverride, MaxSeverityOverrides)
	}
	next := NewSeverityOverrideSet(reg, platform, replaceProjectRow(existing, projectID, o, true))
	lowered := severityLowered(reg, set, next, projectID, &o)
	if _, err := tx.Exec(ctx, `
INSERT INTO elitea_runtime.security_signal_project_settings (project_id, signal_type, row_key, severity, updated_by, updated_at)
VALUES ($1, $2, $3, $4, $5, now())
ON CONFLICT (project_id, signal_type, row_key)
DO UPDATE SET severity = EXCLUDED.severity, updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
		projectID, o.Type, o.RowKey, string(o.Severity), authorID); err != nil {
		return fmt.Errorf("security signal project override: write: %w", err)
	}
	return appendProjectOverrideEvent(ctx, tx, ActionSecuritySignalsProjectSet, projectID, o, authorID, lowered)
}

// replaceProjectRow is rows with o's row of the project replaced (keep) or
// removed.
func replaceProjectRow(rows []ProjectSeverityOverride, projectID objectids.ProjectID, o SeverityOverride, keep bool) []ProjectSeverityOverride {
	out := make([]ProjectSeverityOverride, 0, len(rows)+1)
	for _, r := range rows {
		if r.ProjectID == projectID && r.Type == o.Type && r.RowKey == o.RowKey {
			continue
		}
		out = append(out, r)
	}
	if keep {
		out = append(out, ProjectSeverityOverride{ProjectID: projectID, SeverityOverride: o})
	}
	return out
}

// DeleteSecuritySignalProjectOverrideTx removes one project override and
// writes its config.changed event; false when there was none.
func DeleteSecuritySignalProjectOverrideTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, signalType, rowKey string, authorID objectids.UserID) (bool, error) {
	if !projectID.Valid() || !authorID.Valid() {
		return false, fmt.Errorf("%w: a project and an author are required", ErrSecuritySignalProjectOverride)
	}
	// The same per-project lock as a set, so the severity in effect before
	// the delete is the one it removes.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2::text))`, int32(0x0303_2337), projectID.String()); err != nil {
		return false, fmt.Errorf("security signal project override: lock: %w", err)
	}
	reg := securitysignal.Builtin()
	values, err := platformconfig.LoadVia(ctx, txQuery(tx), SectionSecuritySignals)
	if err != nil {
		return false, fmt.Errorf("security signal project override: read the platform section: %w", err)
	}
	platform := SecuritySignalSettingsFromValues(values).SeverityOverrides
	existing, err := ListSecuritySignalProjectOverridesTx(ctx, tx, projectID)
	if err != nil {
		return false, fmt.Errorf("security signal project override: read the project rows: %w", err)
	}
	o := SeverityOverride{Type: signalType, RowKey: rowKey}
	lowered := severityLowered(reg, NewSeverityOverrideSet(reg, platform, existing),
		NewSeverityOverrideSet(reg, platform, replaceProjectRow(existing, projectID, o, false)), projectID, &o)
	tag, err := tx.Exec(ctx, `
DELETE FROM elitea_runtime.security_signal_project_settings
WHERE project_id = $1 AND signal_type = $2 AND row_key = $3`, projectID, signalType, rowKey)
	if err != nil {
		return false, fmt.Errorf("security signal project override: delete: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	return true, appendProjectOverrideEvent(ctx, tx, ActionSecuritySignalsProjectDeleted, projectID, o, authorID, lowered)
}

// appendProjectOverrideEvent appends the config.changed event of a project
// override write; lowered marks it with severity_lowered (the project's
// effective severity of a row went down), which raises
// platform.control_disabled with it (ADR-0058 decision 8).
func appendProjectOverrideEvent(ctx context.Context, tx pgx.Tx, action string, projectID objectids.ProjectID, o SeverityOverride, authorID objectids.UserID, lowered bool) error {
	reasons := []string{}
	if auditReasonPart.MatchString(o.Type) {
		reasons = append(reasons, "type:"+o.Type)
	}
	if o.RowKey == "" {
		reasons = append(reasons, "row:all")
	} else if auditReasonPart.MatchString(o.RowKey) {
		reasons = append(reasons, "row:"+o.RowKey)
	}
	if o.Severity != "" {
		reasons = append(reasons, "severity:"+string(o.Severity))
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("security signal project override: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       action,
		Effect:       securityaudit.EffectAllow,
		Reasons:      reasons,
		PrincipalRef: authorID.String(),
		ResourceType: securitySignalsProjectResource,
		ResourceID:   projectID.String(),
	}.InProject(uuid.UUID(projectID))
	if lowered {
		securityaudit.MarkControlDisabled(&event, securitysignal.ChangeSeverityLowered)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("security signal project override: append the audit event: %w", err)
	}
	return nil
}
