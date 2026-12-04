package securitysignal

import (
	"slices"
	"strings"
	"testing"

	report "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/runtimegrpc/securitysignal"
)

// TestReportableTypesAreRegisteredAndReporterOwned guards the report
// service's closed table of reportable types (ADR-0058 E2.4a, #2360): every
// row is a registered, live type with dispositions it can have and no
// severity attribute the request cannot carry; no row is a type whose facts
// only Main knows (admin.*, derived.*, and every platform.* floor type except
// the ones a reporter is named for); only access.* rows take a client key.
func TestReportableTypesAreRegisteredAndReporterOwned(t *testing.T) {
	registry := Builtin()
	seen := map[string]bool{}
	for _, row := range report.ReportableTypes {
		if seen[row.Type] {
			t.Errorf("%s is listed twice", row.Type)
		}
		seen[row.Type] = true
		typ, ok := registry.Lookup(row.Type)
		if !ok {
			t.Errorf("%s is not a registered type", row.Type)
			continue
		}
		if typ.Retired {
			t.Errorf("%s is retired", row.Type)
		}
		if len(row.Dispositions) == 0 {
			t.Errorf("%s lists no disposition", row.Type)
		}
		for _, d := range row.Dispositions {
			// The request has no attribute value: the severity must not
			// depend on one.
			if _, err := typ.DefaultSeverity(Disposition(d), AnyValue); err != nil {
				t.Errorf("%s/%s: %v", row.Type, d, err)
			}
		}
		if typ.Attribute != nil && len(typ.Attribute.Values) > 0 {
			t.Errorf("%s has a closed severity attribute the report cannot carry", row.Type)
		}
		switch category := typ.Category(); {
		case category == "admin" || category == "derived":
			t.Errorf("%s is Main's own (%s.*)", row.Type, category)
		case category == "platform" && !slices.Contains(report.ReporterPlatformTypes, row.Type):
			t.Errorf("%s is a platform.* type no reporter is named for", row.Type)
		case IsFloorType(row.Type) && !slices.Contains(report.ReporterPlatformTypes, row.Type):
			t.Errorf("%s is a floor type", row.Type)
		}
		if row.ClientKey != strings.HasPrefix(row.Type, "access.") {
			t.Errorf("%s: a client key is for access.* types only (ClientKey=%v)", row.Type, row.ClientKey)
		}
		if row.ClientKey != report.AccessType(row.Type) {
			t.Errorf("%s: the client key rule and AccessType disagree", row.Type)
		}
		if row.Story == "" {
			t.Errorf("%s names no reporting story", row.Type)
		}
	}
	for _, name := range report.ReporterPlatformTypes {
		if !seen[name] {
			t.Errorf("ReporterPlatformTypes names %s, which is not reportable", name)
		}
	}
}

// A label the report service accepts is never dropped by ingest: the
// service's grammar is a strict subset of Name.
func TestReportLabelsAreLedgerNames(t *testing.T) {
	samples := []string{
		"a", "reason:peer_not_allowed", "rpc:/elitea.subapp.v1.ProviderService/Call",
		"kind:x (y) #1+2/3", "0", strings.Repeat("z", report.MaxLabelBytes), "a b", "A-B.C_D",
	}
	// Every printable ASCII byte at every position class.
	for c := byte(0x20); c < 0x7f; c++ {
		samples = append(samples, string([]byte{c}), "a"+string([]byte{c}), "a"+string([]byte{c})+"b")
	}
	accepted := 0
	for _, s := range samples {
		if !report.ValidLabel(s) {
			continue
		}
		accepted++
		if got, ok := Name(s); !ok || got != s {
			t.Errorf("the report service accepts %q, which Name refuses or changes (%q, %v)", s, got, ok)
		}
	}
	if accepted < 100 {
		t.Fatalf("only %d samples accepted; the sample set is wrong", accepted)
	}
}
