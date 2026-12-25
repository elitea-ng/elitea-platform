package mcp

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

func TestAssembleToolkitToolsBoundsConcurrencyAtEightAndPreservesOrder(t *testing.T) {
	const totalToolkits = 32
	instances := make([]toolkitCatalogRow, 0, totalToolkits)
	for i := 1; i <= totalToolkits; i++ {
		instances = append(instances, toolkitCatalogRow{
			id:          objectids.ToolkitIDFromTestNumber(uint64(i)),
			name:        fmt.Sprintf("tk%02d", i),
			toolkitType: "mcp_custom",
			description: fmt.Sprintf("desc-%02d", i),
			selected:    []byte(`["op"]`),
		})
	}

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	resolve := func(ctx context.Context, _ string, _ objectids.UserID, toolkitID objectids.ToolkitID, _ string) (map[string]map[string]any, map[string]bool, bool, error) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		defer inFlight.Add(-1)

		// Skew latencies so odd IDs finish slower than even IDs; output order must stay deterministic.
		delay := 5 * time.Millisecond
		if toolkitID[len(toolkitID)-1]%2 == 1 {
			delay = 15 * time.Millisecond
		}
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, nil, true, ctx.Err()
		}
		return map[string]map[string]any{
			"op": {"type": "object", "properties": map[string]any{"id": map[string]any{"type": "integer"}}},
		}, map[string]bool{"op": true}, true, nil
	}

	tools, err := assembleToolkitTools(context.Background(), `"p_00000000000000000000000000000007"`, objectids.UserIDFromTestNumber(41), instances, resolve)
	require.NoError(t, err)
	require.Len(t, tools, totalToolkits)
	require.Greater(t, maxInFlight.Load(), int32(1), "discovery should run concurrently")
	require.LessOrEqual(t, maxInFlight.Load(), int32(externalCatalogDiscoveryConcurrency), "concurrency must stay bounded at 8")
	for i, tool := range tools {
		require.Equal(t, fmt.Sprintf("tk%02d_op", i+1), tool.Name)
		require.Equal(t, objectids.ToolkitIDFromTestNumber(uint64(i+1)), tool.toolkitID)
	}
}

func TestAssembleToolkitToolsFailsClosedAndCancelsSiblings(t *testing.T) {
	instances := make([]toolkitCatalogRow, 0, 16)
	for i := 1; i <= 16; i++ {
		instances = append(instances, toolkitCatalogRow{
			id:          objectids.ToolkitIDFromTestNumber(uint64(i)),
			name:        fmt.Sprintf("tk%02d", i),
			toolkitType: "mcp_custom",
			selected:    []byte(`["op"]`),
		})
	}

	sentinelErr := errors.New("discovery failed")
	var canceledCount atomic.Int32
	resolve := func(ctx context.Context, _ string, _ objectids.UserID, toolkitID objectids.ToolkitID, _ string) (map[string]map[string]any, map[string]bool, bool, error) {
		if toolkitID == objectids.ToolkitIDFromTestNumber(3) {
			return nil, nil, true, sentinelErr
		}
		select {
		case <-ctx.Done():
			canceledCount.Add(1)
			return nil, nil, true, ctx.Err()
		case <-time.After(200 * time.Millisecond):
			return map[string]map[string]any{"op": {"type": "object"}}, map[string]bool{"op": true}, true, nil
		}
	}

	tools, err := assembleToolkitTools(context.Background(), `"p_00000000000000000000000000000007"`, objectids.UserIDFromTestNumber(41), instances, resolve)
	require.ErrorIs(t, err, sentinelErr)
	require.Nil(t, tools)
	require.GreaterOrEqual(t, canceledCount.Load(), int32(1), "sibling discovery must observe cancellation on fail-closed error")
}

func TestAssembleToolkitToolsEnforcesToolLimitDeterministically(t *testing.T) {
	selected := make([]string, 0, 500)
	for i := 0; i < 500; i++ {
		selected = append(selected, fmt.Sprintf("op_%d", i))
	}
	rawSelected := []byte(`["` + func() string {
		out := selected[0]
		for _, s := range selected[1:] {
			out += `","` + s
		}
		return out
	}() + `"]`)

	instances := make([]toolkitCatalogRow, 0, 9) // 9 * 500 = 4500 > 4096
	for i := 1; i <= 9; i++ {
		instances = append(instances, toolkitCatalogRow{
			id:          objectids.ToolkitIDFromTestNumber(uint64(i)),
			name:        fmt.Sprintf("tk%02d", i),
			toolkitType: "builtin",
			selected:    rawSelected,
		})
	}
	resolve := func(_ context.Context, _ string, _ objectids.UserID, _ objectids.ToolkitID, _ string) (map[string]map[string]any, map[string]bool, bool, error) {
		return nil, nil, false, nil
	}
	_, err := assembleToolkitTools(context.Background(), `"p_00000000000000000000000000000007"`, objectids.UserIDFromTestNumber(41), instances, resolve)
	require.ErrorIs(t, err, errExternalCatalogLimit)
}

func BenchmarkAssembleToolkitTools32Bounded8(b *testing.B) {
	instances := make([]toolkitCatalogRow, 0, 32)
	for i := 1; i <= 32; i++ {
		instances = append(instances, toolkitCatalogRow{
			id:          objectids.ToolkitIDFromTestNumber(uint64(i)),
			name:        fmt.Sprintf("tk%02d", i),
			toolkitType: "mcp_custom",
			selected:    []byte(`["op"]`),
		})
	}
	resolve := func(_ context.Context, _ string, _ objectids.UserID, _ objectids.ToolkitID, _ string) (map[string]map[string]any, map[string]bool, bool, error) {
		return map[string]map[string]any{"op": {"type": "object"}}, map[string]bool{"op": true}, true, nil
	}
	b.ReportAllocs()
	for range b.N {
		tools, err := assembleToolkitTools(b.Context(), `"p_00000000000000000000000000000007"`, objectids.UserIDFromTestNumber(41), instances, resolve)
		if err != nil || len(tools) != 32 {
			b.Fatalf("tools=%d err=%v", len(tools), err)
		}
	}
}
