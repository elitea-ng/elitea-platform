// Package posture is the security signal posture (ADR-0058 decisions 3 and
// 9): one list of the conditions under which the platform detects, records
// or alerts less than it should. The console's posture card (E5.3, #2405)
// and the read API (E5.2a #2404, E5.2b #2668) consume Read; nothing else
// computes a signal posture.
//
// It joins the existing sources and adds none of its own:
//
//   - inspection: securitysignal.InspectionPosture over the guardrail rows
//     (inspection_disabled, no_prompt_attack_detector_medium; E1.12, #2353);
//   - rules: rules.Evaluator.Posture (client_keyed_rules_off; E2.8, #3279);
//   - keys: keys.Set.KeyPosture, every key that is not present
//     (key_missing, key_invalid; E0.14, #3278), so a missing key never reads
//     as healthy;
//   - reconcile window: securitysignal.ReconcileWindowPosture (E1.9b, #2649);
//   - store: the store switch main.securitySignals.enabled (#3317). While it
//     is off only floor types are recorded, so it is an entry of its own and
//     never reads as healthy.
//
// It lives in its own package because it imports rules and keys, which
// import securitysignal; only the composition root imports it.
package posture

import (
	"context"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The sources of an entry.
const (
	SourceInspection      = "inspection"
	SourceRules           = "rules"
	SourceKeys            = "keys"
	SourceReconcileWindow = "reconcile_window"
	SourceStore           = "store"
)

// ReasonStoreDisabled is the reason of the store entry: the store switch is
// off. It is the ingest refusal reason of the same name.
const ReasonStoreDisabled = securitysignal.ReasonStoreDisabled

// storeDisabledMessage is the store entry's sentence.
const storeDisabledMessage = "the security signal store is switched off (main.securitySignals.enabled: false): only floor-type signals are recorded; " +
	"rules, notifications, console counts and sink export see nothing of the other types, so their counts read zero"

// The reasons of a key entry.
const (
	ReasonKeyMissing = "key_missing"
	ReasonKeyInvalid = "key_invalid"
)

// Entry is one posture entry.
type Entry struct {
	Source string
	Reason string
	// Message is the sentence the posture card shows.
	Message string
	// Rules are the rule ids a rules entry is about.
	Rules []string
	// Key is the key kind (and sink) a keys entry is about.
	Key string
}

// Database is what the posture reads through: a pool.
type Database interface {
	securitysignal.RowsQuerier
	securitysignal.RowQuerier
}

// Sources are the inputs of Read. A nil source contributes nothing.
type Sources struct {
	DB    Database
	Rules interface{ Posture() []rules.PostureEntry }
	Keys  interface{ KeyPosture() []keys.Entry }
	// ReconcileWindow is the gateway signal stream's max_age (0: the
	// default); read only with a DB.
	ReconcileWindow time.Duration
	// StoreDisabled is the store switch turned off
	// (securitysignal.Config.Enabled false).
	StoreDisabled bool
}

// Read answers the posture entries, in the order store, inspection, rules,
// keys, reconcile window. An error of a database read is returned with the entries
// of the other sources dropped: a posture that cannot be read is never shown
// as healthy.
func Read(ctx context.Context, s Sources) ([]Entry, error) {
	var out []Entry
	if s.StoreDisabled {
		out = append(out, Entry{Source: SourceStore, Reason: ReasonStoreDisabled, Message: storeDisabledMessage})
	}
	if s.DB != nil {
		inspection, err := securitysignal.InspectionPosture(ctx, s.DB)
		if err != nil {
			return nil, fmt.Errorf("security signal posture: %w", err)
		}
		for _, e := range inspection {
			out = append(out, Entry{Source: SourceInspection, Reason: e.Reason, Message: e.Message})
		}
	}
	if s.Rules != nil {
		for _, e := range s.Rules.Posture() {
			out = append(out, Entry{Source: SourceRules, Reason: e.Reason, Message: e.Message, Rules: e.Rules})
		}
	}
	if s.Keys != nil {
		out = append(out, keyEntries(s.Keys.KeyPosture())...)
	}
	if s.DB != nil {
		window, err := securitysignal.ReconcileWindowPosture(ctx, s.DB, s.ReconcileWindow)
		if err != nil {
			return nil, fmt.Errorf("security signal posture: %w", err)
		}
		for _, e := range window {
			out = append(out, Entry{Source: SourceReconcileWindow, Reason: e.Reason, Message: e.Message})
		}
	}
	return out, nil
}

// keyEntries is one entry per key that is not present.
func keyEntries(entries []keys.Entry) []Entry {
	var out []Entry
	for _, k := range entries {
		if k.State == keys.StatePresent {
			continue
		}
		reason := ReasonKeyMissing
		if k.State == keys.StateInvalid {
			reason = ReasonKeyInvalid
		}
		name := string(k.Kind)
		if k.Sink != "" {
			name += ":" + k.Sink
		}
		msg := fmt.Sprintf("security signal key %s is %s", name, k.State)
		if k.Reason != "" {
			msg += ": " + k.Reason
		}
		out = append(out, Entry{Source: SourceKeys, Reason: reason, Message: msg, Key: name})
	}
	return out
}
