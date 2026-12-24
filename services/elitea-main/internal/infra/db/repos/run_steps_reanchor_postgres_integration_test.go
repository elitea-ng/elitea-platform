package repos

// The run step verifier resumes from a chain re-anchor (ADR-0058 E4.15b,
// issue 2665) against a real PostgreSQL: after a planted break and a signed
// link of the run's chain partition VerifyRun passes from the link and lists
// the acknowledged break; a second break after it still fails; a forged
// link, or one that names another step, fails.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/chainlink/chainlinktest"
)

func TestRunStepsVerifyResumesFromAReanchor(t *testing.T) {
	pool, store, service, _ := setUpRunSteps(t)
	ctx := context.Background()
	seedEgressExecution(t, pool, "exec-rs-anchor", objectids.ProjectIDFromTestNumber(3), objectids.ApplicationIDFromTestNumber(31))
	steps := twoToolsAndARetrieval()
	for i, id := range []string{stepOutput, "6c1f9a52-0d3b-4e7a-9c8d-1f2e3a4b5c6d", "7d2fab63-1e4c-4f8b-8d9e-2a3b4c5d6e7f"} {
		steps = append(steps, reportedStep(id, runevidence.KindOutput, time.Duration(3+i)*time.Second))
	}
	if n, err := service.Report(ctx, "exec-rs-anchor", 1, steps); err != nil || n != 6 {
		t.Fatalf("report: n=%d err=%v", n, err)
	}
	keys := chainlinktest.NewKeys(t)
	store.WithChainLinkKeys(keys)
	verify := func() (RunVerification, error) {
		return store.VerifyRun(ctx, objectids.ProjectIDFromTestNumber(3), "exec-rs-anchor")
	}
	link := func(brk, ack int64, forge bool) int64 {
		return keys.Plant(t, pool, chainlinktest.Link{Stream: chainlink.StreamRunSteps, Partition: "run:exec-rs-anchor",
			Break: chainlink.Position{Sequence: brk}, Ack: chainlink.Position{Sequence: ack}, Forge: forge})
	}
	clear := func() {
		if _, err := pool.Exec(ctx, `DELETE FROM elitea_runtime.audit_chain_links`); err != nil {
			t.Fatal(err)
		}
	}

	asReplica(t, pool, `UPDATE elitea_runtime.run_steps SET name = 'rewritten' WHERE run_id = 'exec-rs-anchor' AND seq = 2`)
	if r, err := verify(); err != nil || r.Break == nil || r.Break.Seq != 2 {
		t.Fatalf("before the re-anchor: %+v %v", r.Break, err)
	}
	link(3, 3, false)
	if r, _ := verify(); r.Break == nil || r.Break.Seq != 2 || len(r.Acknowledged) != 0 {
		t.Fatalf("a link of another step: %+v", r)
	}
	clear()
	link(2, 3, true)
	if r, _ := verify(); r.Break == nil || !strings.Contains(r.Break.Reason, "does not verify") {
		t.Fatalf("a forged link: %+v", r.Break)
	}
	clear()
	id := link(2, 3, false)
	r, err := verify()
	if err != nil || r.Break != nil || r.Verified != 4 || len(r.Acknowledged) != 1 || r.Acknowledged[0].LinkID != id {
		t.Fatalf("after the re-anchor: %+v %+v %v", r, r.Break, err)
	}
	store.WithChainLinkKeys(nil)
	if r, _ := verify(); r.Break == nil || r.Break.Seq != 2 {
		t.Fatalf("without the key: %+v", r.Break)
	}
	store.WithChainLinkKeys(keys)

	// A second, unacknowledged break after the link still fails.
	asReplica(t, pool, `UPDATE elitea_runtime.run_steps SET name = 'rewritten' WHERE run_id = 'exec-rs-anchor' AND seq = 5`)
	if r, _ := verify(); r.Break == nil || r.Break.Seq != 5 || len(r.Acknowledged) != 1 {
		t.Fatalf("a second break: %+v", r.Break)
	}
}
