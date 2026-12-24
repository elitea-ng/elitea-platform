package credentialchange

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

type fakeConn struct {
	mu   sync.Mutex
	subj []string
	data [][]byte
	err  error
}

func (f *fakeConn) Publish(subject string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.subj = append(f.subj, subject)
	f.data = append(f.data, append([]byte(nil), data...))
	return nil
}

func TestPublisherWritesContentFreeEvents(t *testing.T) {
	conn := &fakeConn{}
	p, err := NewPublisher(conn, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	p.RowChanged(ctx, objectids.ProjectIDFromTestNumber(7), "6f1c2d4e-0000-4000-8000-000000000001")
	p.VaultChanged(ctx, objectids.ProjectIDFromTestNumber(1))
	p.RowChanged(ctx, objectids.ProjectIDFromTestNumber(9), "")
	p.ModelsChanged(ctx, objectids.ProjectIDFromTestNumber(1))

	want := []string{
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000007","configuration_id":"6f1c2d4e-0000-4000-8000-000000000001"}`,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000001"}`,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000009"}`,
		`{"v":1,"owner_project_id":"00000000-0000-0000-0000-000000000001","models":true}`,
	}
	if len(conn.data) != len(want) {
		t.Fatalf("published %d events, want %d", len(conn.data), len(want))
	}
	for i, w := range want {
		if conn.subj[i] != natsconn.CredentialChangeSubject {
			t.Errorf("subject %q", conn.subj[i])
		}
		if string(conn.data[i]) != w {
			t.Errorf("event %d = %s, want %s", i, conn.data[i], w)
		}
	}
}

func TestPublisherNeverPublishesAnInvalidChange(t *testing.T) {
	conn := &fakeConn{}
	p, _ := NewPublisher(conn, nil, nil)
	p.RowChanged(context.Background(), objectids.ProjectID{}, "42")
	p.RowChanged(context.Background(), objectids.ProjectIDFromTestNumber(7), "{{secret.openai}}")
	if len(conn.data) != 0 {
		t.Fatalf("published %s", conn.data)
	}
}

func TestPublishFailureDoesNotPanicOrBlock(t *testing.T) {
	p, _ := NewPublisher(&fakeConn{err: errors.New("nats: connection closed")}, nil, nil)
	p.VaultChanged(context.Background(), objectids.ProjectIDFromTestNumber(7))
	if got := publishErrorClass(errors.New("nats: connection closed")); got != "closed" {
		t.Fatalf("class = %q", got)
	}
	if got := publishErrorClass(errors.New("nats: outbound buffer limit exceeded")); got != "reconnecting" {
		t.Fatalf("class = %q", got)
	}
}

func TestNotifyIgnoresNilNotifiers(t *testing.T) {
	called := false
	Notify(nil, func(Notifier) { called = true })
	var typed *Publisher
	Notify(typed, func(Notifier) { called = true })
	if called {
		t.Fatal("a nil notifier was called")
	}
	if _, err := NewPublisher(nil, nil, nil); !errors.Is(err, ErrNoConnection) {
		t.Fatalf("err = %v", err)
	}
}

// The server reports a denied publish asynchronously, after Publish returned
// nil: the denial of this subject counts as refused; any other async error
// is not the publisher's.
func TestObserveAsyncErrorCountsARefusedPublish(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	var logs strings.Builder
	p, err := NewPublisher(&fakeConn{}, slog.New(slog.NewTextHandler(&logs, nil)), provider.Meter("t"))
	if err != nil {
		t.Fatal(err)
	}
	p.ObserveAsyncError(errors.New(`nats: permissions violation: Permissions Violation for Publish to "` +
		natsconn.CredentialChangeSubject + `"`))
	p.ObserveAsyncError(errors.New(`nats: permissions violation: Permissions Violation for Publish to "elitea.other"`))
	p.ObserveAsyncError(errors.New("nats: slow consumer, messages dropped"))
	p.ObserveAsyncError(nil)
	var typed *Publisher
	typed.ObserveAsyncError(errors.New("x"))

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	refused := int64(0)
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok || m.Name != metricPublishes {
				continue
			}
			for _, point := range sum.DataPoints {
				if outcome, _ := point.Attributes.Value("outcome"); outcome.AsString() == OutcomeRefused {
					refused += point.Value
				}
			}
		}
	}
	if refused != 1 {
		t.Fatalf("refused = %d, want 1", refused)
	}
	if strings.Count(logs.String(), "credential change refused by NATS") != 1 || !strings.Contains(logs.String(), "error_class=permission") {
		t.Fatalf("log = %s", logs.String())
	}
}
