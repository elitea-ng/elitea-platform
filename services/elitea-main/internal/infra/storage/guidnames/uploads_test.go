package guidnames

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

func TestUploadsCloseWhenTheLongestAddressOfTheLastWriterExpired(t *testing.T) {
	stopped := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	require.Equal(t, stopped.Add(storage.UploadGrantTTL+time.Minute), UploadsClosedAt(stopped, time.Minute))
	require.Equal(t, 15*time.Minute, storage.UploadGrantTTL, "every issuer of an upload address uses this one lifetime")
}

// fakeClock moves when something sleeps on it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func TestWaitUntilReturnsAtOnceForAMomentThatHasPassed(t *testing.T) {
	var out bytes.Buffer
	clock := &fakeClock{t: time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)}
	require.NoError(t, WaitUntil(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), clock.now, clock.t.Add(-time.Second)))
	require.Empty(t, out.String(), "nothing to wait for, so nothing is logged")
}

func TestWaitUntilWaitsAndSaysSoInItsOwnLine(t *testing.T) {
	var out bytes.Buffer
	start := time.Now()
	require.NoError(t, WaitUntil(context.Background(), slog.New(slog.NewTextHandler(&out, nil)), time.Now, start.Add(50*time.Millisecond)))
	require.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)
	require.Contains(t, out.String(), "waiting for the upload addresses that the old servers gave out to expire")
}

func TestWaitUntilStopsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := WaitUntil(ctx, slog.New(slog.DiscardHandler), time.Now, time.Now().Add(time.Hour))
	require.ErrorIs(t, err, context.Canceled)
}

func TestTheEstimateOfTheTimeThatIsLeft(t *testing.T) {
	require.Equal(t, 30*time.Second, remaining(100, 400, 10*time.Second), "300 more at 10 per second")
	require.Zero(t, remaining(0, 400, time.Second), "nothing done: no speed to estimate with")
	require.Zero(t, remaining(500, 400, time.Second), "more than expected: no estimate")
	require.Zero(t, remaining(100, 0, time.Second), "nothing is known of the total")
}
