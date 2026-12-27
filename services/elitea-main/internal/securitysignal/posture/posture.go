// Package posture is the security signal posture (ADR-0058 decisions 3 and
// 9): one list of the conditions under which the platform detects, records
// or alerts less than it should. The route GET
// /api/v2/console/security_signals/posture (E5.18, issue 2678) serves it to the
// console's posture card (E5.3, #2405); start-up logs it. Nothing else
// computes a signal posture.
//
// It joins these sources:
//
//   - store: the store switch main.securitySignals.enabled (#3317). While it
//     is off only floor types are recorded, so it is an entry of its own and
//     never reads as healthy;
//   - inspection: securitysignal.InspectionPosture over the guardrail rows
//     (inspection_disabled, no_prompt_attack_detector_medium; E1.12, #2353);
//   - modalities: the request kinds the gateway does not inspect (E1.13,
//     #2354), one info entry (uninspected_modalities);
//   - rules: rules.Evaluator.Posture (client_keyed_rules_off: no trusted
//     proxy CIDRs; E2.8, #3279);
//   - keys: keys.Set.KeyPosture, every key that is not present
//     (key_missing, key_invalid; E0.14, #3278), so a missing key never reads
//     as healthy;
//   - reconcile window: securitysignal.ReconcileWindowPosture (E1.9b, #2649);
//   - export: auditexport.ReadPosture (sink_signals_off, sink_paused,
//     sink_failing, no_checkpoint_receiver; E0.8b, E4.16, E4.15);
//   - recipients: no_dedicated_security_recipient while only super_admin and
//     admin hold security.signals.view (decision 8 rule 8).
//
// A source that cannot be read gives no entry; Read reports it in
// Result.Unavailable, so the route answers 200 and the reader logs it.
//
// It lives in its own package because it imports rules, keys and
// auditexport, which import securitysignal; only the composition root and
// the route import it.
package posture

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auditexport"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/keys"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

// The sources of an entry.
const (
	SourceStore           = "store"
	SourceInspection      = "inspection"
	SourceModalities      = "modalities"
	SourceRules           = "rules"
	SourceKeys            = "keys"
	SourceReconcileWindow = "reconcile_window"
	SourceExport          = "export"
	SourceRecipients      = "recipients"
)

// Severity is how much an entry matters: the words of ADR-0059 R2.14, so
// the card shows both lists alike.
type Severity string

// The severities.
const (
	SeverityFail Severity = "fail"
	SeverityWarn Severity = "warn"
	SeverityInfo Severity = "info"
)

// ReasonStoreDisabled is the reason of the store entry: the store switch is
// off. It is the ingest refusal reason of the same name.
const ReasonStoreDisabled = securitysignal.ReasonStoreDisabled

// The reasons this package defines.
const (
	ReasonKeyMissing                   = "key_missing"
	ReasonKeyInvalid                   = "key_invalid"
	ReasonUninspectedModalities        = "uninspected_modalities"
	ReasonNoDedicatedSecurityRecipient = "no_dedicated_security_recipient"
)

// storeDisabledMessage is the store entry's sentence.
const storeDisabledMessage = "the security signal store is switched off (main.securitySignals.enabled: false): only floor-type signals are recorded; " +
	"rules, notifications, console counts and sink export see nothing of the other types, so their counts read zero"

// MessageKeyPrefix is the prefix of every entry's text key.
const MessageKeyPrefix = "admin.security_signals.posture."

// Entry is one posture entry.
type Entry struct {
	Source string
	Reason string
	// Severity is fail, warn or info.
	Severity Severity
	// Message is the English sentence (logs, and the card's fallback).
	Message string
	// Rules are the rule ids a rules entry is about.
	Rules []string
	// Key is the key kind (and sink) a keys entry is about.
	Key string
	// Sink is the sink an export entry is about.
	Sink string
	// Labels are the entry's details as "name:value" (sink:siem,
	// error_class:transient, rule:authn_burst, modality:audio).
	Labels []string
}

// ID is the entry's stable id: the reason, and the key or sink it is about,
// so two entries of one reason differ.
func (e Entry) ID() string {
	switch {
	case e.Key != "":
		return e.Reason + ":" + e.Key
	case e.Sink != "":
		return e.Reason + ":" + e.Sink
	}
	return e.Reason
}

// MessageKey is the entry's text key.
func (e Entry) MessageKey() string { return MessageKeyPrefix + e.Reason }

