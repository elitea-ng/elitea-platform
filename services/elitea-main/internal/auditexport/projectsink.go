package auditexport

// Project export sinks (ADR-0058 section 6 "Export sinks", decision 7;
// story E4.13a, issue 2400).
//
// A project sink is a webhook a project administrator adds, which receives
// only that project's events. It is a path out of the deployment the
// platform administrator does not control, so:
//
//   - it exists only while the platform setting
//     security_signals.project_sinks_enabled is on (default off). Off,
//     every write and test is refused with project_sinks_disabled, and the
//     export delivers to no project sink: its positions stay where they
//     are and the table streams resume from them when it is turned on
//     again (security_audit catches up from the durable store,
//     security_catchup.go);
//   - it is capped by two platform ceilings, project_sink_identity_ceiling
//     (pseudonymous by default) and project_sink_content_ceiling (metadata
//     by default). A value above a ceiling is refused at save with the
//     ceiling in the message; at send the identity mode and the content
//     level are clamped to the ceilings (projectsink_ceiling.go, the
//     relay's applyContentLevel);
//   - the relay forces its filter to its project on every batch, whatever
//     its stored filter says (ScopedFilter, ownPartitionSQL): it never
//     receives another project's event, a platform-partition event, a
//     checkpoint of another partition or of the global admin_audit chain.
//
// The record is the administrator sink's record with origin project and
// the project id. Its stored name is "p<project>_<name>", so sink names stay
// unique across the deployment (shared 0305) while each project names its
// sinks freely; the project API shows and takes the bare name only, and an
// administrator sink can never take a name of that form
// (IsProjectSinkName). Every write goes through the sink service's shared
// path: one config.changed security audit event marked with the change
// table's kinds (platform.sink_changed for a create and a widening,
// platform.control_disabled for a delete and a narrowing), the operator
// allowlist of targets (E4.2), and the identity mode's one path of change
// (security.signals.reidentify and a reason under a pseudonymous
// deployment default).

