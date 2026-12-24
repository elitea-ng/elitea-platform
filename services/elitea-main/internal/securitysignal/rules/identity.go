package rules

// The identity and access rules of ADR-0058 decision 5 (story E2.8, issue
// #2367): derived.authn_burst, derived.authn_spray and derived.authz_probe.
// They count the access signals of E2.1-E2.3 on the counters of E1.14a
// (#2355) and the pre-authentication aggregation of E1.12: an aggregation
// entry counts as every signal it stands for, so no second counter exists.
//
// derived.authn_burst has two halves:
//
//   - account: 10 access.authn_failed naming one account as their target
//     (a failed sign-in names the person as the target, never the actor)
//     in 5 minutes;
//   - throttled: access.authn_throttled for one client key in 3
//     consecutive minutes, counted as 3 distinct minutes inside a sliding
//     3-minute window, at both levels of the key (the key itself and its
//     /24 or /48), so a caller rotating addresses inside one allocation is
//     one group. This half is keyed by client and is off while the
//     deployment has no trusted proxy CIDRs (Evaluator.SetClientKeysTrusted).
//
// derived.authn_spray counts the distinct accounts of access.authn_failed
// across the deployment in 10 minutes, and fires above a multiple of the
// deployment's own 7-day baseline, never below 20 (Baseline).
//
// derived.authz_probe counts per principal in 10 minutes, in three halves
// that fire together at most once per window: 3 distinct foreign entities
// of access.cross_tenant (the entity label, or the foreign project when the
// refusal names no entity), 20 distinct routes of access.authz_denied, or 3
// access.escalation_refused.
//
// Every half's threshold and window are code defaults; the rule-level
// tuning (Overrides) changes the first half of each rule (the account half
// of the burst, the floor and multiple of the spray, the cross-tenant half
// of the probe). Per-half tuning is #2415.

