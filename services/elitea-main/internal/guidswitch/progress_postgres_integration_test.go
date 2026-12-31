package guidswitch_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
)

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// slowUnits is a step of four units that each take a moment, as the units of a
// large installation do.
type slowUnits struct{}

func (slowUnits) Name() string { return "slow-units" }

func (slowUnits) Units(context.Context, *guidswitch.Env) ([]guidswitch.Unit, error) {
	var units []guidswitch.Unit
	for _, key := range []string{"a", "b", "c", "d"} {
		units = append(units, guidswitch.Unit{Key: key, Run: func(ctx context.Context, _ pgx.Tx) (map[string]any, error) {
			select {
			case <-time.After(60 * time.Millisecond):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return nil, nil
		}})
	}
	return units, nil
}

// A conversion of a large installation ran for 38 minutes and said nothing
// between its first and last line. A step says how far it has come, on the
// clock, with the units done and the units in all.
func TestAStepLogsDoneOfTotalWhileItRuns(t *testing.T) {
	pool := sealDatabase(t)
	var out syncBuffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	opts := sealOptions(log, slowUnits{})
	opts.ProgressEvery = 25 * time.Millisecond
	require.NoError(t, guidswitch.Run(context.Background(), pool, []byte(sealList), opts))

	lines := 0
	for _, l := range strings.Split(out.String(), "\n") {
		if strings.Contains(l, `"msg":"guidswitch: step progress"`) {
			if !strings.Contains(l, `"step":"slow-units"`) {
				continue // another step of the same run
			}
			lines++
			require.Contains(t, l, `"total":4`)
			require.Contains(t, l, `"done":`)
		}
	}
	require.GreaterOrEqual(t, lines, 2, "a line comes on the clock while the units run")
}
