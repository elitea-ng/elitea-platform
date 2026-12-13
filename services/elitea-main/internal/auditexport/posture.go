package auditexport

// The export entries of the security signal posture (ADR-0058 decision 9,
// story E5.18, issue 2678): what the console's posture card says about the
// sinks. One read of the enabled sink records answers all three:
//
//   - signals_off: an enabled sink that receives no security signals, by
//     the switch of signals_switch.go (E0.8b), or because the whole-feature
//     gate ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED is false;
//   - paused or failing: a sink paused for a refused credential (E4.16), or
//     whose last recorded failure is newer than its last success;
//   - no_checkpoint_receiver: no enabled sink is served, so no one outside
//     the database receives the signed chain.checkpoint events (E4.8, E4.15).
//     Every served operator or administrator sink receives every
//     checkpoint (a filter never drops one), so "one of them is served" is
//     the condition. A project sink (E4.13a) receives only its own
//     project's checkpoints, so it never answers it.
//
// A project sink is read only while the platform setting
// project_sinks_enabled is on, as the export serves it (enabledSinksSQL).

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The reasons of an export posture entry.
const (
	PostureSinkSignalsOff      = "sink_signals_off"
	PostureSinkPaused          = "sink_paused"
	PostureSinkFailing         = "sink_failing"
	PostureNoCheckpointReceive = "no_checkpoint_receiver"
)

// PostureSink is one export posture entry.
type PostureSink struct {
	Reason string
	// Sink is the sink name ("" for no_checkpoint_receiver).
	Sink string
	// Detail is the switch reason (signals_off), the error class
	// (sink_failing) or the paused reason (sink_paused).
	Detail string
	// Since is when the pause started or the failure was recorded.
	Since *time.Time
}

// PostureConfig is the export configuration the posture reads beside the
// records.
type PostureConfig struct {
	// Off is an export that is not configured: no sink is served, whatever
	// records exist, so only no_checkpoint_receiver applies.
	Off bool
	// SignalsGate is ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED: false means no
	// sink receives a signal.
	SignalsGate bool
	// SignalsVariable is ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED, the switch of
	// the two environment sinks (nil: unset).
	SignalsVariable *bool
	// AdministratorSinks is the operator switch of the administrator sinks:
	// false leaves their records undelivered.
	AdministratorSinks bool
}

// PostureConfig is the posture configuration of the running export.
func (s *Service) PostureConfig() PostureConfig {
	if s == nil {
		return PostureConfig{Off: true}
	}
	return PostureConfig{SignalsGate: s.cfg.SecuritySignals, SignalsVariable: s.cfg.SignalsEnabled, AdministratorSinks: s.cfg.AdministratorSinks}
}

// postureSinksSQL reads the enabled sink records an export can deliver to
// ($1 served origins, $2 whether project sinks are allowed), with the gate
// of enabledSinksSQL: never the internal dead-letter label.
const postureSinksSQL = `
SELECT name, origin, signals_enabled, seeded_fresh, health, paused_reason, paused_since,
       last_error_class, last_error_at, last_success_at
  FROM elitea_runtime.audit_export_sinks
 WHERE enabled AND type <> 'internal' AND origin = ANY($1::text[])
   AND (origin <> 'project' OR ($2::boolean AND project_id > 0 AND name LIKE 'p' || project_id::text || '\_%'))
 ORDER BY name`

// ReadPosture answers the export posture entries in sink name order:
// signals off, then paused or failing, then no_checkpoint_receiver last.
func ReadPosture(ctx context.Context, db RowsQuerier, cfg PostureConfig) ([]PostureSink, error) {
	if cfg.Off {
		return []PostureSink{{Reason: PostureNoCheckpointReceive}}, nil
	}
	settings, err := ReadProjectSinkSettings(ctx, db)
	if err != nil {
		return nil, err
	}
	rows, err := db.Query(ctx, postureSinksSQL, ServedOrigins(cfg.AdministratorSinks), settings.Enabled)
	if err != nil {
		return nil, fmt.Errorf("read the export sinks: %w", err)
	}
	type record struct {
		name, origin, health                string
		column, seededFresh                 *bool
		pausedReason, errorClass            *string
		pausedSince, errorAt, lastSuccessAt *time.Time
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var r record
		err := row.Scan(&r.name, &r.origin, &r.column, &r.seededFresh, &r.health, &r.pausedReason, &r.pausedSince,
			&r.errorClass, &r.errorAt, &r.lastSuccessAt)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the export sinks: %w", err)
	}
	var signalsOff, health []PostureSink
	receiver := false
	for _, r := range records {
		receiver = receiver || r.origin != SinkOriginProject
		if reason, off := signalsOffReason(cfg, r.origin, r.name, r.column, r.seededFresh); off {
			signalsOff = append(signalsOff, PostureSink{Reason: PostureSinkSignalsOff, Sink: r.name, Detail: reason})
		}
		switch {
		case r.health == SinkHealthPaused:
			detail := string(FailureCredentialRefused)
			if r.pausedReason != nil {
				detail = *r.pausedReason
			}
			health = append(health, PostureSink{Reason: PostureSinkPaused, Sink: r.name, Detail: detail, Since: r.pausedSince})
		case r.errorClass != nil && r.errorAt != nil && (r.lastSuccessAt == nil || r.errorAt.After(*r.lastSuccessAt)):
			health = append(health, PostureSink{Reason: PostureSinkFailing, Sink: r.name, Detail: *r.errorClass, Since: r.errorAt})
		}
	}
	out := slices.Concat(signalsOff, health)
	if !receiver {
		out = append(out, PostureSink{Reason: PostureNoCheckpointReceive})
	}
	return out, nil
}

// The switch reason of a sink whose signals are off because the
// whole-feature gate is false.
const signalsGateOff = "export_gate_off"

// signalsOffReason applies the gate and the per-sink switch as the signal
// relay does (the variable is the environment sinks' switch only).
func signalsOffReason(cfg PostureConfig, origin, name string, column, seededFresh *bool) (string, bool) {
	if !cfg.SignalsGate {
		return signalsGateOff, true
	}
	variable := cfg.SignalsVariable
	if !IsEnvironmentSink(origin, name) {
		variable = nil
	}
	on, why := SignalSwitch(variable, column, seededFresh)
	return string(why), !on
}
