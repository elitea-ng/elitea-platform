package auditexport

import "testing"

func TestWithBacklogSumsTheBacklogAndTakesTheLargestLag(t *testing.T) {
	view := withBacklog(AdminSink{Name: "s"}, []SinkStreamBacklog{
		{Stream: StreamAdminAudit, Backlog: 3, LagSeconds: 40},
		{Stream: StreamSecuritySignals, Backlog: 5, LagSeconds: 90},
	})
	if view.Backlog == nil || *view.Backlog != 8 || view.LagSeconds == nil || *view.LagSeconds != 90 {
		t.Fatalf("backlog %v lag %v, want 8 and 90", derefCount(view.Backlog), derefCount(view.LagSeconds))
	}
	if len(view.BacklogStreams) != 2 {
		t.Fatalf("streams = %+v", view.BacklogStreams)
	}
	none := withBacklog(AdminSink{Name: "s"}, nil)
	if none.Backlog != nil || none.LagSeconds != nil || none.BacklogStreams != nil {
		t.Fatalf("no position: %+v", none)
	}
}
