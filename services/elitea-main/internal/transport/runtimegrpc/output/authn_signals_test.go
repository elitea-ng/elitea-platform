package output

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/peer"

	runtimev1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/runtime/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimesignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/workloadauth"
)

type recordingSink struct {
	mu  sync.Mutex
	got []runtimesignal.Refusal
}

func (r *recordingSink) WorkloadRefused(x runtimesignal.Refusal) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got = append(r.got, x)
}

// ADR-0058 E2.4b (#2361): a frame refused AUTHENTICATION_FAILED gives one
// signal (plane output, RPC Publish, reason workload_session_not_accepted,
// the peer address as the client key, the execution the frame named); an
// unreadable session registry (retryable) gives none. The acknowledgement
// is the one TestOutputIngestAnswersAnUnreadableSessionStoreAsRetryable
// checks; nothing in the signal comes from the fence's secrets.
func TestARefusedOutputFrameGivesOneSignal(t *testing.T) {
	for _, tc := range []struct {
		name    string
		refusal error
		signals int
	}{
		{"session refused", workloadauth.ErrWorkloadUnauthorized, 1},
		{"store unreadable", fmt.Errorf("%w: %w", workloadauth.ErrWorkloadUnauthorized, workloadauth.ErrSessionStoreUnavailable), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := readCorpusFrame(t, "valid")
			frame.Identity.ExecutionId = "0123456789abcdef0123456789abcdef"
			sink := &recordingSink{}
			server, err := NewServer(ServerConfig{
				OutputSchemaRevision: "elitea.runtime.execution-output.v1",
				MaxFrameBytes:        64 * 1024, CreditFrames: 8, CreditBytes: 64 * 1024,
			}, &outputAuthorizerStub{err: tc.refusal}, &validationIngestorStub{}, &failureIngestorStub{})
			if err != nil {
				t.Fatal(err)
			}
			server.WithRefusalSignals(sink)
			ctx := peer.NewContext(context.Background(), &peer.Peer{Addr: &net.TCPAddr{IP: net.ParseIP("10.4.5.6"), Port: 3}})
			stream := &outputStreamStub{context: ctx, frames: []*runtimev1.ExecutionOutputFrameV1{frame}}
			if err := server.Publish(stream); err != nil {
				t.Fatal(err)
			}
			if len(sink.got) != tc.signals {
				t.Fatalf("%d signals, want %d: %+v", len(sink.got), tc.signals, sink.got)
			}
			if tc.signals == 0 {
				return
			}
			r := sink.got[0]
			if r.Plane != runtimesignal.PlaneOutput || r.RPC != "Publish" || r.Service != "elitea.runtime.v1.ExecutionOutputService" ||
				r.Reason != runtimesignal.ReasonWorkloadSessionNotAccepted || r.ClientKey() != "10.4.5.6" ||
				r.ExecutionID != "0123456789abcdef0123456789abcdef" {
				t.Fatalf("refusal = %+v", r)
			}
			text := fmt.Sprintf("%#v", r)
			for _, secret := range []string{frame.GetFence().GetWorkloadSessionId(), frame.GetFence().GetProducerId()} {
				if secret != "" && strings.Contains(text, secret) {
					t.Fatalf("refusal holds %q: %s", secret, text)
				}
			}
		})
	}
}
