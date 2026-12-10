package auditexport

// The per-sink security signal switch (ADR-0058 decision 6, story E0.8b,
// issue 2633).
//
// Two layers decide whether a sink receives security signals:
//
//  1. The whole-feature gate ELITEA_SECURITY_SIGNALS_EXPORT_ENABLED
//     (main.securitySignals.exportEnabled, E0.8a). With it false the signal
//     relay does not exist, so no signal leaves on any sink, whatever layer
//     2 says.
//  2. With the gate on, each sink's effective switch. For an implicit
//     environment sink (otlp, webhook) it is the variable
//     ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED (main.auditExport.signals.enabled)
//     when it is set, else the sink record's signals_enabled column (shared
//     0313) when it is not NULL, else the record's seeded_fresh: on for a
//     fresh install, off for an upgrade, so a customer's SIEM never receives
//     a new event type without an operator deciding so.
//
// The column and seeded_fresh are read at every relay pass. A sink whose
// switch is off has no signal stream position: when the process first sees
// it off (at start, or when it turns from on to off) the pass deletes any it
// had, so it neither holds signal retention back nor reports the rows it
// never received as lost, and a sink switched on later starts at the newest
// signal, as a new sink does. While it stays off nothing recreates them (only
// sinks that are on get positions), so later passes do not delete again. The
// same transition logs the off notice, naming the sink, the reason and the
// setting that turns it on: once at start, and again after every on-to-off
// change.

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// EnvSignalsEnabled is the signal switch of the implicit environment sinks
// (main.auditExport.signals.enabled). Unset is not false: unset falls back
// to the sink record (SignalSwitch).
const EnvSignalsEnabled = "ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED"

// SignalsSettingName is the chart value an operator sets to turn the signals
// of the environment sinks on, named in the start-up notice.
const SignalsSettingName = "main.auditExport.signals.enabled"

// SignalSwitchReason says which layer decided a sink's switch.
type SignalSwitchReason string

const (
	// SignalSwitchVariable: ELITEA_AUDIT_EXPORT_SIGNALS_ENABLED is set.
	SignalSwitchVariable SignalSwitchReason = "variable"
	// SignalSwitchSinkSetting: the record's signals_enabled column.
	SignalSwitchSinkSetting SignalSwitchReason = "sink_setting"
	// SignalSwitchFreshInstall: unset, and the install was fresh.
	SignalSwitchFreshInstall SignalSwitchReason = "fresh_install_default"
	// SignalSwitchUpgrade: unset, and the install was an upgrade.
	SignalSwitchUpgrade SignalSwitchReason = "upgrade_default"
	// SignalSwitchNoInstallFact: unset, and the record holds no install fact
	// (seeded_fresh NULL: a record not seeded by the upgrade). Off until set.
	SignalSwitchNoInstallFact SignalSwitchReason = "no_install_fact"
	// SignalSwitchNoRecord: the configured sink has no record on this pass
	// (only a concurrent prune; the relay makes the record first). Off for
	// the pass, with no notice and no change of the remembered state.
	SignalSwitchNoRecord SignalSwitchReason = "no_record"
)

// SignalSwitch is the effective per-sink switch: variable when set, else
// column when not NULL, else seededFresh. A NULL seeded_fresh (a record an
// administrator or a project made) is off until set, like an upgrade.
func SignalSwitch(variable, column, seededFresh *bool) (bool, SignalSwitchReason) {
	switch {
	case variable != nil:
		return *variable, SignalSwitchVariable
	case column != nil:
		return *column, SignalSwitchSinkSetting
	case seededFresh == nil:
		return false, SignalSwitchNoInstallFact
	case *seededFresh:
		return true, SignalSwitchFreshInstall
	default:
		return false, SignalSwitchUpgrade
	}
}

// parseSignalsVariable reads EnvSignalsEnabled: nil when unset or empty,
// else exactly true or false (any case), the values the chart, the schema
// and the docs name. 1, t and the other strconv.ParseBool spellings are
// refused, so the variable means the same set by the chart or by hand.
func parseSignalsVariable(raw string) (*bool, error) {
	var b bool
	switch strings.ToLower(raw) {
	case "":
		return nil, nil
	case "true":
		b = true
	case "false":
		b = false
	default:
		return nil, fmt.Errorf("%q is not true or false", raw)
	}
	return &b, nil
}

