// Package ocsf maps a security signal envelope (elitea.audit.v1, source
// security_signal) to its OCSF 1.1.0 form (ADR-0058 decision 1, "OCSF";
// issue #2627). The OCSF sink format of E4.6 (#2393) reuses it.
//
// The class table is code (this file): every registered signal type has
// exactly one class, and table_test.go fails on a type with none. The
// version is securitysignal.OCSFVersion. A signal that cannot fill a
// required attribute of its class with a true value is exported as a
// Detection Finding (2004) with its own type in finding_info.types: the
// mapper never writes a placeholder.
package ocsf

import (
	"strings"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The OCSF classes of the table.
const (
	ClassDetectionFinding     = 2004
	ClassAuthentication       = 3002
	ClassAuthorizeSession     = 3003
	ClassEntityManagement     = 3004
	ClassUserAccessManagement = 3005
	ClassNetworkActivity      = 4001
	ClassAPIActivity          = 6003
)

// Class is one OCSF class of the table.
type Class struct {
	UID         int
	Name        string
	CategoryUID int
	// Required are the class's own required attributes: the required
	// attributes of the class in the vendored schema that every event has
	// (activity_id, category_uid, class_uid, metadata, severity_id, time,
	// type_uid) excluded. table_test.go keeps the two equal.
	Required []string
}

// Classes are the classes in use, by uid.
var Classes = map[int]Class{
	ClassDetectionFinding:     {UID: ClassDetectionFinding, Name: "Detection Finding", CategoryUID: 2, Required: []string{"finding_info"}},
	ClassAuthentication:       {UID: ClassAuthentication, Name: "Authentication", CategoryUID: 3, Required: []string{"user"}},
	ClassAuthorizeSession:     {UID: ClassAuthorizeSession, Name: "Authorize Session", CategoryUID: 3, Required: []string{"user"}},
	ClassEntityManagement:     {UID: ClassEntityManagement, Name: "Entity Management", CategoryUID: 3, Required: []string{"entity"}},
	ClassUserAccessManagement: {UID: ClassUserAccessManagement, Name: "User Access Management", CategoryUID: 3, Required: []string{"privileges", "user"}},
	ClassNetworkActivity:      {UID: ClassNetworkActivity, Name: "Network Activity", CategoryUID: 4, Required: []string{"dst_endpoint", "src_endpoint"}},
	ClassAPIActivity:          {UID: ClassAPIActivity, Name: "API Activity", CategoryUID: 6, Required: []string{"actor", "api", "src_endpoint"}},
}

// typeClasses are the types the table names one by one; categoryClasses
// cover a whole category. A type is looked up here first. access.* and
// resource.* have no category entry: every type of theirs is named, so a new
// one has no class until it is added here (table_test.go fails).
var typeClasses = map[string]int{
	// Detection Finding.
	"resource.breaker_tripped":                 ClassDetectionFinding,
	"resource.cap_reached":                     ClassDetectionFinding, // #3316: a stop Main decided, no inbound call
	"resource.suspended":                       ClassDetectionFinding,
	"resource.user_restricted":                 ClassDetectionFinding, // #2416: a response Main started, no inbound call
	"access.cross_tenant":                      ClassDetectionFinding,
	"access.escalation_refused":                ClassDetectionFinding,
	"access.evidence_read":                     ClassDetectionFinding,
	securitysignal.TypeBreakGlassActivated:     ClassDetectionFinding,
	securitysignal.TypeBreakGlassRefused:       ClassDetectionFinding,
	securitysignal.TypeBreakGlassReviewOverdue: ClassDetectionFinding,
	// Authentication.
	"access.authn_failed":               ClassAuthentication,
	"access.authn_throttled":            ClassAuthentication,
	securitysignal.TypeAdminLocalSignin: ClassAuthentication,
	// Authorize Session (ADR-0064): a person authorized an administration
	// MCP client, the scopes being the privileges the session was given.
	securitysignal.TypeAgentAdminClientAuthorized: ClassAuthorizeSession,
	// User Access Management and Entity Management.
	securitysignal.TypeAdminMembershipGranted: ClassUserAccessManagement,
	securitysignal.TypeAdminRoleChanged:       ClassEntityManagement,
	// API Activity of the administration MCP endpoint (ADR-0064): a refusal
	// or a declined confirmation fails, a critical apply succeeds.
	securitysignal.TypeAgentAdminRefused:              ClassAPIActivity,
	securitysignal.TypeAgentAdminConfirmationDeclined: ClassAPIActivity,
	securitysignal.TypeAgentAdminCriticalApplied:      ClassAPIActivity,
	// API Activity, with a failure status.
	"access.authz_denied":       ClassAPIActivity,
	"access.credential_denied":  ClassAPIActivity,
	"access.delegation_refused": ClassAPIActivity,
	"resource.rate_limited":     ClassAPIActivity,
	"resource.budget_exceeded":  ClassAPIActivity,
}

var categoryClasses = map[string]int{
	"content":  ClassDetectionFinding,
	"tool":     ClassDetectionFinding,
	"sandbox":  ClassDetectionFinding,
	"device":   ClassDetectionFinding,
	"derived":  ClassDetectionFinding,
	"platform": ClassDetectionFinding, // platform.llm_route_changed among them
	"egress":   ClassNetworkActivity,
}

// ClassFor is the class of a signal type, and false for a type the table
// does not cover.
func ClassFor(signalType string) (int, bool) {
	if class, ok := typeClasses[signalType]; ok {
		return class, true
	}
	category, _, _ := strings.Cut(signalType, ".")
	class, ok := categoryClasses[category]
	return class, ok
}

// Sources say where each of the class's own required attributes comes
// from in the envelope, by class and attribute, for the reference page and
// the tests. "" is an attribute the envelope cannot carry yet: every type of
// the class has it in Pending.
var Sources = map[int]map[string]string{
	ClassDetectionFinding: {"finding_info": "event_id (uid), the registry title of signal.type (title), signal.type (types)"},
	ClassAuthentication:   {"user": "actor of type user or principal (uid), else the target of type user (uid)"},
	ClassAuthorizeSession: {"user": "actor of type user or principal (uid): the person who authorized the client; the scopes are the privileges (the scope: labels)"},
	ClassEntityManagement: {"entity": "the one signal.labels role:<name> (name, type role); a change that touched several roles has no single entity"},
	ClassUserAccessManagement: {
		"user":       "target of type user (uid)",
		"privileges": "every signal.labels role:<name>",
	},
	ClassNetworkActivity: {
		"dst_endpoint": "signal.provenance.url_host of kind egress, else the host: and port: labels (ip or hostname, port)",
		"src_endpoint": "signal.src_endpoint.svc_name: the workload that dialled (Main, the worker, the egress proxy or the gateway)",
	},
	ClassAPIActivity: {
		"actor":        "actor of type user or principal (user.uid)",
		"api":          "",
		"src_endpoint": "",
	},
}

// TypeSources are the per-type sources of a required attribute whose class
// has no source for every type (Sources holds ""): the type's producer
// fills it (#2366 added signal.api and signal.src_endpoint). A signal of the
// type that lacks the field is still a Detection Finding by the rule for an
// absent required attribute.
var TypeSources = map[TypeAttribute]string{
	{"access.credential_denied", "api"}:                                 "signal.api (operation)",
	{"access.credential_denied", "src_endpoint"}:                        "signal.src_endpoint.svc_name (svc_name)",
	{"access.delegation_refused", "api"}:                                "signal.api (operation)",
	{"access.delegation_refused", "src_endpoint"}:                       "signal.src_endpoint.svc_name (svc_name) of an internal call; the exported client address (ip) of a call from outside",
	{"access.authz_denied", "api"}:                                      "signal.api (operation: the route template of the refused request)",
	{"access.authz_denied", "src_endpoint"}:                             "the exported client address (ip): /24 or /48 unless full addresses are on (ADR-0058 E7.4)",
	{securitysignal.TypeAgentAdminRefused, "api"}:                       "signal.api (operation: the tool of the refused call)",
	{securitysignal.TypeAgentAdminRefused, "src_endpoint"}:              "the exported client address (ip): /24 or /48 unless full addresses are on (ADR-0058 E7.4)",
	{securitysignal.TypeAgentAdminConfirmationDeclined, "api"}:          "signal.api (operation: the tool of the declined confirmation)",
	{securitysignal.TypeAgentAdminConfirmationDeclined, "src_endpoint"}: "the exported client address (ip): /24 or /48 unless full addresses are on (ADR-0058 E7.4)",
	{securitysignal.TypeAgentAdminCriticalApplied, "api"}:               "signal.api (operation: the tool of the applied plan)",
	{securitysignal.TypeAgentAdminCriticalApplied, "src_endpoint"}:      "the exported client address (ip): /24 or /48 unless full addresses are on (ADR-0058 E7.4)",
	{"resource.rate_limited", "api"}:                                    "signal.api (operation: the gateway route template of the refused call)",
	{"resource.budget_exceeded", "api"}:                                 "signal.api (operation: the gateway route template of the refused call)",
}

// Partial are the type attributes that TypeSources fills for some
// producers or paths of the type only, each with the story that fills the
// rest. The exported client address of an access.* signal (the ip of
// src_endpoint) is rendered by securitysignal.ExportClientAddress (E7.4,
// #2432) into auditexport.Signal.ClientAddress, which the export relay of
// the signal stream sets from the ledger row (E0.8a, #2335). A signal with
// neither a calling workload nor an address (a refusal whose client
// address could not be resolved) stays a Detection Finding.
//
// The class's actor is a person: a signal whose actor is an agent (a
// delegation the worker refused names the calling agent) or the system (an
// agent.session deny) is a Detection Finding even with api and src_endpoint,
// until an OCSF actor shape for an agent is defined. Today an
// access.credential_denied of a credential.use decision with a person
// principal is the one producer that fills API Activity.
var Partial = map[TypeAttribute]int{
	{"access.delegation_refused", "src_endpoint"}: 2335,
	{"access.authz_denied", "src_endpoint"}:       2335,
	// The client address of an administration MCP signal is the same
	// export-relay field (ADR-0064 F.4): the address of a client outside.
	{securitysignal.TypeAgentAdminRefused, "src_endpoint"}:              2335,
	{securitysignal.TypeAgentAdminConfirmationDeclined, "src_endpoint"}: 2335,
	{securitysignal.TypeAgentAdminCriticalApplied, "src_endpoint"}:      2335,
}

// TypeAttribute is one required attribute of one type.
type TypeAttribute struct {
	Type      string
	Attribute string
}

// The gateway's resource.* refusals (#2346) fill api and have no
// src_endpoint: elitea-main is the only caller of the gateway, so the
// gateway cannot name where a refused call came from. The caller identity
// of a worker or engine call is the assembler field of the signed identity
// tuple (E1.19, #2567). Only access.* signals carry an address (E7.4,
// #2432). Until then they are Detection Findings.
//
// Pending are the required attributes the envelope cannot carry yet, each
// with the producer story that adds the envelope field together with its
// ledger side and its grammar (coordinator decision for #2627). Until it
// lands, a signal of the type is exported as a Detection Finding. The list
// can only shrink: table_test.go fails on an entry whose attribute has a
// source, and on a missing attribute with no entry.
//
// resource.cap_reached (produced by E3.7a, #2377) is not here: it has no
// inbound call (the wall and spend caps are Main's own cancels, the
// worker's cap a settled frame), so #3316 classed it as a Detection Finding
// like resource.breaker_tripped instead of API Activity.
var Pending = map[TypeAttribute]int{
	{"resource.rate_limited", "src_endpoint"}:    2567,
	{"resource.budget_exceeded", "src_endpoint"}: 2567,
}
