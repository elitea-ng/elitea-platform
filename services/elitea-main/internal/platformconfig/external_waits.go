package platformconfig

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

// A run that waits for an external condition (ADR-0045 Amendment 1, A1.5,
// owner decision 2026-12-18). The keys live in SectionApprovals next to the
// chain limits: a wait is part of an unattended run's budget.
const (
	// KeyApprovalsExternalWaits turns the wait on or off. Off: wait_for_ci
	// admits no new wait (the tool answers external_waits_disabled); open
	// waits run to their end. Default on.
	KeyApprovalsExternalWaits = "external_waits"
	// KeyApprovalsExternalWaitMaxMinutes is the longest wait; a longer
	// timeout_minutes is lowered to it. Default 360, bound 1-2880.
	KeyApprovalsExternalWaitMaxMinutes = "external_wait_max_minutes"
	// KeyApprovalsExternalWaitDefaultMinutes is the wait when the tool names
	// no timeout. Default 180, bound 1 to the maximum.
	KeyApprovalsExternalWaitDefaultMinutes = "external_wait_default_minutes"
	// KeyApprovalsExternalWaitMaxParkedPerProject caps the open waits of one
	// project. Default 25, bound 1-1000; above it: too_many_waits.
	KeyApprovalsExternalWaitMaxParkedPerProject = "external_wait_max_parked_per_project"
	// KeyApprovalsExternalWaitWebhookRecheck turns on the webhook re-check
	// accelerator (A1.7, story C4). Default off; nothing reads it before C4.
	KeyApprovalsExternalWaitWebhookRecheck = "external_wait_webhook_recheck"
)

// ExternalWaitSettingsFromValues is the overlay of SectionApprovals. A value
// of the wrong type keeps the default, a value out of range is clamped, and
// a default above the maximum is lowered to it.
func ExternalWaitSettingsFromValues(values Values) externalwait.Settings {
	settings := externalwait.DefaultSettings()
	settings.Enabled = values.Bool(KeyApprovalsExternalWaits, true)
	settings.WebhookRecheck = values.Bool(KeyApprovalsExternalWaitWebhookRecheck, false)
	settings.MaxMinutes = int(wholeInRange(values, KeyApprovalsExternalWaitMaxMinutes,
		externalwait.DefaultMaxMinutes, externalwait.MinBoundMinutes, externalwait.MaxBoundMinutes))
	settings.DefaultMinutes = int(wholeInRange(values, KeyApprovalsExternalWaitDefaultMinutes,
		externalwait.DefaultDefaultMinutes, externalwait.MinBoundMinutes, externalwait.MaxBoundMinutes))
	settings.DefaultMinutes = min(settings.DefaultMinutes, settings.MaxMinutes)
	settings.MaxParkedPerProject = int(wholeInRange(values, KeyApprovalsExternalWaitMaxParkedPerProject,
		externalwait.DefaultMaxParkedPerProject, externalwait.MinParkedPerProject, externalwait.MaxParkedPerProjectBound))
	return settings
}

// LoadExternalWaitSettings reads the wait part of SectionApprovals. A
// database without the table never saved it and answers the defaults.
func LoadExternalWaitSettings(ctx context.Context, pool *pgxpool.Pool) (externalwait.Settings, error) {
	values, err := Load(ctx, pool, SectionApprovals)
	if UndefinedTable(err) {
		return externalwait.DefaultSettings(), nil
	}
	if err != nil {
		return externalwait.DefaultSettings(), err
	}
	return ExternalWaitSettingsFromValues(values), nil
}

// ExternalWaitSettingsSource reads the settings on every call: the approvals
// section is live and nothing caches it.
type ExternalWaitSettingsSource struct {
	Pool *pgxpool.Pool
}

// Get reads the settings.
func (s ExternalWaitSettingsSource) Get(ctx context.Context) (externalwait.Settings, error) {
	return LoadExternalWaitSettings(ctx, s.Pool)
}
