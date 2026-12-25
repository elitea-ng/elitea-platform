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
//   - no_checkpoint_receiver (CheckpointReceiverPosture, E4.15b): no one
//     outside the database receives the signed chain.checkpoint events
//     (E4.8, E4.15), so a database writer could rewrite a chain and its
//     heads unseen. Checkpoints are never filtered (Filter.Admits), so any
//     enabled, served operator or administrator sink that is not paused and
//     has not failed for CheckpointFailingFor receives them while the
//     signing key is present; the entry holds when there is none, or the
//     key is missing. A project sink (E4.13a) receives only its own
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
	// NoSigningKey is the checkpoint signing key missing or invalid: no
	// checkpoint is signed, so no sink receives one. The posture sets it
	// from the key posture at each read.
	NoSigningKey bool
}

// The causes of a no_checkpoint_receiver entry (PostureSink.Detail).
const (
	CheckpointReceiverNoSink         = "no_sink"
	CheckpointReceiverSinksUnhealthy = "sinks_unhealthy"
	CheckpointReceiverNoSigningKey   = "signing_key_missing"
)

// CheckpointSink is what CheckpointReceiverPosture reads of one enabled,
// served sink record.
type CheckpointSink struct {
	Name string
	// Paused and Failing are the sink's health: paused for a refused
	// credential, or failing for at least CheckpointFailingFor (its last
	// recorded failure that long after its last success, or with no success
	// yet). A single failed delivery that the next one clears is not a lost
	// receiver: its sink_failing entry says so on its own.
	Paused, Failing bool
}

// CheckpointFailingFor is how long a failing sink must have failed, after
// its last success, before it stops counting as a checkpoint receiver.
const CheckpointFailingFor = 15 * time.Minute

// failingReceiver reports a failing sink that no longer counts as a
// checkpoint receiver.
func failingReceiver(errorAt time.Time, lastSuccessAt *time.Time) bool {
	return lastSuccessAt == nil || errorAt.Sub(*lastSuccessAt) >= CheckpointFailingFor
}

// CheckpointReceiverPosture is the no_checkpoint_receiver entry: held (ok
// true) when no sink of sinks, the enabled and served ones, is healthy, or
// when the signing key is missing so no checkpoint is signed. Detail names
// the cause.
func CheckpointReceiverPosture(sinks []CheckpointSink, signingKey bool) (PostureSink, bool) {
	entry := PostureSink{Reason: PostureNoCheckpointReceive}
	if len(sinks) == 0 {
		entry.Detail = CheckpointReceiverNoSink
		return entry, true
	}
	if !signingKey {
		entry.Detail = CheckpointReceiverNoSigningKey
		return entry, true
	}
	for _, s := range sinks {
		if !s.Paused && !s.Failing {
			return PostureSink{}, false
		}
	}
	entry.Detail = CheckpointReceiverSinksUnhealthy
	return entry, true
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
   AND (origin <> 'project' OR ($2::boolean AND project_id IS NOT NULL AND project_id <> '00000000-0000-0000-0000-000000000000'::uuid
                                  AND name LIKE 'p' || replace(project_id::text, '-', '') || '\_%'))
 ORDER BY name`

// ReadPosture answers the export posture entries in sink name order:
// signals off, then paused or failing, then no_checkpoint_receiver last.
func ReadPosture(ctx context.Context, db RowsQuerier, cfg PostureConfig) ([]PostureSink, error) {
	if cfg.Off {
		entry, _ := CheckpointReceiverPosture(nil, !cfg.NoSigningKey)
		return []PostureSink{entry}, nil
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
	receivers := make([]CheckpointSink, 0, len(records))
	for _, r := range records {
		receiver := CheckpointSink{Name: r.name}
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
			receiver.Paused = true
		case r.errorClass != nil && r.errorAt != nil && (r.lastSuccessAt == nil || r.errorAt.After(*r.lastSuccessAt)):
			health = append(health, PostureSink{Reason: PostureSinkFailing, Sink: r.name, Detail: *r.errorClass, Since: r.errorAt})
			receiver.Failing = failingReceiver(*r.errorAt, r.lastSuccessAt)
		}
		// A project sink receives only its own project's checkpoints: it
		// is never the receiver of the platform's chains.
		if r.origin != SinkOriginProject {
			receivers = append(receivers, receiver)
		}
	}
	out := slices.Concat(signalsOff, health)
	if entry, held := CheckpointReceiverPosture(receivers, !cfg.NoSigningKey); held {
		out = append(out, entry)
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
