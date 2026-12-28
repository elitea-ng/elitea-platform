package securitysignal_test

// A folded gateway refusal moves the coalescing window and the rule counters
// by its count (ADR-0058 E1.20b, issue 2653, AC 3), against a real
// PostgreSQL built from the migration corpus: the gateway publishes one
// message per type, reason and key per second with a count, and Main must
// see the true number of refusals, not the number of messages. Runs when
// ELITEA_TEST_DATABASE_URL is set.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

const foldRuleID = "derived.fixture_fold_weight"

// foldedRefusal is the wire body of a folded rate-limit refusal of user 8
// in project 42 that stands for count refusals.
func foldedRefusal(t *testing.T, eventID string, at time.Time, count int64) []byte {
	t.Helper()
	body := map[string]any{
		"v": 1, "event_id": eventID, "type": "resource.rate_limited", "disposition": "throttled", "confidence": "high",
		"detector": map[string]any{"component": "gateway-admission", "name": "rate_limit", "type": "rate_limit"},
		"labels":   []string{"code:rate_limit_exceeded", "limit:rate_limit"}, "project_id": "00000000-0000-0000-0000-000000000042", "user_id": "00000000-0000-0000-0000-000000000008",
		"stage": "admission", "route": "/llm/v1/chat/completions", "time": at.Format(time.RFC3339Nano), "origin": "server",
	}
	if count > 1 {
		body["count"] = count
		body["last_seen"] = at.Add(900 * time.Millisecond).Format(time.RFC3339Nano)
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestAFoldedRefusalMovesTheWindowAndTheRuleCountersByItsCount(t *testing.T) {
	pool := securitysignal.LedgerPoolForTest(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	now := func() time.Time { return at.Add(5 * time.Second) }

	// A copy of the built-in registry plus the fixture rule's derived type
	// (the singleton is never changed).
	reg := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		if err := reg.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range securitysignal.Builtin().Detectors() {
		if err := reg.RegisterDetector(d.Component, d.Name, d.Confidence); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register(securitysignal.Type{
		Name: foldRuleID, Title: "Fixture: refusals of one subject",
		Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
		Severity:     []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityLow}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	set := rules.NewSet()
	if err := set.Register(rules.Rule{
		ID: foldRuleID, Title: "Fixture: refusals of one subject",
		GroupBy: rules.GroupByUser,
		Types:   []string{"resource.rate_limited"},
		Groups: func(e securitysignal.Entry) []rules.Group {
			k, ok := rules.BySubject(e)
			if !ok {
				return nil
			}
			// Signals: the group counts signals, as derived.authn_burst's
			// account half does, so an aggregated entry is every signal it
			// stands for.
			return []rules.Group{{Key: k, Signals: true}}
		},
		Member: rules.MemberSignal, Threshold: 1000, Window: time.Hour, MinConfidence: securitysignal.ConfidenceLow,
	}); err != nil {
		t.Fatal(err)
	}
	ev, err := rules.New(rules.Config{Rules: set, Registry: reg, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: securitysignal.KeysForTest(), Registry: reg, Now: now, Counters: ev})

	ingestWire := func(body []byte, eventID string) {
		t.Helper()
		in, err := securitysignal.DecodeGatewaySignal(securitysignal.GatewaySignalSubject("resource.rate_limited"), eventID, body)
		if err != nil {
			t.Fatalf("decode: %v", err)
		}
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := ing.Ingest(ctx, tx, in); err != nil {
			t.Fatalf("ingest: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	counters := func() int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.security_signal_counters WHERE rule_id = $1`, foldRuleID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	window := func() int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `SELECT COALESCE(sum(count), 0) FROM elitea_runtime.security_signal_windows WHERE signal_type = 'resource.rate_limited'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// The first folded message of the key: its ledger row says count 7, and
	// the rule counted 7 members.
	first := uuid.NewString()
	ingestWire(foldedRefusal(t, first, at, 7), first)
	var stored int64
	if err := pool.QueryRow(ctx, `SELECT (convert_from(canonical, 'UTF8')::jsonb #>> '{signal,count}')::bigint
		FROM elitea_runtime.security_signals WHERE event_id = $1::uuid`, first).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 7 {
		t.Fatalf("the ledger row's signal.count is %d, want 7", stored)
	}
	if got := counters(); got != 7 {
		t.Fatalf("the rule counted %d members for a message of count 7", got)
	}
	// The next second's message of the same key folds into the window: the
	// window moves by 5, the counters by 5.
	before := window()
	second := uuid.NewString()
	ingestWire(foldedRefusal(t, second, at.Add(time.Second), 5), second)
	if got := window() - before; got != 5 {
		t.Fatalf("the window moved by %d for a message of count 5", got)
	}
	if got := counters(); got != 12 {
		t.Fatalf("the rule counted %d members, want 12", got)
	}
	// A message of one moves both by one.
	third := uuid.NewString()
	ingestWire(foldedRefusal(t, third, at.Add(2*time.Second), 1), third)
	if got := window() - before; got != 6 {
		t.Fatalf("the window moved by %d after a single refusal, want 6", got)
	}
	if got := counters(); got != 13 {
		t.Fatalf("the rule counted %d members, want 13", got)
	}
}

// A count on a type the gateway never folds is refused at decode: content.*
// is never aggregated.
func TestACountOffTheVolumeStreamIsRefused(t *testing.T) {
	id := uuid.NewString()
	body, err := json.Marshal(map[string]any{
		"v": 1, "event_id": id, "type": "content.secret", "disposition": "blocked",
		"time": time.Now().UTC().Format(time.RFC3339Nano), "origin": "server", "count": 3,
		"last_seen": time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := securitysignal.DecodeGatewaySignal(securitysignal.GatewaySignalSubject("content.secret"), id, body); err == nil {
		t.Fatal("a content signal with a count was accepted")
	}
}