// Database is what the posture reads through: a pool.
type Database interface {
	securitysignal.RowsQuerier
	securitysignal.RowQuerier
}

// Modality is one kind of request the gateway does not inspect.
type Modality struct {
	Name   string
	Reason string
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
	// Export is the export configuration of the sink entries; nil reads no
	// sink entry. Read only with a DB.
	Export *auditexport.PostureConfig
	// Recipients reads the recipient entry; read only with a DB.
	Recipients bool
	// Modalities are the request kinds the gateway does not inspect
	// (UninspectedModalities).
	Modalities []Modality
}

// Result is a posture read.
type Result struct {
	Entries []Entry
	// Unavailable are the sources that could not be read, with the error.
	// They give no entry; the posture is incomplete, never healthy.
	Unavailable map[string]error
}

// Read answers the posture entries, in the order store, inspection,
// modalities, rules, keys, reconcile window, export, recipients. It never
// fails as a whole: a source that errors is in Result.Unavailable.
func Read(ctx context.Context, s Sources) Result {
	res := Result{Unavailable: map[string]error{}}
	add := func(e ...Entry) { res.Entries = append(res.Entries, e...) }
	if s.StoreDisabled {
		add(Entry{Source: SourceStore, Reason: ReasonStoreDisabled, Severity: SeverityFail, Message: storeDisabledMessage})
	}
	if s.DB != nil {
		if inspection, err := securitysignal.InspectionPosture(ctx, s.DB); err != nil {
			res.Unavailable[SourceInspection] = err
		} else {
			for _, e := range inspection {
				severity := SeverityWarn
				if e.Reason == securitysignal.PostureInspectionDisabled {
					severity = SeverityFail
				}
				add(Entry{Source: SourceInspection, Reason: e.Reason, Severity: severity, Message: e.Message})
			}
		}
	}
	if len(s.Modalities) > 0 {
		add(modalityEntry(s.Modalities))
	}
	if s.Rules != nil {
		for _, e := range s.Rules.Posture() {
			labels := make([]string, 0, len(e.Rules))
			for _, id := range e.Rules {
				labels = append(labels, "rule:"+id)
			}
			add(Entry{Source: SourceRules, Reason: e.Reason, Severity: SeverityWarn, Message: e.Message, Rules: e.Rules, Labels: labels})
		}
	}
	if s.Keys != nil {
		add(keyEntries(s.Keys.KeyPosture())...)
	}
	if s.DB != nil {
		if window, err := securitysignal.ReconcileWindowPosture(ctx, s.DB, s.ReconcileWindow); err != nil {
			res.Unavailable[SourceReconcileWindow] = err
		} else {
			for _, e := range window {
				add(Entry{Source: SourceReconcileWindow, Reason: e.Reason, Severity: SeverityWarn, Message: e.Message,
					Labels: []string{"window:" + e.Window.String()}})
			}
		}
	}
	if s.DB != nil && s.Export != nil {
		export := *s.Export
		// No key source says nothing about the key: only a key posture
		// that reports it missing raises signing_key_missing.
		export.NoSigningKey = s.Keys != nil && !signingKeyPresent(s.Keys)
		if sinks, err := auditexport.ReadPosture(ctx, s.DB, export); err != nil {
			res.Unavailable[SourceExport] = err
		} else {
			add(exportEntries(sinks)...)
		}
	}
	if s.DB != nil && s.Recipients {
		if dedicated, err := hasDedicatedSecurityRecipient(ctx, s.DB); err != nil {
			res.Unavailable[SourceRecipients] = err
		} else if !dedicated {
			add(Entry{Source: SourceRecipients, Reason: ReasonNoDedicatedSecurityRecipient, Severity: SeverityWarn,
				Message: "only the super_admin and admin roles hold security.signals.view: no one has security review as a separate duty; " +
					"assign the Security auditor role (or a custom role with security.signals.view) to a person"})
		}
	}
	return res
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
		labels := []string{"key:" + string(k.Kind)}
		if k.Sink != "" {
			labels = append(labels, "sink:"+k.Sink)
		}
		out = append(out, Entry{Source: SourceKeys, Reason: reason, Severity: SeverityFail, Message: msg, Key: name, Labels: labels})
	}
	return out
}

