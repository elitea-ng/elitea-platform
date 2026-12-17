package gateway

import (
	"sync"
	"testing"
)

// TestConcurrentCompilesShareTheEnvSafely compiles on the shared env from many
// goroutines at once. Without the compile lock, go test -race reports cel-go's
// checker writing its identifier catalog (a sync.Once, built on the first
// undeclared name) while another check clones the env for a comprehension and
// reads that field unlocked (ci-gateway on PR #4057). The catalog is built once
// per env, so each round starts from a fresh env and lets every goroutine go at
// once.
func TestConcurrentCompilesShareTheEnvSafely(t *testing.T) {
	exprs := []string{
		"no_such_variable == 1",
		"[1, 2, 3].all(x, x > 0)",
		"[1, 2].exists(y, y == 2) && also_undeclared",
		"[3].map(z, z * 2).size() == 1",
	}
	t.Cleanup(func() { routingCELEnv.once, routingCELEnv.env, routingCELEnv.err = sync.Once{}, nil, nil })
	for range 100 {
		routingCELEnv.once, routingCELEnv.env, routingCELEnv.err = sync.Once{}, nil, nil
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 32 {
			wg.Add(1)
			go func(expr string) {
				defer wg.Done()
				<-start
				_ = CompileRoutingCEL(expr) // only the race matters here; results are checked by the other tests
			}(exprs[i%len(exprs)])
		}
		close(start)
		wg.Wait()
	}
}
