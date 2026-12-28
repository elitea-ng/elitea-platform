package securitysignal

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/libs/go/egresslib/refusalsignal"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	securityv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/security/v1"
)

// The sub-application host's clone refusal (ADR-0058 E3.5c, issue 2375) is
// accepted as the host sends it: every label refusalsignal.CloneRefusalLabels
// can build passes the report grammar, including at its host bound, and the
// signal reaches the ingester with its project and labels.
func TestTheSubappCloneRefusalIsAccepted(t *testing.T) {
	ingester := &recorder{}
	server, _ := newServer(t, ingester)
	var signals []*securityv1.ReportedSignalV1
	for _, r := range []refusalsignal.CloneRefusal{
		{Engine: "DeepWiki", Host: "gitlab.example.com", ExecutionID: "exec-77"},
		{Engine: "DeepWiki", Host: "[2001:db8::1]"},
		{Engine: "DeepWiki", Host: strings.Repeat("a", refusalsignal.MaxHostBytes)},
		{Engine: "DeepWiki", ExecutionID: strings.Repeat("e", refusalsignal.MaxIDBytes-len(refusalsignal.LabelExecution))},
		{Engine: "DeepWiki"},
	} {
		signals = append(signals, &securityv1.ReportedSignalV1{
			EventId: uuid.NewString(), Type: string(refusalsignal.HostRefused), Disposition: "blocked",
			OccurredAtUnixMs: now.Add(-time.Minute).UnixMilli(), ProjectId: "00000000-0000-0000-0000-000000000041", ActorUserId: "00000000-0000-0000-0000-000000000009",
			Labels: refusalsignal.CloneRefusalLabels(r),
		})
	}
	if _, err := server.Report(peerContext(caller), request(signals...)); err != nil {
		t.Fatalf("the clone refusals were refused: %v", err)
	}
	if len(ingester.batches) != 1 || len(ingester.batches[0]) != len(signals) {
		t.Fatalf("batches %+v", ingester.batches)
	}
	got := ingester.batches[0][0]
	if got.ProjectID != objectids.ProjectIDFromTestNumber(41) || got.Type != "egress.host_refused" || strings.Join(got.Labels, ",") != "reason:host-not-allowed,engine:DeepWiki,host:gitlab.example.com,execution:exec-77" {
		t.Fatalf("signal %+v", got)
	}
}
