package securitysignal

import (
	"slices"
	"strings"
)

// ReportableType is one type a reporter may send, with the dispositions it
// may carry. The table is closed (owner decision on #2360, 2026-12-04): the
// identity the sub-application host presents is shared with the DeepWiki and
// Inventory engines, so the service accepts only the types the reporting
// stories name, never a type whose facts only Main knows (admin.*,
// derived.*, the other platform.* floor types). A story that adds a
// producer behind this service adds its row here.
//
// internal/securitysignal TestReportableTypesAreRegisteredAndReporterOwned
// fails when a row names a type the registry does not hold, a disposition
// the type cannot have, a type with a severity attribute, a Main-only type,
// or a client key on a type that is not access.*.
type ReportableType struct {
	Type         string
	Dispositions []string
	// ClientKey: the type may carry a client key. True for access.* only:
	// the clear client key is kept on access.* signals alone (#2365).
	ClientKey bool
	// Story is the story that reports the type, for the reviewer.
	Story string
}

// ReportableTypes is the closed table.
var ReportableTypes = []ReportableType{
	// E2.4d (#2363): a refused SPI caller of the sub-application host.
	{Type: "access.authn_failed", Dispositions: []string{"rejected"}, ClientKey: true, Story: "E2.4d #2363"},
	// E2.4d (#2363), E3.5c (#2375): a refused engine callback host.
	{Type: "egress.host_refused", Dispositions: []string{"blocked"}, Story: "E3.5c #2375"},
	// E3.8 (#2380): the sandbox supervisor's peer identity refusal.
	{Type: "sandbox.violation", Dispositions: []string{"blocked"}, Story: "E3.8 #2380"},
	// E3.12 (#2386): the scheduled chain verifier's failure. The one
	// platform.* type a reporter sends: the verifier runs in the scheduler
	// (ADR-0058 plan row E3.12, "reported to Main through the report
	// service").
	{Type: "platform.chain_broken", Dispositions: []string{"observed"}, Story: "E3.12 #2386"},
}

// ReporterPlatformTypes are the platform.* types the table may hold; any
// other platform.* type is Main's own (checked by the registry test).
var ReporterPlatformTypes = []string{"platform.chain_broken"}

func reportableType(name string) (ReportableType, bool) {
	for _, t := range ReportableTypes {
		if t.Type == name {
			return t, true
		}
	}
	return ReportableType{}, false
}

func (t ReportableType) allows(disposition string) bool {
	return slices.Contains(t.Dispositions, disposition)
}

// AccessType reports whether a type is access.* (the client key rule).
func AccessType(name string) bool { return strings.HasPrefix(name, "access.") }
