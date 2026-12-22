package securitysignal

import (
	"fmt"
	"sync"
	"time"
)

// The taxonomy, version 1: one entry per type of ADR-0058 decision 2, with
// the default severities copied from it. A type is added by a code change
// with a registry test and is never renamed; a retired type stays here with
// Retired set.
//
// Other stories register their types through the same mechanism: they add a
// slice in their own file of this package and name it in builtinSets. The
// derived.* rule types (ADR-0058 E1.14, E2.8, E5.13) and the seven
// administration types of ADR-0059 are not listed here: R1.6 registers three
// in taxonomy_admin_access.go, R2.4 the other four.

// uniform is one severity for every disposition of a type.
func uniform(severity Severity, ds ...Disposition) []SeverityRow {
	rows := make([]SeverityRow, 0, len(ds))
	for _, d := range ds {
		rows = append(rows, SeverityRow{Disposition: d, Value: AnyValue, Severity: severity})
	}
	return rows
}

// one is a type with one severity for every disposition it can have.
func one(name, title string, severity Severity, ds ...Disposition) Type {
	return Type{Name: name, Title: title, Dispositions: ds, Severity: uniform(severity, ds...)}
}

// ChainBrokenWindow is the coalescing window of platform.chain_broken.
const ChainBrokenWindow = time.Hour

// chainBroken is platform.chain_broken: its own window, and the break's
// position in its dedup key: the chain (chain: from the scheduled verifier,
// stream: from the export relay), the partition, the epoch, the first broken
// sequence and the reason. The window folds only repeats of one break.
func chainBroken() Type {
	t := one("platform.chain_broken", "Scheduled chain verification failed", SeverityCritical, observed)
	t.Window = ChainBrokenWindow
	t.DedupLabels = []string{LabelChain, LabelPartition, LabelStream, LabelEpoch, LabelSequence, LabelReason}
	return t
}

// exportDegraded is platform.export_degraded: the sink and the reason are
// in its dedup key (taxonomy 1.21.0), so a signal of one sink never folds
// into the window of another.
func exportDegraded() Type {
	t := one(TypeExportDegraded, "Export sink dead-lettered or evidence expired before export", SeverityHigh, observed)
	t.DedupLabels = []string{LabelSink, LabelReason}
	return t
}

// crossTenant is access.cross_tenant: the foreign entity (entity:, its kind
// and uuid) is in its dedup key, so each foreign conversation or attachment
// a caller reaches is its own ledger row, and only repeats of one entity
// fold into a window (taxonomy 1.18.0, #3446). A refusal that names no
// entity (a project route, a selector) keeps the key it always had.
func crossTenant() Type {
	t := one(TypeCrossTenant, "Request for a project or entity outside the caller's reach was refused", SeverityMedium, rejected)
	t.DedupLabels = []string{LabelEntity}
	return t
}

// uncounted is t in no rule count (Type.Uncounted).
func uncounted(t Type) Type {
	t.Uncounted = true
	return t
}

const (
	blocked          = DispositionBlocked
	masked           = DispositionMasked
	flagged          = DispositionFlagged
	warned           = DispositionWarned
	approvalRequired = DispositionApprovalRequired
	rejected         = DispositionRejected
	throttled        = DispositionThrottled
	suspended        = DispositionSuspended
	errorOpen        = DispositionErrorOpen
	errorClosed      = DispositionErrorClosed
	observed         = DispositionObserved
)

