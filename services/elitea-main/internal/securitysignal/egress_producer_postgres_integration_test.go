package securitysignal

// Main's own egress refusals (ADR-0058 E3.5a, issue 2373) against a real
// PostgreSQL: a refusal made while serving a project's request lands in
// that project's partition, a refusal of an administrator's configuration
// (no project) in the platform partition; the row keeps the reason and
// surface labels and the destination host, and nothing of the URL's path or
// query. Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/egress"
)

func TestEgressRefusalsLandInTheirPartition(t *testing.T) {
	pool := newLedgerPool(t, 4)
	ing := newTestIngester()

	var (
		mu  sync.Mutex
		got []egress.Refusal
	)
	observe := func(_ context.Context, r egress.Refusal) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, r)
	}
	projectGuard := egress.NewForSurface(egress.SurfaceWebhook, nil, egress.WithRefusalObserver(observe))
	configGuard := egress.NewForSurface(egress.SurfaceAuditExport, nil, egress.WithRefusalObserver(observe))
	_ = projectGuard.Validate(egress.WithProject(context.Background(), objectids.ProjectIDFromTestNumber(uint64(77))), "http://169.254.169.254/latest/meta-data/?token=planted-secret")
	_ = configGuard.Validate(context.Background(), "http://127.0.0.1:9/planted-path")
	if len(got) != 2 {
		t.Fatalf("observed %d refusals, want 2", len(got))
	}

	cases := []struct {
		refusal   egress.Refusal
		partition string
		labels    string
		host      string
	}{
		{got[0], part("77"), "reason:address-not-public,surface:webhook", "169.254.169.254:80"},
		{got[1], PlatformPartition, "reason:address-not-public,surface:audit_export", "127.0.0.1:9"},
	}
	for _, tc := range cases {
		t.Run(tc.partition, func(t *testing.T) {
			in, ok := EgressRefusalInput(tc.refusal, objectids.UserID{}, time.Now())
			if !ok {
				t.Fatal("not derived")
			}
			row, out := ingestOne(t, pool, ing, in)
			if out.Duplicate || out.Coalesced {
				t.Fatalf("outcome %+v", out)
			}
			c := canonicalOf(t, row)
			if row.Partition != tc.partition || c.Partition != tc.partition {
				t.Fatalf("partition = %q/%q, want %q", row.Partition, c.Partition, tc.partition)
			}
			if c.Signal.Type != TypeEgressHostRefused || strings.Join(c.Signal.Labels, ",") != tc.labels {
				t.Fatalf("signal %+v", c.Signal)
			}
			if c.Signal.Provenance == nil || c.Signal.Provenance.URLHost != tc.host {
				t.Fatalf("provenance %+v, want url_host %q", c.Signal.Provenance, tc.host)
			}
			if raw := string(row.Canonical); strings.Contains(raw, "planted") {
				t.Fatalf("the row holds the URL's path or query: %s", raw)
			}
		})
	}
}
