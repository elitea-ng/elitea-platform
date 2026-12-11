package credentialchange

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn"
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
	p.RowChanged(ctx, 7, "6f1c2d4e-0000-4000-8000-000000000001")
	p.VaultChanged(ctx, 1)
	p.RowChanged(ctx, 9, "")

	want := []string{
		`{"v":1,"owner_project_id":7,"configuration_id":"6f1c2d4e-0000-4000-8000-000000000001"}`,
		`{"v":1,"owner_project_id":1}`,
		`{"v":1,"owner_project_id":9}`,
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
	p.RowChanged(context.Background(), 0, "42")
	p.RowChanged(context.Background(), 7, "{{secret.openai}}")
	if len(conn.data) != 0 {
		t.Fatalf("published %s", conn.data)
	}
}

func TestPublishFailureDoesNotPanicOrBlock(t *testing.T) {
	p, _ := NewPublisher(&fakeConn{err: errors.New("nats: connection closed")}, nil, nil)
	p.VaultChanged(context.Background(), 7)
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