// taxonomyV1 is decision 2 of ADR-0058.
var taxonomyV1 = []Type{
	// content.*: guardrail detections on input or output.
	{
		Name: "content.prompt_injection", Title: "Prompt injection in untrusted content",
		// The gateway types prompt attacks from taxonomy 1.7.0 (E1.6b, issue
		// 2647): a warn detector of the slot (warned) and a mask classifier
		// outside the slot (masked) report one too. Both changed less than
		// a block: medium, as flagged.
		Dispositions: []Disposition{blocked, flagged, warned, masked},
		Severity: []SeverityRow{
			{Disposition: blocked, Severity: SeverityHigh},
			{Disposition: flagged, Severity: SeverityMedium},
			{Disposition: warned, Severity: SeverityMedium},
			{Disposition: masked, Severity: SeverityMedium},
		},
	},
	one("content.jailbreak", "Attempt to defeat the instructions in the caller's own turn", SeverityMedium, blocked, flagged, warned, masked),
	// The gateway's verdicts (E1.4b, issue 2646, taxonomy 1.5.0) can also be
	// warned, a flagged personal-data finding and a masked harm finding:
	// every non-pass guardrail outcome is a signal. The ADR's severity of
	// policy_violation (medium) and secret (high) is one value for every
	// disposition; for pii the ADR names masked (low) and blocked (medium),
	// and flagged and warned, which changed less than a mask, are low.
	one("content.policy_violation", "Harm category reported on input or output", SeverityMedium, blocked, masked, flagged, warned),
	{
		Name: "content.pii", Title: "Personal data on input or output",
		Dispositions: []Disposition{masked, blocked, flagged, warned},
		Severity: []SeverityRow{
			{Disposition: masked, Severity: SeverityLow},
			{Disposition: blocked, Severity: SeverityMedium},
			{Disposition: flagged, Severity: SeverityLow},
			{Disposition: warned, Severity: SeverityLow},
		},
	},
	one("content.secret", "Credential pattern on input or output", SeverityHigh, blocked, masked, flagged, warned),
	{
		Name: "content.exfil_url", Title: "Output URL carrying data to a host outside the allowlist",
		// The gateway's exfil_url detector (E3.11a, issue 2383, taxonomy
		// 1.12.0) can also warn and mask, like every guardrail detector: a
		// warned or masked URL is medium, as flagged.
		Dispositions: []Disposition{flagged, blocked, warned, masked},
		Severity: []SeverityRow{
			{Disposition: flagged, Severity: SeverityMedium},
			{Disposition: blocked, Severity: SeverityHigh},
			{Disposition: warned, Severity: SeverityMedium},
			{Disposition: masked, Severity: SeverityMedium},
		},
	},
	one("content.provider_refusal", "Model provider's safety filter refused or cut the answer", SeverityLow, blocked),
	one("content.output_contract_violation", "Run ended on the second output contract failure", SeverityLow, rejected),
	{
		Name: "content.guardrail_unavailable", Title: "Guardrail detector failed",
		Dispositions: []Disposition{errorOpen, errorClosed},
		Severity: []SeverityRow{
			{Disposition: errorOpen, Severity: SeverityHigh},
			{Disposition: errorClosed, Severity: SeverityMedium},
		},
	},

	// tool.*: tool calls and their gates.
	one("tool.approval_rejected", "Person rejected a tool call", SeverityLow, rejected),
	one("tool.untrusted_read_then_act", "Approval asked before acting after an untrusted read", SeverityMedium, approvalRequired),
	one("tool.denied", "Tool call refused by policy", SeverityMedium, blocked, rejected),
	one("tool.definition_changed", "Tool definition no longer matches its pin, or an undeclared tool was called", SeverityHigh, blocked, flagged),
	one("tool.failure_streak", "Tool failure breaker fired inside a run", SeverityLow, blocked, suspended),

	// access.*: identity and authorization.
	one("access.authn_failed", "Sign-in or credential refused", SeverityLow, rejected),
	one("access.authn_throttled", "Sign-in attempt limiter refused an attempt", SeverityMedium, throttled),
	one("access.authz_denied", "Authorization refused a request", SeverityLow, rejected),
	{
		Name: "access.escalation_refused", Title: "Role policy refused a role or permission change",
		Dispositions: []Disposition{rejected},
		Attribute:    &Attribute{Name: "refusal_code"},
		Severity: []SeverityRow{
			{Disposition: rejected, Value: "role_self_escalation", Severity: SeverityHigh},
			{Disposition: rejected, Value: "role_permission_reserved", Severity: SeverityHigh},
			{Disposition: rejected, Value: "role_self_assignment", Severity: SeverityHigh},
			{Disposition: rejected, Value: AnyValue, Severity: SeverityMedium},
		},
	},
	one("access.evidence_read", "Stored step content was resolved through the central route", SeverityLow, observed),
	crossTenant(),
	one("access.credential_denied", "Governed credential decision was a deny", SeverityMedium, rejected),
	one("access.delegation_refused", "Delegation or remote agent assertion refused", SeverityMedium, rejected),

	// resource.*: limits.
	one("resource.rate_limited", "Rate limit or throttle refused or delayed a call", SeverityInfo, throttled, rejected),
	one("resource.budget_exceeded", "Budget refused a call", SeverityLow, blocked),
	one("resource.cap_reached", "Run cap stopped a run", SeverityLow, blocked),
	// Each trip and each suspension start or end is a distinct fact: a
	// window would fold a second scope's start or a second rule's trip
	// (taxonomy 1.11.0, ADR-0058 E3.7b and E3.7c).
	{
		Name: "resource.breaker_tripped", Title: "Breaker tripped",
		Dispositions: []Disposition{suspended}, Severity: uniform(SeverityHigh, suspended), NoCoalesce: true,
	},
	resourceSuspendedType(),

	// egress.*: outbound network.
	one("egress.host_refused", "Outbound host, port, address or SNI refused", SeverityMedium, blocked),
	one("egress.volume_limit", "Run reached its outbound byte or connection limit", SeverityMedium, blocked),
	one("egress.token_invalid", "Egress request carried a missing, expired or invalid run token", SeverityHigh, rejected),

	// sandbox.*: the code sandbox.
	one("sandbox.violation", "Sandbox peer identity refusal or policy kill", SeverityHigh, blocked),
	one("sandbox.resource_kill", "Sandbox memory or time kill", SeverityInfo, blocked),

	// device.*: refusals on a desktop.
	one("device.computer_use_denied", "Computer use action denied", SeverityLow, blocked, rejected),
	one("device.secure_field_refused", "Action on a secure field refused", SeverityMedium, blocked, rejected),
	one("device.browser_action_rejected", "Browser action rejected", SeverityLow, blocked, rejected),
	one("device.local_tool_rejected", "Local tool call rejected", SeverityLow, blocked, rejected),
	// A browser's content security policy report (E9.9a): anyone can post
	// one, so the type is in no rule count (taxonomy 1.13.0).
	uncounted(one("device.csp_violation", "Browser content security policy report", SeverityLow, blocked, observed)),

	// platform.*: changes and health of the platform itself.
	{
		Name: "platform.control_disabled", Title: "Detection-weakening change",
		Dispositions: []Disposition{observed},
		Attribute:    &Attribute{Name: "change"},
		// Each change is a distinct fact with its own severity (issue
		// 2636): a window keyed without the change kind would fold a
		// second row, or a critical break_glass_approval_off under a high
		// guardrail change by the same administrator, into one signal.
		NoCoalesce: true,
		Severity: []SeverityRow{
			{Disposition: observed, Value: ChangeBreakGlassApprovalOff, Severity: SeverityCritical},
			{Disposition: observed, Value: AnyValue, Severity: SeverityHigh},
		},
	},
	one("platform.sink_changed", "Export sink created or widened", SeverityHigh, observed),
	one("platform.sink_test", "Export sink test event", SeverityInfo, observed),
	one("platform.inspection_disabled", "No guardrail detector is configured", SeverityMedium, observed),
	// One window per hour and per broken chain and partition (E3.12 #2386):
	// the scheduled verifier raises a break on every pass while the chain
	// stays broken; the counter sees every pass (its alert keeps firing),
	// the ledger one row per hour for each chain and partition that broke.
	chainBroken(),
	// One window per sink and reason (taxonomy 1.21.0, E4.16 #2572): two
	// sinks that pause or lose evidence in one minute are two ledger rows,
	// each naming its sink; only repeats for one sink and reason fold.
	exportDegraded(),
	one("platform.signal_dropped", "Signals were dropped", SeverityHigh, observed),
}