import (
	"context"
	"errors"
	"fmt"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The refusals only a project sink has.
const (
	SinkErrProjectSinksDisabled   = "project_sinks_disabled"
	SinkErrAboveIdentityCeiling   = "sink_above_identity_ceiling"
	SinkErrAboveContentCeiling    = "sink_above_content_ceiling"
	SinkErrProjectSinkUnsupported = "project_sink_unsupported"
)

// The project sink narrowing of the administrator sink: a webhook, in the
// elitea or the ocsf format.
var (
	projectSinkTypes   = []string{SinkTypeWebhook}
	projectSinkFormats = []string{FormatElitea, FormatOCSF}
)

// projectSinkNameRe is the form of a project sink's stored name: "p", the 32
// hex digits of the project GUID, '_'. A sink of a project that was made
// before the switch keeps the form of its time: "p", the project's old
// number, '_'.
var projectSinkNameRe = regexp.MustCompile(`^p(?:[0-9a-f]{32}|[0-9]+)_`)

// IsProjectSinkName reports whether name has the form of a project sink's
// stored name. No other sink takes one.
func IsProjectSinkName(name string) bool { return projectSinkNameRe.MatchString(name) }

// ProjectSinkStoredName is the stored name of a project sink. The record's name
// allows lower-case letters, digits and '_' only, so the GUID is written
// without its dashes.
func ProjectSinkStoredName(projectID objectids.ProjectID, name string) string {
	return projectSinkPrefix(projectID) + name
}

// projectSinkPrefix is the stored-name prefix of projectID's sinks.
func projectSinkPrefix(projectID objectids.ProjectID) string {
	return "p" + strings.ReplaceAll(projectID.String(), "-", "") + "_"
}

// oldProjectSinkNameRe is the stored-name prefix of a sink that a project made
// before the switch: "p", the project's old number, '_'.
var oldProjectSinkNameRe = regexp.MustCompile(`^p[0-9]+_`)

// bareProjectSinkName is the name a project gave a sink: the stored name
// without the prefix of either form.
func bareProjectSinkName(stored string, projectID objectids.ProjectID) string {
	if rest, ok := strings.CutPrefix(stored, projectSinkPrefix(projectID)); ok {
		return rest
	}
	if loc := oldProjectSinkNameRe.FindStringIndex(stored); loc != nil {
		return stored[loc[1]:]
	}
	return stored
}

// MaxProjectSinkNameLength bounds a project sink's bare name: its stored
// name, with the project prefix (34 characters), fits the 64 of the record.
const MaxProjectSinkNameLength = 30

// projectBareNameRe is a project sink's bare name.
var projectBareNameRe = regexp.MustCompile(`^[a-z0-9_]{1,30}$`)

// ProjectSinkService is the sink service of one project's sinks. The
// routes gate it on models.project_settings.edit in the project.
type ProjectSinkService struct {
	Sinks *SinkService
	// Tester sends the test event.
	Tester *SinkTester
	// Settings reads the platform settings; nil reads them from Sinks.DB.
	Settings func(ctx context.Context) (ProjectSinkSettings, error)
}

// ErrProjectSinkServiceIncomplete refuses a service without its sink
// service.
var ErrProjectSinkServiceIncomplete = errors.New("auditexport: the project sink service needs a complete sink service")

func (p *ProjectSinkService) complete() error {
	if p == nil || p.Sinks.complete() != nil {
		return ErrProjectSinkServiceIncomplete
	}
	return nil
}

func (p *ProjectSinkService) settings(ctx context.Context) (ProjectSinkSettings, error) {
	if p.Settings != nil {
		return p.Settings(ctx)
	}
	return ReadProjectSinkSettings(ctx, p.Sinks.DB)
}

// allowed reads the settings and refuses while project sinks are off.
func (p *ProjectSinkService) allowed(ctx context.Context) (ProjectSinkSettings, error) {
	if err := p.complete(); err != nil {
		return ProjectSinkSettings{}, err
	}
	settings, err := p.settings(ctx)
	if err != nil {
		return ProjectSinkSettings{}, err
	}
	if !settings.Enabled {
		return ProjectSinkSettings{}, errProjectSinksDisabled("")
	}
	return settings, nil
}

// errProjectSinksDisabled is the refusal of a write while the platform
// setting is off. Update says what is still allowed.
func errProjectSinksDisabled(narrowing string) error {
	return sinkError(SinkErrProjectSinksDisabled,
		"project export sinks are not allowed on this deployment (Security Signals: Allow Project Export Sinks)"+narrowing, nil)
}

const narrowingAllowed = "; while they are off a sink can be disabled, narrowed, cleared of secrets or deleted"

// ProjectSinkSettingsView is what a project administrator may know of the
// platform settings: whether sinks are allowed and the two ceilings.
type ProjectSinkSettingsView = ProjectSinkSettings

// ProjectSettings answers the platform settings of project sinks.
func (p *ProjectSinkService) ProjectSettings(ctx context.Context) (ProjectSinkSettingsView, error) {
	if err := p.complete(); err != nil {
		return ProjectSinkSettings{}, err
	}
	return p.settings(ctx)
}

// bare answers a stored record with its bare name and the delivery state
// of the project sink setting.
func bare(s AdminSink, projectID objectids.ProjectID, enabled bool) AdminSink {
	s.Name = bareProjectSinkName(s.Name, projectID)
	if s.Delivery == SinkDeliveryActive && !enabled {
		s.Delivery = SinkDeliveryProjectSinksDisabled
	}
	return s
}

// SinkDeliveryProjectSinksDisabled: the platform setting is off, so the
// export delivers nothing to the project's sinks.
const SinkDeliveryProjectSinksDisabled = "project_sinks_disabled"

// List reads the project's sinks, by name. It is allowed while the
// setting is off: a read only shows what exists.
func (p *ProjectSinkService) List(ctx context.Context, projectID objectids.ProjectID) ([]AdminSink, error) {
	if err := p.complete(); err != nil {
		return nil, err
	}
	settings, err := p.settings(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := p.Sinks.DB.Query(ctx, `SELECT `+adminSinkColumns+`
  FROM elitea_runtime.audit_export_sinks WHERE origin = 'project' AND project_id = $1 ORDER BY name`, projectID)
	if err != nil {
		return nil, fmt.Errorf("read the project's export sinks: %w", err)
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sinkRow, error) { return scanSinkRow(row) })
	if err != nil {
		return nil, fmt.Errorf("read the project's export sinks: %w", err)
	}
	views, err := p.Sinks.withSecrets(ctx, records)
	if err != nil {
		return nil, err
	}
	for i := range views {
		views[i] = bare(views[i], projectID, settings.Enabled)
	}
	return views, nil
}

// Get reads one of the project's sinks. Another project's sink, and a sink
// that is not a project's, is not found.
func (p *ProjectSinkService) Get(ctx context.Context, projectID objectids.ProjectID, sinkID string) (AdminSink, error) {
	if err := p.complete(); err != nil {
		return AdminSink{}, err
	}
	settings, err := p.settings(ctx)
	if err != nil {
		return AdminSink{}, err
	}
	row, err := scanSinkRow(p.Sinks.DB.QueryRow(ctx, `SELECT `+adminSinkColumns+`
  FROM elitea_runtime.audit_export_sinks WHERE id = $1 AND origin = 'project' AND project_id = $2`, sinkRowID(sinkID), projectID))
	if errors.Is(err, pgx.ErrNoRows) {
		return AdminSink{}, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	if err != nil {
		return AdminSink{}, fmt.Errorf("read the export sink: %w", err)
	}
	views, err := p.Sinks.withSecrets(ctx, []sinkRow{row})
	if err != nil {
		return AdminSink{}, err
	}
	return bare(views[0], projectID, settings.Enabled), nil
}

// checkNarrowing refuses what a project sink cannot have: a type other
// than webhook, a format other than elitea or ocsf, and the signal switch.
func checkNarrowing(typ, format *string, signals *bool) error {
	if typ != nil && !slices.Contains(projectSinkTypes, *typ) {
		return sinkError(SinkErrProjectSinkUnsupported, "a project sink is a webhook", nil)
	}
	if format != nil && *format != "" && !slices.Contains(projectSinkFormats, *format) {
		return sinkError(SinkErrProjectSinkUnsupported, "a project sink's format is elitea or ocsf", nil)
	}
	if signals != nil {
		return sinkError(SinkErrProjectSinkUnsupported, "a project sink has no signal switch of its own: it receives its project's signals", nil)
	}
	return nil
}

// checkCeilings refuses a mode or a content level above the ceilings,
// naming the ceiling.
func checkCeilings(settings ProjectSinkSettings, mode, contentLevel string) error {
	if mode == IdentityIdentified && settings.IdentityCeiling != IdentityIdentified {
		return sinkError(SinkErrAboveIdentityCeiling, fmt.Sprintf(
			"the identity mode identified is above the project sink identity ceiling (%s)", settings.IdentityCeiling), ErrAboveProjectCeiling)
	}
	if level, ok := contentLevelRank[contentLevel]; ok {
		if ceiling, ok := contentLevelRank[settings.ContentCeiling]; !ok || level > ceiling {
			return sinkError(SinkErrAboveContentCeiling, fmt.Sprintf(
				"the content level %s is above the project sink content ceiling (%s)", contentLevel, settings.ContentCeiling), nil)
		}
	}
	return nil
}

// ProjectSinkInput is a new project sink: the administrator sink's input
// narrowed (no type choice, no signal switch, no projects filter).
type ProjectSinkInput = SinkInput

// Create creates a sink of the project. in.Name is the bare name.
func (p *ProjectSinkService) Create(ctx context.Context, projectID objectids.ProjectID, in ProjectSinkInput, actor SinkActor) (AdminSink, error) {
	settings, err := p.allowed(ctx)
	if err != nil {
		return AdminSink{}, err
	}
	if !projectID.Valid() {
		return AdminSink{}, sinkError(SinkErrNotFound, "project not found", nil)
	}
	if !projectBareNameRe.MatchString(in.Name) {
		return AdminSink{}, sinkError(SinkErrNameInvalid, fmt.Sprintf("the sink name must be 1 to %d lower-case letters, digits or '_'", MaxProjectSinkNameLength), nil)
	}
	if in.Type == "" {
		in.Type = SinkTypeWebhook
	}
	if err := checkNarrowing(&in.Type, &in.Format, in.SignalsEnabled); err != nil {
		return AdminSink{}, err
	}
	mode := in.IdentityMode
	if mode == "" {
		mode = DefaultProjectIdentityCeiling
	}
	if !slices.Contains(IdentityModes(), mode) {
		return AdminSink{}, sinkError(SinkErrInvalidIdentityMode, ErrInvalidIdentityMode.Error(), ErrInvalidIdentityMode)
	}
	level := in.ContentLevel
	if level == "" {
		level = ContentLevelMetadata
	}
	if err := checkCeilings(settings, mode, level); err != nil {
		return AdminSink{}, err
	}
	in.Name = ProjectSinkStoredName(projectID, in.Name)
	// The scope is the project: a projects list is no part of its filter.
	if in.Filter != nil {
		f := *in.Filter
		f.Projects = nil
		in.Filter = &f
	}
	// A project sink receives its project's signals: the record's switch
	// is on, so the signal relay serves it (signals_switch.go).
	on := true
	in.SignalsEnabled = &on
	// A project sink starts pseudonymous, whatever the ceiling; identified
	// is the deliberate change of the identity path (setModeTx).
	in.IdentityMode = mode
	created, err := p.Sinks.create(ctx, sinkOwner{origin: SinkOriginProject, project: projectID}, in, actor, IdentityPseudonymous)
	if err != nil {
		return AdminSink{}, projectRefusal(err)
	}
	return bare(created, projectID, settings.Enabled), nil
}

// ProjectSinkPatch is a change of a project sink.
type ProjectSinkPatch = SinkPatch

// narrowingOnly reports whether a patch can only narrow what the sink
// receives: a disable, a filter or content level change (checked against
// the record in the transaction), the pseudonymous mode, secrets cleared.
// It changes nothing of where or how the sink sends and never enables it.
func narrowingOnly(patch ProjectSinkPatch) bool {
	if patch.Target != nil || patch.Format != nil || patch.Framing != nil || patch.AuthMode != nil ||
		patch.Options != nil || len(patch.Secrets) > 0 {
		return false
	}
	if patch.Enabled != nil && *patch.Enabled {
		return false
	}
	return patch.IdentityMode == nil || *patch.IdentityMode == IdentityPseudonymous
}

// Update changes a sink of the project. While the platform setting is off
// only a narrowing patch is allowed (narrowingOnly, and no wider filter or
// content level than the record's), so a project administrator can still
// disable a sink, tighten it or clear its secrets before the setting is
// turned on again; anything else is refused with project_sinks_disabled.
func (p *ProjectSinkService) Update(ctx context.Context, projectID objectids.ProjectID, sinkID string, patch ProjectSinkPatch, actor SinkActor) (AdminSink, error) {
	if err := p.complete(); err != nil {
		return AdminSink{}, err
	}
	settings, err := p.settings(ctx)
	if err != nil {
		return AdminSink{}, err
	}
	off := !settings.Enabled
	if off && !narrowingOnly(patch) {
		return AdminSink{}, errProjectSinksDisabled(narrowingAllowed)
	}
	if err := checkNarrowing(patch.Type, patch.Format, patch.SignalsEnabled); err != nil {
		return AdminSink{}, err
	}
	if patch.Filter != nil && patch.Filter.Projects != nil {
		return AdminSink{}, sinkError(SinkErrProjectSinkUnsupported, "a project sink's filter has no projects: it receives its own project's events", nil)
	}
	check := func(_ context.Context, _ pgx.Tx, before sinkRow, _ SinkDefinition, filter StoredFilter, mode string) error {
		// A value the write does not change may sit above a ceiling the
		// platform administrator lowered since: it is clamped at send, and
		// only a raise is refused.
		raisedMode := mode != before.IdentityMode && mode == IdentityIdentified
		raisedLevel := filter.ContentLevel != before.Filter.ContentLevel &&
			contentLevelRank[filter.ContentLevel] > contentLevelRank[before.Filter.ContentLevel]
		if off && (raisedLevel || filterWidened(before.Filter, filter)) {
			return errProjectSinksDisabled(narrowingAllowed)
		}
		checkMode, checkLevel := "", ""
		if raisedMode {
			checkMode = mode
		}
		if raisedLevel {
			checkLevel = filter.ContentLevel
		}
		return checkCeilings(settings, checkMode, checkLevel)
	}
	updated, err := p.Sinks.update(ctx, sinkOwner{origin: SinkOriginProject, project: projectID}, sinkID, patch, actor, check)
	if err != nil {
		return AdminSink{}, projectRefusal(err)
	}
	return bare(updated, projectID, settings.Enabled), nil
}

// Delete deletes a sink of the project. It is allowed while the setting
// is off: a delete only narrows.
func (p *ProjectSinkService) Delete(ctx context.Context, projectID objectids.ProjectID, sinkID string, actor SinkActor, reason string) error {
	if err := p.complete(); err != nil {
		return err
	}
	return p.Sinks.delete(ctx, sinkOwner{origin: SinkOriginProject, project: projectID}, sinkID, actor, reason)
}

// Test sends the test event to a sink of the project. The event names the
// project as its tenant.
func (p *ProjectSinkService) Test(ctx context.Context, projectID objectids.ProjectID, sinkID string, actor SinkActor) (SinkTestResult, error) {
	if _, err := p.allowed(ctx); err != nil {
		return SinkTestResult{}, err
	}
	if p.Tester == nil {
		return SinkTestResult{}, sinkError(SinkErrTestUnavailable, "the sink test is not available on this deployment", nil)
	}
	var owned bool
	if err := p.Sinks.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_sinks
  WHERE id = $1 AND origin = 'project' AND project_id = $2)`, sinkRowID(sinkID), projectID).Scan(&owned); err != nil {
		return SinkTestResult{}, fmt.Errorf("read the export sink: %w", err)
	}
	if !owned {
		return SinkTestResult{}, sinkError(SinkErrNotFound, "export sink not found", ErrSinkNotFound)
	}
	return p.Tester.test(ctx, sinkID, actor, projectID)
}

// projectRefusal maps the identity guard's ceiling refusal to the
// project's code.
func projectRefusal(err error) error {
	if errors.Is(err, ErrAboveProjectCeiling) {
		var refusal *SinkError
		if !errors.As(err, &refusal) || refusal.Code != SinkErrAboveIdentityCeiling {
			return sinkError(SinkErrAboveIdentityCeiling, "the identity mode identified is above the project sink identity ceiling", ErrAboveProjectCeiling)
		}
	}
	return err
}

// ProjectIdentityCeiling is the IdentityService.ProjectCeiling of the
// deployment: every project has the platform's project sink identity
// ceiling, read in the transaction of the change.
func ProjectIdentityCeiling(ctx context.Context, tx pgx.Tx, _ objectids.ProjectID) (string, error) {
	settings, err := ReadProjectSinkSettings(ctx, tx)
	if err != nil {
		return "", err
	}
	return settings.IdentityCeiling, nil
}

// goneProjectSinksSQL locks the sinks of deleted projects (E4.13a, after
// E0.16b): a project sink whose project has a deletion journal row
// (centry.project_deletions) and no project row, once none of its signal
// positions with something delivered is still due its final "deleted"
// checkpoint. While project sinks are off ($1 false) no relay serves the
// sink, so no final checkpoint can come: it goes at once, and the
// scheduler has no sink of the partition to wait for. The positions,
// checkpoints and secrets cascade (0305, 0337, 0380), so nothing a deleted
// project's sink held keeps a retention wait.
const goneProjectSinksSQL = `
SELECT k.id::text
  FROM elitea_runtime.audit_export_sinks AS k
 WHERE k.origin = 'project'
   AND elitea_runtime.security_signal_project_deleted(k.project_id::text)
   AND (NOT $1::boolean OR NOT EXISTS (
        SELECT 1 FROM elitea_runtime.audit_export_cursors c
         WHERE c.sink_id = k.id AND c.stream = 'security_signal'
           AND c.partition_key = k.project_id::text AND c.delivery_seq > 0
           AND k.enabled
           -- Once the scheduler removed the partition (its head is gone,
           -- after the final checkpoint or the export grace), nothing is
           -- left to wait for.
           AND EXISTS (SELECT 1 FROM elitea_runtime.security_signal_heads h WHERE h.partition = c.partition_key)
           AND NOT EXISTS (SELECT 1 FROM elitea_runtime.audit_export_checkpoints p
                            WHERE p.stream = c.stream AND p.sink_id = c.sink_id
                              AND p.partition_key = c.partition_key AND p.chain_status = 'deleted')))
 ORDER BY k.name
   FOR UPDATE OF k SKIP LOCKED`

// projectDeletionPrincipal is the actor of the audit event of a deleted
// project's sink removed by the export.
const projectDeletionPrincipal = "system:project_deletion"

// projectDeletionPresentSQL tells a database with the project test (0309)
// and the checkpoint table (0337) from one without.
const projectDeletionPresentSQL = `SELECT to_regprocedure('elitea_runtime.security_signal_project_deleted(text)') IS NOT NULL
	AND to_regclass('elitea_runtime.audit_export_checkpoints') IS NOT NULL`

// DeleteGoneProjectSinks deletes the sinks of deleted projects whose final
// checkpoint is out (goneProjectSinksSQL) and answers their stored names.
// A sink that is disabled, whose signal position never delivered anything,
// or that no relay serves (project sinks switched off) has no final
// checkpoint to wait for and goes at once; a sink that never gets one for
// another reason (a missing signing key) is held until the project's
// signal partition is gone, whose head the scheduler deletes after the
// export grace. Each removal writes its config.changed event (marked
// sink_disabled, the system actor) and deletes the sink's dead letters in
// the same transaction: a project created again with the id and a sink of
// the same name never re-drives the previous tenant's events.
func DeleteGoneProjectSinks(ctx context.Context, db DB) ([]string, error) {
	var present bool
	if err := db.QueryRow(ctx, projectDeletionPresentSQL).Scan(&present); err != nil {
		return nil, fmt.Errorf("check the project deletion test: %w", err)
	}
	if !present {
		return nil, nil
	}
	// Read outside the transaction: a database without the settings table
	// answers the defaults, never an aborted transaction.
	settings, err := ReadProjectSinkSettings(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("delete the sinks of deleted projects: %w", err)
	}
	conn, err := db.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("delete the sinks of deleted projects: %w", err)
	}
	defer conn.Release()
	var names []string
	err = pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		names = nil
		rows, err := tx.Query(ctx, goneProjectSinksSQL, settings.Enabled)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, id := range ids {
			gone, err := scanSinkRow(tx.QueryRow(ctx, `SELECT `+adminSinkColumns+`
  FROM elitea_runtime.audit_export_sinks WHERE id = $1::uuid`, id))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM elitea_runtime.audit_export_dead_letters WHERE sink = $1`, gone.Name); err != nil {
				return err
			}
			// The event first: the owner function deletes the record only
			// with it in this transaction (shared 0392, issue 3683).
			before := gone.state()
			if _, err := appendSinkWrite(ctx, tx, nil, sinkWrite{action: ActionSinkDeleted, before: &before,
				always: true, system: projectDeletionPrincipal}); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, deleteSinkSQL, gone.ID); err != nil {
				return err
			}
			names = append(names, gone.Name)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("delete the sinks of deleted projects: %w", err)
	}
	return names, nil
}