// sinkSwitchSQL reads the switch inputs of the configured environment sinks
// ($1 names).
const sinkSwitchSQL = `
SELECT name, signals_enabled, seeded_fresh
  FROM elitea_runtime.audit_export_sinks
 WHERE origin = 'operator' AND name = ANY($1::text[])`

// releaseSignalPositionsSQL deletes the positions of sinks whose switch is
// off on a stream ($1 stream, $2 sink names).
const releaseSignalPositionsSQL = `
DELETE FROM elitea_runtime.audit_export_cursors AS c
 USING elitea_runtime.audit_export_sinks AS k
 WHERE c.stream = $1 AND c.sink_id = k.id AND k.origin = 'operator' AND k.name = ANY($2::text[])`

// signalGate is the per-sink switch of one relay. Nil on the streams that
// are not signals.
type signalGate struct {
	variable *bool
	// environmentOnly applies variable to the environment sinks only.
	environmentOnly bool
	mu              sync.Mutex
	// off is the switch state this process last saw per sink; absent means
	// not seen yet (treated as on, so the first off is a transition).
	off map[string]bool
}

func newSignalGate(variable *bool) *signalGate {
	return &signalGate{variable: variable, off: map[string]bool{}}
}

// sinksOff returns the configured sinks whose switch is off, with the
// reason, as of now.
func (g *signalGate) sinksOff(ctx context.Context, db DB, names []string) (map[string]SignalSwitchReason, error) {
	rows, err := db.Query(ctx, sinkSwitchSQL, names)
	if err != nil {
		return nil, fmt.Errorf("read the sink signal switches: %w", err)
	}
	type record struct {
		name        string
		column      *bool
		seededFresh *bool
	}
	records, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record, error) {
		var r record
		err := row.Scan(&r.name, &r.column, &r.seededFresh)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the sink signal switches: %w", err)
	}
	off := map[string]SignalSwitchReason{}
	found := map[string]bool{}
	for _, r := range records {
		found[r.name] = true
		// The variable is the switch of the two environment sinks only: in
		// the dynamic set (E4.1a) a sink of the sinks file is decided by its
		// record. A fixed set (tests, and the relays built before E4.1a)
		// applies it to every sink it names.
		variable := g.variable
		if g.environmentOnly && !IsEnvironmentSink(SinkOriginOperator, r.name) {
			variable = nil
		}
		if on, why := SignalSwitch(variable, r.column, r.seededFresh); !on {
			off[r.name] = why
		}
	}
	// A configured sink without a record (ensureSinksSQL makes one first, so
	// only a concurrent prune) is treated as off for this pass.
	for _, name := range names {
		if !found[name] {
			off[name] = SignalSwitchNoRecord
		}
	}
	return off, nil
}

// observe records this pass's switch of one sink and reports whether it is
// a transition to off: the first time this process sees the sink off, or
// off after on. A no_record pass changes nothing and is no transition.
func (g *signalGate) observe(sink string, why SignalSwitchReason, isOff bool) bool {
	if why == SignalSwitchNoRecord {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	was, seen := g.off[sink]
	g.off[sink] = isOff
	return isOff && (!seen || !was)
}

// forget drops the remembered state of sinks, so their next off pass is a
// transition again (after a failed release).
func (g *signalGate) forget(sinks []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, sink := range sinks {
		delete(g.off, sink)
	}
}

// signalSwitchHelp is the notice's explanation of a reason.
func signalSwitchHelp(why SignalSwitchReason) string {
	switch why {
	case SignalSwitchVariable:
		return EnvSignalsEnabled + " is false"
	case SignalSwitchSinkSetting:
		return "the sink record's signals_enabled is false"
	case SignalSwitchNoInstallFact:
		return "the sink record holds no install fact, and signals stay off on it until an operator turns them on"
	default:
		return "this install was upgraded, and signals stay off on an existing sink until an operator turns them on"
	}
}