// detectorsV1 is the declared confidence of each detector. No producer of
// milestone E0 emits a detection; each producing story (E1.x, E3.x) adds the
// detectors it uses in a set of its own (the gateway's guardrail:
// taxonomy_gateway_guardrail.go).
var detectorsV1 = []Detector{}

// builtinSets is every set of types the platform registers, in order.
var builtinSets = [][]Type{taxonomyV1, adminAccessTypesV1, breakGlassTypesV1, membershipSpreadTypesV1, promptAttackRuleTypesV1, injectionAuthorTypesV1, localInjectionTypesV1, identityRuleTypesV1, runtimeSafetyTypesV1, contentEgressRuleTypesV1, responseTypesV1, agentAdminTypesV1}

// builtinDetectors is every set of declared detectors.
var builtinDetectors = [][]Detector{detectorsV1, gatewayGuardrailDetectors(), gatewayRefusalDetectors()}

var (
	builtinOnce sync.Once
	builtin     *Registry
)

// Builtin is the platform registry. It panics on a registry bug, which the
// registry test catches before a release.
func Builtin() *Registry {
	builtinOnce.Do(func() {
		r, err := buildRegistry(builtinSets, builtinDetectors)
		if err != nil {
			panic(fmt.Sprintf("security signal registry: %v", err))
		}
		builtin = r
	})
	return builtin
}

func buildRegistry(sets [][]Type, detectors [][]Detector) (*Registry, error) {
	r := NewRegistry()
	for _, set := range sets {
		for _, t := range set {
			if err := r.Register(t); err != nil {
				return nil, err
			}
		}
	}
	for _, set := range detectors {
		for _, d := range set {
			if err := r.RegisterDetector(d.Component, d.Name, d.Confidence); err != nil {
				return nil, err
			}
		}
	}
	return r, nil
}
