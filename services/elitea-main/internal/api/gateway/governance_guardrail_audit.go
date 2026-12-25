package gateway

// governance_guardrail_audit.go — the audit of a guardrail row change and
// the detection-weakening changes it makes (ADR-0058 decision 8, issue 2636).
//
// Every Create, Update and Delete of a guardrail row writes one
// ai.elitea.security.v1.config.changed event in the write's transaction: the
// row id, the kinds before and after, the name when it is a reason code, and
// the names of the fields that changed. It never holds a pattern, a term
// list, an adapter URL or a secret reference: only field names.
//
// The event is marked (securityaudit.MarkControlDisabled) with each change
// that makes the platform detect less, compared on the stored row before and
// after the write, both read in the transaction:
//
//   - guardrail_row_disabled: the row inspected before (an enabled guardrail)
//     and does not after: it was disabled, deleted, or changed into another
//     kind of governance entry;
//   - fail_mode_open: the effective fail mode went from closed to open,
//     whether the row is enabled or not (a disabled row opened now would
//     fail open when it is enabled again, and enabling raises nothing). The
//     effective mode is the gateway's own rule
//     (guardrailoutcome.EffectiveFailMode), so a row with no fail_mode opens
//     when its last block or mask detector becomes flag or warn.
//
// The two are independent, so one update that disables a row and opens it
// is marked with both. A create, an update that changes neither, and the
// delete of a disabled row are marked with nothing. The signal
// platform.control_disabled is raised from the mark by the audit-derived
// producer (securitysignal.InstallAuditSignals) in the same transaction.

import (
	"context"
	"encoding/json"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"net/http"
	"sort"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/guardrailoutcome"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The actions of the config.changed event of a guardrail row.
const (
	ActionGuardrailCreated = "config.guardrail.created"
	ActionGuardrailUpdated = "config.guardrail.updated"
	ActionGuardrailDeleted = "config.guardrail.deleted"
)

// guardrailAuditResource is the resource type of the event.
const guardrailAuditResource = "guardrail"

// maxGuardrailFieldReasons bounds the field names of one event, inside the
// 32 reasons an event may carry with the at most eight other reasons.
const maxGuardrailFieldReasons = 20

// guardrailInspection is what a governance row contributes to inspection.
type guardrailInspection struct {
	// guardrail: the row exists and is a guardrail.
	guardrail bool
	enabled   bool
	failMode  string
}

func inspectionOf(row *GovernanceRow) guardrailInspection {
	if row == nil || row.Type != guardrailType {
		return guardrailInspection{}
	}
	return guardrailInspection{guardrail: true, enabled: row.Enabled, failMode: guardrailEffectiveFailMode(row.Data)}
}

// guardrailEffectiveFailMode is the fail mode the gateway compiles the row's
// data to: the fail_mode it names, else the default of its detectors'
// actions. governance_guardrail_test.go holds it equal to the gateway on
// every valid case of the shared case file.
func guardrailEffectiveFailMode(data map[string]any) string {
	g, _ := data["guardrail"].(map[string]any)
	named, _ := g["fail_mode"].(string)
	detectors, _ := g["detectors"].([]any)
	actions := make([]string, 0, len(detectors))
	for _, raw := range detectors {
		d, _ := raw.(map[string]any)
		action, _ := d["action"].(string)
		actions = append(actions, action)
	}
	return guardrailoutcome.EffectiveFailMode(named, actions...)
}

// controlDisabledChanges answers the detection-weakening changes from before
// to after (nil for a missing row).
func controlDisabledChanges(before, after *GovernanceRow) []string {
	b, a := inspectionOf(before), inspectionOf(after)
	var changes []string
	inspected, inspects := b.guardrail && b.enabled, a.guardrail && a.enabled
	if inspected && !inspects {
		changes = append(changes, securitysignal.ChangeGuardrailRowDisabled)
	}
	if b.guardrail && a.guardrail && b.failMode == guardrailoutcome.FailClosed && a.failMode == guardrailoutcome.FailOpen {
		changes = append(changes, securitysignal.ChangeFailModeOpen)
	}
	return changes
}

// changedGuardrailFields answers the names of the fields that differ between
// the stored row and the written one: type, section, name, enabled, and each
// key of data and of data.guardrail by its path. Values are never named.
func changedGuardrailFields(before, after *GovernanceRow) []string {
	var fields []string
	if before.Type != after.Type {
		fields = append(fields, "type")
	}
	if before.Section != after.Section {
		fields = append(fields, "section")
	}
	if before.Name != after.Name {
		fields = append(fields, "name")
	}
	if before.Enabled != after.Enabled {
		fields = append(fields, "enabled")
	}
	fields = append(fields, changedKeys("data.", before.Data, after.Data, "guardrail")...)
	bg, bok := before.Data["guardrail"].(map[string]any)
	ag, aok := after.Data["guardrail"].(map[string]any)
	switch {
	case bok && aok:
		fields = append(fields, changedKeys("data.guardrail.", bg, ag, "")...)
	case !jsonEqual(before.Data["guardrail"], after.Data["guardrail"]):
		// One side is no object (a row of another kind): the whole key.
		fields = append(fields, "data.guardrail")
	}
	return fields
}

// changedKeys answers prefix+key for each key whose value differs, sorted,
// leaving out skip.
func changedKeys(prefix string, before, after map[string]any, skip string) []string {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		if k == skip {
			continue
		}
		bv, bok := before[k]
		av, aok := after[k]
		if bok != aok || !jsonEqual(bv, av) {
			out = append(out, prefix+k)
		}
	}
	sort.Strings(out)
	return out
}