import (
	"strconv"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The code defaults of the identity rules. The source of every value is
// ADR-0058 decision 5 (§5, "Identity and access rules"), except where it
// leaves a value open: AuthnSprayMultiple is a coordinator default the owner
// may revisit (the ADR names "a multiple" without a value), and the
// throttled half's "3 consecutive minutes" is read as 3 distinct minutes
// inside a sliding 3-minute window. Operators find every default and knob on
// the docs page admin/enterprise-controls/audit-evidence-and-retention.
const (
	AuthnBurstThreshold          = 10
	AuthnBurstWindow             = 5 * time.Minute
	AuthnBurstThrottledMinutes   = 3
	AuthnBurstThrottledWindow    = 3 * time.Minute
	AuthnSprayFloor              = 20
	AuthnSprayWindow             = 10 * time.Minute
	AuthnSprayMultiple           = 3.0
	AuthnSprayBaselinePeriod     = 7 * 24 * time.Hour
	AuthzProbeWindow             = 10 * time.Minute
	AuthzProbeForeignEntities    = 3
	AuthzProbeDeniedRoutes       = 20
	AuthzProbeEscalationsRefused = 3
)

// The halves of the identity rules, as the label "half:<name>" of the
// derived signal names them.
const (
	HalfAccount     = "account"
	HalfThrottled   = "throttled"
	HalfCrossTenant = "cross_tenant"
	HalfDenied      = "authz_denied"
	HalfEscalation  = "escalation_refused"
)

// AuthnBurst is the rule as registered on Default.
func AuthnBurst() Rule {
	return Rule{
		ID:            securitysignal.TypeAuthnBurst,
		GroupBy:       GroupByAccountOrClient,
		Title:         "Repeated failed sign-ins for one account, or a client throttled minute after minute",
		Types:         []string{securitysignal.TypeAuthnFailed, securitysignal.TypeAuthnThrottled},
		Groups:        authnBurstGroups,
		Member:        MemberSignal,
		Threshold:     AuthnBurstThreshold,
		Window:        AuthnBurstWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
		ClientKeyed:   true,
	}
}

func authnBurstGroups(e securitysignal.Entry) []Group {
	switch e.Signal.Type {
	case securitysignal.TypeAuthnFailed:
		if t := e.Target; t == nil || !person(t.Type) {
			return nil
		}
		account, ok := ByTarget(e)
		if !ok {
			return nil
		}
		return []Group{{Key: account, Half: HalfAccount, Signals: true}}
	case securitysignal.TypeAuthnThrottled:
		minute := "minute:" + strconv.FormatInt(e.Time.UTC().Truncate(time.Minute).Unix(), 10)
		half := func(k GroupKey) Group {
			return Group{Key: k, Half: HalfThrottled, Member: minute, ClientKeyed: true,
				Threshold: AuthnBurstThrottledMinutes, Window: AuthnBurstThrottledWindow}
		}
		// Both levels fire on the prefix: one incident is one derived
		// signal per window, whichever level reached 3 minutes first (the
		// label group: says which).
		prefix, hasPrefix := ByClientPrefix(e)
		var out []Group
		if k, ok := ByClientKey(e); ok && !ClientKeyIsPrefix(e) {
			g := half(k)
			if hasPrefix {
				g.Fire = prefix
			}
			out = append(out, g)
		}
		if hasPrefix {
			out = append(out, half(prefix))
		}
		return out
	}
	return nil
}

// AuthnSpray is the rule as registered on Default.
func AuthnSpray() Rule {
	return Rule{
		ID:            securitysignal.TypeAuthnSpray,
		GroupBy:       GroupByDeployment,
		Title:         "Failed sign-ins for unusually many distinct accounts",
		Types:         []string{securitysignal.TypeAuthnFailed},
		Groups:        authnSprayGroups,
		Member:        MemberTarget,
		Threshold:     AuthnSprayFloor,
		Window:        AuthnSprayWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
		Baseline:      &Baseline{Multiple: AuthnSprayMultiple, Period: AuthnSprayBaselinePeriod},
	}
}

func authnSprayGroups(e securitysignal.Entry) []Group {
	if t := e.Target; t == nil || !person(t.Type) {
		return nil
	}
	return []Group{{Key: Deployment()}}
}

// AuthzProbe is the rule as registered on Default.
func AuthzProbe() Rule {
	return Rule{
		ID:      securitysignal.TypeAuthzProbe,
		GroupBy: GroupByPrincipal,
		Title:   "One principal probing other projects, routes or roles",
		Types: []string{securitysignal.TypeCrossTenant, securitysignal.TypeAuthzDenied,
			securitysignal.TypeEscalationRefused},
		Groups:        authzProbeGroups,
		Member:        MemberSignal,
		Threshold:     AuthzProbeForeignEntities,
		Window:        AuthzProbeWindow,
		MinConfidence: securitysignal.ConfidenceMedium,
	}
}

func authzProbeGroups(e securitysignal.Entry) []Group {
	principal, ok := BySubject(e)
	if !ok {
		return nil
	}
	switch e.Signal.Type {
	case securitysignal.TypeCrossTenant:
		member := foreignEntity(e)
		if member == "" {
			return nil
		}
		return []Group{{Key: principal, Half: HalfCrossTenant, Member: member}}
	case securitysignal.TypeAuthzDenied:
		if e.Signal.API == "" {
			return nil
		}
		return []Group{{Key: principal, Half: HalfDenied, Member: "route:" + e.Signal.API,
			Threshold: AuthzProbeDeniedRoutes, Window: AuthzProbeWindow}}
	case securitysignal.TypeEscalationRefused:
		return []Group{{Key: principal, Half: HalfEscalation, Signals: true,
			Threshold: AuthzProbeEscalationsRefused, Window: AuthzProbeWindow}}
	}
	return nil
}

// foreignEntity is what a cross-tenant refusal reached: its entity label
// (kind and uuid), or the foreign project it named.
func foreignEntity(e securitysignal.Entry) string {
	for _, l := range e.Signal.Labels {
		if rest, ok := strings.CutPrefix(l, securitysignal.LabelEntity); ok && rest != "" {
			return "entity:" + rest
		}
	}
	if e.ProjectID > 0 {
		return "project:" + strconv.FormatInt(e.ProjectID.Int64(), 10)
	}
	return ""
}

func init() {
	for _, r := range []Rule{AuthnBurst(), AuthnSpray(), AuthzProbe()} {
		if err := Register(r); err != nil {
			panic(err)
		}
	}
}
