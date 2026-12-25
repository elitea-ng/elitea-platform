package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
)

func init() {
	factories.Drain = func(e *upgradeEnv) (upgrade.Drainer, error) {
		dsn, ok := e.Lookup(upgrade.EnvMainDatabaseURL)
		if !ok || dsn == "" {
			return nil, fmt.Errorf("%w: %s is required", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
		}
		return &drainer{
			dsn:      dsn,
			streams:  func() (guidswitch.CommandStreams, func(), error) { return switchStreams(true) },
			counters: func() (guidswitch.BudgetCounters, func(), error) { return switchBudgetCounters(true) },
		}, nil
	}
}

// Keys of what the drainer saves through the ledger before it changes it.
const (
	maintenanceKind = "maintenance"
	maintenanceKey  = "main"

	maintenanceSection = "maintenance"
	maintenanceSetting = "maintenance_enabled"
	maintenanceAuthor  = "elitea-migrate upgrade"
)

// drainer waits for work to finish and keeps the platform's maintenance setting
// (B1, B3, B8 and the return). It is written for the one rule that matters here:
// it never keeps a connection to the original database between two calls. A
// session on the original would block CREATE DATABASE ... TEMPLATE and the
// rename, so every call opens its own connection and closes it before it
// returns.
type drainer struct {
	// dsn is the main database under its name: the original in the window, the
	// converted database after the swap.
	dsn      string
	streams  func() (guidswitch.CommandStreams, func(), error)
	counters func() (guidswitch.BudgetCounters, func(), error)
	// waiter makes the Waiter of a call. Tests set one on their own clock.
	waiter func(env upgrade.Env) upgrade.Waiter
}

func (d *drainer) waiterFor(env upgrade.Env) upgrade.Waiter {
	if d.waiter != nil {
		return d.waiter(env)
	}
	return upgrade.Waiter{Clock: env.Clock, Every: 5 * time.Second}
}

// connect opens one connection. The error never holds the DSN.
func (d *drainer) connect(ctx context.Context) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(d.dsn)
	if err != nil {
		return nil, fmt.Errorf("%w: %s is not a valid PostgreSQL URL", upgrade.ErrUsage, upgrade.EnvMainDatabaseURL)
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connect to the database %q: %w", cfg.Database, err)
	}
	return conn, nil
}

// maintenanceRow is what the ledger keeps of the setting before the upgrade
// changed it.
type maintenanceRow struct {
	// Skipped: the release has no platform settings table, so there is no
	// maintenance setting to set.
	Skipped bool `json:"skipped,omitempty"`
	// Present: the row existed. Value is its JSON.
	Present bool            `json:"present,omitempty"`
	Value   json.RawMessage `json:"value,omitempty"`
}

const platformConfigTable = "centry.platform_config"

// EnterMaintenance saves the old value, then turns maintenance on (B1). It only
// blocks new work: callers without an administration permission get 503. A
// release that has no such setting is skipped, and the log says so.
func (d *drainer) EnterMaintenance(ctx context.Context, env upgrade.Env) error {
	conn, err := d.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	var have bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, platformConfigTable).Scan(&have); err != nil {
		return fmt.Errorf("read the database: %w", err)
	}
	var row maintenanceRow
	if !have {
		row.Skipped = true
	} else {
		var raw []byte
		err := conn.QueryRow(ctx, `SELECT value FROM `+platformConfigTable+` WHERE section = $1 AND key = $2`,
			maintenanceSection, maintenanceSetting).Scan(&raw)
		switch {
		case err == nil:
			row.Present, row.Value = true, raw
		case errors.Is(err, pgx.ErrNoRows):
		default:
			return fmt.Errorf("read the maintenance setting: %w", err)
		}
	}
	body, err := json.Marshal(row)
	if err != nil {
		return err
	}
	// Record, then act. The first value that was saved is the one that counts, so
	// a second call after a crash cannot replace it with the value that this
	// function set.
	stored, err := env.Ledger.SaveOnce(ctx, upgrade.ScopeRun, maintenanceKind, maintenanceKey, body)
	if err != nil {
		return fmt.Errorf("save the maintenance setting: %w", err)
	}
	var saved maintenanceRow
	if err := json.Unmarshal(stored, &saved); err != nil {
		return fmt.Errorf("read the saved maintenance setting: %w", err)
	}
	if saved.Skipped {
		env.Log.Info("this release has no maintenance setting; the quiet wait goes on without it")
		return nil
	}
	if err := writeMaintenance(ctx, conn, json.RawMessage("true")); err != nil {
		return err
	}
	env.Log.Info("maintenance is on: callers without an administration permission get 503", "was_set", saved.Present)
	return nil
}

func writeMaintenance(ctx context.Context, conn *pgx.Conn, value json.RawMessage) error {
	_, err := conn.Exec(ctx, `
INSERT INTO `+platformConfigTable+` (section, key, value, updated_at, updated_by)
VALUES ($1, $2, $3::jsonb, (now() AT TIME ZONE 'UTC'), $4)
ON CONFLICT (section, key)
DO UPDATE SET value = EXCLUDED.value, updated_at = (now() AT TIME ZONE 'UTC'), updated_by = EXCLUDED.updated_by`,
		maintenanceSection, maintenanceSetting, string(value), maintenanceAuthor)
	if err != nil {
		return fmt.Errorf("write the maintenance setting: %w", err)
	}
	return nil
}

