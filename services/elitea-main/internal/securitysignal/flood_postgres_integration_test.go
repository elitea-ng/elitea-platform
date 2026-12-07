package securitysignal_test

// The Main half of the Flood verification row with a FULL volume stream
// (ADR-0058 E1.20b, issue 2653, AC 2), against a nats-server started from
// the chart's own configuration after the real bootstrap with a small
// volume byte limit, a PostgreSQL built from the migration corpus, and the
// audit export with the test SIEM (siem_postgres_integration_test.go).
//
// The volume stream is filled with folded refusals of user 8 until it
// refuses, and keeps refusing (limits retention: draining does not free
// it) while the flood goes on. The blocked injection of user 9 is published
// on the signal stream; Main's two drains ingest, and the signal relay
// delivers it to both environment sinks within 30 seconds of its publish.
// The gateway half (the publisher under the same full stream) is
// services/elitea-llm-gateway/internal/signalpub/flood_test.go.
//
// Each link is load-bearing: with no drain the event stops before the
// ledger, with the gate or the switch off it stops at the relay, with no
// sink nothing leaves; the failure names that stage (testSIEM.diagnose).
// Runs when ELITEA_TEST_DATABASE_URL is set and a nats-server is found.

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/natsconn/natstest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestUnderAFullVolumeStreamABlockedInjectionReachesTheTestSIEM(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	s := natstest.Start(t)
	s.Bootstrap(t, map[string]string{"NATS_SIGNALS_VOLUME_MAX_BYTES": fmt.Sprint(16 * 1024)})
	flood := securitysignal.LoadGatewayFloodForTest(t)
	siem := startSIEM(t, pool, siemOn)
	gw := securitysignal.GatewayJetStreamForTest(t, s)

	publish := func(fold int64) error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, err := gw.PublishMsg(ctx, flood.FoldedRefusal(t, fold))
		return err
	}
	// Fill the volume stream until it refuses (discard new).
	full := false
	for range 4096 {
		if full = publish(100) != nil; full {
			break
		}
	}
	if !full {
		t.Fatal("the volume stream never refused a publish; its byte limit is not in effect")
	}

	// Main drains both streams; the flood goes on against the full stream.
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest()})
	content, volume := securitysignal.BindGatewayDrainsForTest(t, securitysignal.MainJetStreamForTest(t, s), pool, ing)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, d := range []*securitysignal.Drain{content, volume} {
		wg.Add(1)
		go func() { defer wg.Done(); d.Run(ctx) }()
	}
	var refused, accepted atomic.Int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		for ctx.Err() == nil {
			if publish(100) != nil {
				refused.Add(1)
			} else {
				accepted.Add(1)
			}
		}
	}()
	defer func() { cancel(); wg.Wait() }()

	injectedAt := time.Now()
	pctx, pcancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err := gw.PublishMsg(pctx, flood.Injection)
	pcancel()
	if err != nil {
		t.Fatalf("the signal stream refused the blocked injection under the flood: %v", err)
	}
	siem.requireDelivered(t, injectedAt, flood.InjectionID)
	took := time.Since(injectedAt)
	cancel()
	wg.Wait()

	if refused.Load() == 0 || accepted.Load() != 0 {
		t.Fatalf("while the injection travelled the volume stream refused %d and accepted %d flood messages; want it full and refusing",
			refused.Load(), accepted.Load())
	}
	t.Logf("flood: the injection reached both sinks %v after its publish; %d flood messages refused meanwhile; volume drain %v",
		took, refused.Load(), volume.Counts())
}