// modalityEntry is the one info entry of the uninspected modalities.
func modalityEntry(ms []Modality) Entry {
	labels := make([]string, 0, len(ms))
	names := make([]string, 0, len(ms))
	for _, m := range ms {
		labels = append(labels, "modality:"+m.Name)
		names = append(names, m.Name)
	}
	return Entry{Source: SourceModalities, Reason: ReasonUninspectedModalities, Severity: SeverityInfo, Labels: labels,
		Message: "the gateway does not inspect " + strings.Join(names, ", ") + ": no content signal is raised for them"}
}

// exportEntries maps the export posture.
func exportEntries(sinks []auditexport.PostureSink) []Entry {
	out := make([]Entry, 0, len(sinks))
	for _, s := range sinks {
		e := Entry{Source: SourceExport, Reason: s.Reason, Sink: s.Sink}
		if s.Sink != "" {
			e.Labels = append(e.Labels, "sink:"+s.Sink)
		}
		switch s.Reason {
		case auditexport.PostureSinkSignalsOff:
			e.Severity = SeverityInfo
			e.Labels = append(e.Labels, "switch:"+s.Detail)
			e.Message = fmt.Sprintf("export sink %s receives no security signals (%s)", s.Sink, s.Detail)
		case auditexport.PostureSinkPaused:
			e.Severity = SeverityFail
			e.Labels = append(e.Labels, "reason:"+s.Detail)
			e.Message = fmt.Sprintf("export sink %s is paused: the receiver refuses the credential; its events wait until the credential is rotated", s.Sink)
		case auditexport.PostureSinkFailing:
			e.Severity = SeverityWarn
			e.Labels = append(e.Labels, "error_class:"+s.Detail)
			e.Message = fmt.Sprintf("export sink %s is failing (%s): its events wait", s.Sink, s.Detail)
		case auditexport.PostureNoCheckpointReceive:
			e.Severity = SeverityWarn
			if s.Detail != "" {
				e.Labels = append(e.Labels, "cause:"+s.Detail)
			}
			e.Message = noCheckpointReceiverMessage(s.Detail)
		}
		if s.Since != nil {
			e.Labels = append(e.Labels, "since:"+s.Since.UTC().Format(time.RFC3339))
		}
		out = append(out, e)
	}
	return out
}

// noCheckpointReceiverMessage is the no_checkpoint_receiver sentence for
// its cause.
func noCheckpointReceiverMessage(cause string) string {
	const tail = ": tamper evidence against a database writer needs an external receiver of the signed chain checkpoints"
	switch cause {
	case auditexport.CheckpointReceiverNoSigningKey:
		return "no export sink receives signed chain checkpoints because the checkpoint signing key is missing" + tail
	case auditexport.CheckpointReceiverSinksUnhealthy:
		return "every enabled export sink is paused or failing, so none receives the signed chain checkpoints now" + tail
	}
	return "no enabled export sink receives the signed chain checkpoints" + tail
}

// signingKeyPresent reports the checkpoint signing key present in the key
// posture src (not nil).
func signingKeyPresent(src interface{ KeyPosture() []keys.Entry }) bool {
	for _, k := range src.KeyPosture() {
		if k.Kind == keys.KindSigning {
			return k.State == keys.StatePresent
		}
	}
	return false
}

// dedicatedRecipientSQL reports whether a role other than super_admin and
// admin gives security.signals.view, in the administration mode, to a user
// who is not suspended: the holders that the default notification route
// reaches (notify permissionHoldersSQL).
const dedicatedRecipientSQL = `
SELECT EXISTS (
  SELECT 1
    FROM public.auth_core__user AS u
    JOIN public.auth_core__user_role AS ur ON ur.user_id = u.id
    JOIN public.auth_core__role AS r ON r.id = ur.role_id AND r.mode = 'administration'
    JOIN public.auth_core__role_permission AS rp ON rp.role_id = r.id AND rp.permission = 'security.signals.view'
   WHERE NOT u.suspended
     AND r.name NOT IN ('super_admin', 'admin')
     AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_role_seeds AS seed
                      WHERE seed.role_id = r.id AND seed.marker = 'unassignable'))`

func hasDedicatedSecurityRecipient(ctx context.Context, db securitysignal.RowQuerier) (bool, error) {
	var ok bool
	if err := db.QueryRow(ctx, dedicatedRecipientSQL).Scan(&ok); err != nil {
		return false, fmt.Errorf("read the holders of security.signals.view: %w", err)
	}
	return ok, nil
}
