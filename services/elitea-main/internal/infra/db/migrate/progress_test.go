package migrate

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestProgressLogsDoneOfTotalOnTheClock(t *testing.T) {
	var out lockedBuffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	p := StartProgress(context.Background(), log, "tenant migrations: progress", 10, 20*time.Millisecond, "step", "x")
	p.Add(3)
	require.Eventually(t, func() bool { return strings.Contains(out.String(), `"done":3`) }, 2*time.Second, 5*time.Millisecond)
	p.Add(4)
	require.Eventually(t, func() bool { return strings.Contains(out.String(), `"done":7`) }, 2*time.Second, 5*time.Millisecond,
		"a line comes while no unit ends: the log is not silent")
	p.Stop()
	after := out.String()
	time.Sleep(60 * time.Millisecond)
	require.Equal(t, after, out.String(), "no line after Stop")
	require.Contains(t, after, `"msg":"tenant migrations: progress"`)
	require.Contains(t, after, `"total":10`)
	require.Contains(t, after, `"step":"x"`)
}

func TestProgressWithNothingToDoIsQuiet(t *testing.T) {
	var out lockedBuffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	p := StartProgress(context.Background(), log, "x", 0, time.Millisecond)
	time.Sleep(10 * time.Millisecond)
	p.Stop()
	p.Add(1)
	require.Empty(t, out.String())
}

func TestProgressStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	p := StartProgress(ctx, slog.New(slog.NewJSONHandler(&lockedBuffer{}, nil)), "x", 5, time.Millisecond)
	cancel()
	p.Stop() // returns: the goroutine has ended
}