// jsonEqual compares two decoded JSON values the way they are stored (the
// stored row comes back from JSONB, the written one too, so the encodings
// agree).
func jsonEqual(a, b any) bool {
	ab, aerr := json.Marshal(a)
	bb, berr := json.Marshal(b)
	return aerr == nil && berr == nil && string(ab) == string(bb)
}

// guardrailAuditEvent builds the config.changed event of a change from
// before to after (nil for no row), and false when neither side is a
// guardrail row or an update changed nothing.
func guardrailAuditEvent(before, after *GovernanceRow, principal string) (securityaudit.SecurityEvent, bool) {
	b, a := inspectionOf(before), inspectionOf(after)
	if !b.guardrail && !a.guardrail {
		return securityaudit.SecurityEvent{}, false
	}
	e := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Effect:       securityaudit.EffectAllow,
		PrincipalRef: principal,
		ResourceType: guardrailAuditResource,
	}
	var named *GovernanceRow
	switch {
	case before == nil:
		e.Action, named = ActionGuardrailCreated, after
	case after == nil:
		e.Action, named = ActionGuardrailDeleted, before
	default:
		e.Action, named = ActionGuardrailUpdated, after
		fields := changedGuardrailFields(before, after)
		if len(fields) == 0 {
			// A write that repeats the stored row changed nothing.
			return securityaudit.SecurityEvent{}, false
		}
		kept := 0
		for _, field := range fields {
			if reason := "field:" + field; securityaudit.IsReasonCode(reason) && kept < maxGuardrailFieldReasons {
				e.Reasons = append(e.Reasons, reason)
				kept++
			}
		}
		if before.Type != after.Type {
			e.Reasons = append(e.Reasons, reasonIfCode("from_type:"+before.Type)...)
		}
	}
	e.ResourceID = named.ID
	e.Reasons = append(e.Reasons, reasonIfCode("type:"+named.Type)...)
	e.Reasons = append(e.Reasons, reasonIfCode("name:"+named.Name)...)
	if a.guardrail {
		e.Reasons = append(e.Reasons, "enabled:"+strconv.FormatBool(a.enabled), "fail_mode:"+a.failMode)
	}
	securityaudit.MarkControlDisabled(&e, controlDisabledChanges(before, after)...)
	return e, true
}

func reasonIfCode(reason string) []string {
	if securityaudit.IsReasonCode(reason) {
		return []string{reason}
	}
	return nil
}

// auditGuardrailChange appends the config.changed event of a guardrail row
// change in tx, after the write. An error rolls the change back.
func (h *GovernanceHandler) auditGuardrailChange(ctx context.Context, tx pgx.Tx, r *http.Request, before, after *GovernanceRow) error {
	e, ok := guardrailAuditEvent(before, after, governancePrincipal(r))
	if !ok {
		return nil
	}
	return h.audit.Append(ctx, tx, e)
}

// governancePrincipal names the caller: "user:<GUID>" for a person (the
// signal then names them as its actor), else "token:<GUID>" for a token with
// no resolved owner, else "unknown". The event always says who, or that it
// could not be told.
func governancePrincipal(r *http.Request) string {
	user, ok := auth.UserFromContext(r.Context())
	if !ok {
		return principalUnknown
	}
	if id, ok := user.OwningUserID(); ok {
		return userref.Ref(id)
	}
	if id, ok := objectids.Param[objectids.TokenID](user.TokenID); ok {
		return "token:" + id.String()
	}
	return principalUnknown
}

// principalUnknown is the principal of a caller with no user or token id.
const principalUnknown = "unknown"
