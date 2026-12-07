package pgxstats_test

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"

	"github.com/elitea-ng/elitea-platform/libs/go/observability"
	"github.com/elitea-ng/elitea-platform/libs/go/observability/pgxstats"
)

type fakeStat struct{}

func (fakeStat) AcquiredConns() int32                { return 3 }
func (fakeStat) IdleConns() int32                    { return 2 }
func (fakeStat) TotalConns() int32                   { return 5 }
func (fakeStat) MaxConns() int32                     { return 10 }
func (fakeStat) EmptyAcquireCount() int64            { return 7 }
func (fakeStat) EmptyAcquireWaitTime() time.Duration { return 1500 * time.Millisecond }
func (fakeStat) CanceledAcquireCount() int64         { return 1 }

func scrape(t *testing.T, p *observability.Provider) string {
	t.Helper()
	var body bytes.Buffer
	if err := p.WriteTextContext(context.Background(), &body); err != nil {
		t.Fatal(err)
	}
	return body.String()
}

// TestOnlyThePoolLabel: every family exists, carries the pool label and no
// other, and reads the pool's statistics.
func TestOnlyThePoolLabel(t *testing.T) {
	p, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := pgxstats.Register(p.MeterProvider(),
		pgxstats.Pool{Name: "main", Stat: func() pgxstats.Stat { return fakeStat{} }},
		pgxstats.Pool{Name: "runtime_control", Stat: func() pgxstats.Stat { return fakeStat{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reg.Unregister() }()

	text := scrape(t, p)
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(strings.NewReader(text))
	if err != nil {
		t.Fatalf("parse scrape: %v\n%s", err, text)
	}
	for _, name := range pgxstats.Families {
		family, ok := families[name]
		if !ok {
			t.Errorf("family %s is missing from the scrape:\n%s", name, text)
			continue
		}
		if got := len(family.GetMetric()); got != 2 {
			t.Errorf("family %s has %d series, want 2 (one per pool)", name, got)
		}
		for _, m := range family.GetMetric() {
			labels := m.GetLabel()
			if len(labels) != 1 || labels[0].GetName() != pgxstats.PoolLabel {
				t.Errorf("family %s series labels = %v, want only %q", name, labels, pgxstats.PoolLabel)
			}
		}
	}
	for _, want := range []string{
		`db_pool_acquired_connections{pool="main"} 3`,
		`db_pool_max_connections{pool="runtime_control"} 10`,
		`db_pool_acquire_wait_seconds_total{pool="main"} 1.5`,
		`db_pool_canceled_acquires_total{pool="main"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("scrape lacks %q:\n%s", want, text)
		}
	}
}

func TestRegisterRefusesAnUnboundedName(t *testing.T) {
	p, err := observability.NewLocalMetrics(nil)
	if err != nil {
		t.Fatal(err)
	}
	stat := func() pgxstats.Stat { return fakeStat{} }
	for _, pools := range [][]pgxstats.Pool{
		{{Name: "postgres://user:pw@db/x", Stat: stat}},
		{{Name: "Main", Stat: stat}},
		{{Name: "", Stat: stat}},
		{{Name: "main", Stat: stat}, {Name: "main", Stat: stat}},
		{{Name: "main"}},
		nil,
	} {
		if _, err := pgxstats.Register(p.MeterProvider(), pools...); err == nil {
			t.Errorf("Register(%v) accepted", pools)
		}
	}
}
