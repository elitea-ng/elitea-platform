package signalconfig

// The per-project excerpt switch (ADR-0058 decision 7, story E7.2a, issue
// 2430; shared 0383, elitea_runtime.security_signal_project_content).
//
// The excerpt content level needs two parties: the platform administrator
// (the ceiling and the sink's level) and the project's administrator (this
// switch). Neither alone enables an excerpt (securitysignal.
// EffectiveContentLevel). In a deployment with one administrator the two
// parties are one person, and the control is one decision made twice.
//
// Every write is one config.changed security audit event in the write's
// transaction. Turning the switch on marks the event with the widening
// change excerpt_enabled, so the audit observer raises platform.sink_changed
// (high, a floor type, platform partition) with change:excerpt_enabled and
// the project id as a label, in the same transaction. The signal path never
// blocks the write: an observer failure leaves the write as it is and is
// counted (securitysignal.InstallAuditSignals). Turning it off writes the
// audit event only.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// ActionSecuritySignalsExcerptSet is the action of a switch write.
const ActionSecuritySignalsExcerptSet = "config.security_signals.project_excerpt.set"

// securitySignalsContentResource is the resource type of a switch write.
const securitySignalsContentResource = "security_signal_project_content"

// ProjectContent is a project's switch as the project's administrator sees
// it: whether the switch is on, and whether the platform ceiling allows an
// excerpt now. It never carries the ceiling's value or any other setting.
type ProjectContent struct {
	ExcerptEnabled   bool `json:"excerpt_enabled"`
	ExcerptAvailable bool `json:"excerpt_available"`
}

// ErrProjectContent refuses a switch write without a project or an author.
var ErrProjectContent = errors.New("security signal project content: a project and an author are required")

// ErrExcerptUnavailable refuses turning the switch on while the platform
// ceiling does not allow an excerpt: the switch would have no effect, and
// would raise platform.sink_changed for nothing. Turning it off is always
// allowed.
var ErrExcerptUnavailable = errors.New("security signal project content: the platform ceiling does not allow an excerpt")

const (
	readProjectContentSQL = `
SELECT excerpt_enabled FROM elitea_runtime.security_signal_project_content WHERE project_id = $1`
	// ensureProjectContentSQL makes the off row a project with no row
	// already reads as, so the first write has a row to lock; a concurrent
	// first write waits on the key and then does nothing.
	ensureProjectContentSQL = `
INSERT INTO elitea_runtime.security_signal_project_content (project_id, excerpt_enabled)
VALUES ($1, false) ON CONFLICT (project_id) DO NOTHING`
	// lockProjectContentSQL reads the value before the write and locks the
	// row (a new statement, so it sees a row another write just made):
	// two writes of one project are serialised and each sees the value the
	// other left.
	lockProjectContentSQL = `
SELECT excerpt_enabled FROM elitea_runtime.security_signal_project_content WHERE project_id = $1 FOR UPDATE`
	writeProjectContentSQL = `
UPDATE elitea_runtime.security_signal_project_content
   SET excerpt_enabled = $2, updated_by = $3, updated_at = now()
 WHERE project_id = $1`
)

// ProjectExcerptEnabled reads a project's switch. No row is off.
func ProjectExcerptEnabled(ctx context.Context, query platformconfig.QueryFunc, projectID objectids.ProjectID) (bool, error) {
	rows, err := query(ctx, readProjectContentSQL, projectID)
	if err != nil {
		return false, fmt.Errorf("security signal project content: read: %w", err)
	}
	defer rows.Close()
	enabled := false
	for rows.Next() {
		if err := rows.Scan(&enabled); err != nil {
			return false, fmt.Errorf("security signal project content: read: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("security signal project content: read: %w", err)
	}
	return enabled, nil
}

// ExcerptAvailable reports whether the platform ceiling allows an excerpt
// now: the stored content_level_ceiling, else the chart's boot default.
func ExcerptAvailable(ctx context.Context, query platformconfig.QueryFunc) (bool, error) {
	values, err := platformconfig.LoadVia(ctx, query, SectionSecuritySignals)
	if err != nil && !platformconfig.UndefinedTable(err) {
		return false, fmt.Errorf("security signal project content: read the ceiling: %w", err)
	}
	return SecuritySignalSettingsFromValues(values).ContentLevelCeiling == ContentLevelExcerpt, nil
}

// ReadProjectContent answers a project's switch and whether the ceiling
// allows an excerpt.
func ReadProjectContent(ctx context.Context, query platformconfig.QueryFunc, projectID objectids.ProjectID) (ProjectContent, error) {
	enabled, err := ProjectExcerptEnabled(ctx, query, projectID)
	if err != nil {
		return ProjectContent{}, err
	}
	available, err := ExcerptAvailable(ctx, query)
	if err != nil {
		return ProjectContent{}, err
	}
	return ProjectContent{ExcerptEnabled: enabled, ExcerptAvailable: available}, nil
}

// SetProjectExcerptTx writes a project's switch in tx and appends its
// config.changed event; turning it on (from off or no row) marks the event
// with the widening change excerpt_enabled. A write that keeps the value
// still writes the event (reason no_change), and raises nothing. Turning it
// on while the platform ceiling does not allow an excerpt is refused
// (ErrExcerptUnavailable) and writes nothing.
func SetProjectExcerptTx(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, authorID objectids.UserID, enabled bool) (ProjectContent, error) {
	if !projectID.Valid() || !authorID.Valid() {
		return ProjectContent{}, ErrProjectContent
	}
	available, err := ExcerptAvailable(ctx, txQuery(tx))
	if err != nil {
		return ProjectContent{}, err
	}
	if enabled && !available {
		return ProjectContent{}, ErrExcerptUnavailable
	}
	if _, err := tx.Exec(ctx, ensureProjectContentSQL, projectID); err != nil {
		return ProjectContent{}, fmt.Errorf("security signal project content: lock: %w", err)
	}
	before := false
	if err := tx.QueryRow(ctx, lockProjectContentSQL, projectID).Scan(&before); err != nil {
		return ProjectContent{}, fmt.Errorf("security signal project content: lock: %w", err)
	}
	if _, err := tx.Exec(ctx, writeProjectContentSQL, projectID, enabled, authorID); err != nil {
		return ProjectContent{}, fmt.Errorf("security signal project content: write: %w", err)
	}
	if err := appendProjectContentEvent(ctx, tx, projectID, authorID, before, enabled); err != nil {
		return ProjectContent{}, err
	}
	return ProjectContent{ExcerptEnabled: enabled, ExcerptAvailable: available}, nil
}

func appendProjectContentEvent(ctx context.Context, tx pgx.Tx, projectID objectids.ProjectID, authorID objectids.UserID, before, after bool) error {
	reasons := []string{"excerpt_enabled:" + strconv.FormatBool(after)}
	if before == after {
		reasons = append(reasons, "no_change")
	} else {
		reasons = append(reasons, "previous_excerpt_enabled:"+strconv.FormatBool(before))
	}
	appender, err := securitySignalsAppender()
	if err != nil {
		return fmt.Errorf("security signal project content: the audit appender: %w", err)
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       ActionSecuritySignalsExcerptSet,
		Effect:       securityaudit.EffectAllow,
		Reasons:      reasons,
		PrincipalRef: userref.Ref(authorID),
		ResourceType: securitySignalsContentResource,
		ResourceID:   projectID.String(),
	}.InProject(uuid.UUID(projectID))
	if after && !before {
		securityaudit.MarkSinkWidened(&event, securitysignal.SinkChangeExcerptEnabled)
	}
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("security signal project content: append the audit event: %w", err)
	}
	return nil
}