// LeaveMaintenance puts the saved value back on the database that the main name
// points to now. With nothing saved, or a saved skip, it does nothing. It can be
// called again.
func (d *drainer) LeaveMaintenance(ctx context.Context, env upgrade.Env) error {
	all, err := env.Ledger.Saved(ctx, upgrade.ScopeRun, maintenanceKind)
	if err != nil {
		return fmt.Errorf("read the saved maintenance setting: %w", err)
	}
	body, ok := all[maintenanceKey]
	if !ok {
		return nil
	}
	var saved maintenanceRow
	if err := json.Unmarshal(body, &saved); err != nil {
		return fmt.Errorf("read the saved maintenance setting: %w", err)
	}
	if saved.Skipped {
		return nil
	}
	conn, err := d.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if saved.Present {
		err = writeMaintenance(ctx, conn, saved.Value)
	} else {
		_, err = conn.Exec(ctx, `DELETE FROM `+platformConfigTable+` WHERE section = $1 AND key = $2`, maintenanceSection, maintenanceSetting)
		if err != nil {
			err = fmt.Errorf("remove the maintenance setting: %w", err)
		}
	}
	if err != nil {
		return err
	}
	env.Log.Info("maintenance is back to what it was before the upgrade", "was_set", saved.Present)
	return nil
}

// WaitRuns waits until no run is open, or until bound. A bound that runs out is
// not an error: the runs that are left are ended on the copy (B1). It returns how
// many were left at the last look.
func (d *drainer) WaitRuns(ctx context.Context, env upgrade.Env, bound time.Duration) (int, error) {
	conn, err := d.connect(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	left := int64(0)
	err = d.waiterFor(env).Until(ctx, "wait for open runs", bound, 0, func(ctx context.Context) (bool, string, error) {
		n, err := guidswitch.OpenRuns(ctx, conn)
		if err != nil {
			return false, "", err
		}
		left = n
		if n > 0 {
			env.Log.Info("runs are still open", "runs", n)
		}
		return n == 0, fmt.Sprintf("%d runs are still open", n), nil
	})
	if errors.Is(err, upgrade.ErrWaitBound) {
		return int(left), nil
	}
	return int(left), err
}

// Settle waits, with main and the scheduler still running, for the security audit
// outbox to be empty and the export cursors to be at the end for AuditQuiet in a
// row, and then for every budget counter to be within the tolerance of its ledger
// row (B3). A bound that runs out is an error, and the run returns. An audit that
// stays behind is a refusal, because delivery of audit events is a security
// property and only a person can repair or remove a dead sink.
func (d *drainer) Settle(ctx context.Context, env upgrade.Env, b upgrade.DrainBounds) error {
	counters, closeCounters, err := d.counters()
	if err != nil {
		return err
	}
	defer closeCounters()
	conn, err := d.connect(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	w := d.waiterFor(env)

	err = w.Until(ctx, "wait for the security audit", b.AuditBound, b.AuditQuiet, func(ctx context.Context) (bool, string, error) {
		err := guidswitch.CheckAuditOutbox(ctx, conn)
		if errors.Is(err, guidswitch.ErrAuditOutboxPending) || errors.Is(err, guidswitch.ErrAuditExportBehind) {
			return false, err.Error(), nil
		}
		return err == nil, "", err
	})
	if errors.Is(err, upgrade.ErrWaitBound) {
		return upgrade.Refuse(fmt.Errorf("%w; if the exporter is down, repair it; if it is not wanted any more, remove its setting", err))
	}
	if err != nil {
		return err
	}
	env.Log.Info("the security audit is delivered")

	err = w.Until(ctx, "wait for the budget counters", b.CountersBound, 0, func(ctx context.Context) (bool, string, error) {
		err := guidswitch.CheckCounters(ctx, conn, counters, 0)
		if errors.Is(err, guidswitch.ErrCountersAhead) {
			return false, err.Error(), nil
		}
		return err == nil, "", err
	})
	if err != nil {
		return err
	}
	env.Log.Info("the budget counters agree with the ledger")
	return nil
}

// PurgeStreams removes every pending command from the command streams (B8). Every
// one belongs to a run that B6 ended. Without a command stream there is nothing
// to do.
func (d *drainer) PurgeStreams(ctx context.Context, env upgrade.Env) error {
	streams, closeStreams, err := d.streams()
	if err != nil {
		return err
	}
	defer closeStreams()
	if streams == nil {
		env.Log.Info("no command stream is configured; nothing to purge")
		return nil
	}
	purger, ok := streams.(interface {
		Purge(ctx context.Context) (int64, error)
	})
	if !ok {
		return errors.New("the command streams cannot be purged")
	}
	n, err := purger.Purge(ctx)
	if err != nil {
		return err
	}
	env.Log.Info("the command streams are purged", "commands", n)
	return nil
}

// PurgeCounters removes every budget counter of the new form (the first act of
// every retry, and a step of the return). Without a counter stream there is
// nothing to do.
func (d *drainer) PurgeCounters(ctx context.Context, env upgrade.Env) error {
	counters, closeCounters, err := d.counters()
	if err != nil {
		return err
	}
	defer closeCounters()
	n, err := guidswitch.PurgeNewFormCounters(ctx, counters)
	if err != nil {
		return err
	}
	if n > 0 {
		env.Log.Info("budget counters of the new form are removed", "counters", n)
	}
	return nil
}
