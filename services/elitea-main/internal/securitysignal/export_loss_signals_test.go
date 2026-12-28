package securitysignal

import (
	"slices"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// One loss row is one platform.export_degraded with a stable event id and
// the sink, stream, reason and row count as labels (ADR-0058 E4.9).
func TestDeriveExportLoss(t *testing.T) {
	l := ExportLoss{ID: 42, Stream: "admin_audit", Sink: "webhook", Rows: 7, RecordedAt: time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)}
	in := DeriveExportLoss(l)
	if in.EventID != DeriveExportLoss(l).EventID {
		t.Fatal("the event id is not stable")
	}
	other := l
	other.ID = 43
	if DeriveExportLoss(other).EventID == in.EventID {
		t.Fatal("two loss rows share an event id")
	}
	want := []string{"reason:expired_unexported", "sink:webhook", "stream:admin_audit", "rows:7"}
	if in.Type != TypeExportDegraded || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) || !slices.Equal(in.Labels, want) || in.Disposition != DispositionObserved {
		t.Fatalf("input %+v", in)
	}
	if _, ok := Builtin().Lookup(in.Type); !ok {
		t.Fatal("platform.export_degraded is not registered")
	}
}
