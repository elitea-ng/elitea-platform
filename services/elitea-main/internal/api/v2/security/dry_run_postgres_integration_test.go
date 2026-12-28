package security_test

// The rule dry run against PostgreSQL (ADR-0058 E5.15, issue 2417): stored
// signals of twelve people, each in three runs, and of a thirteenth in two;
// the API answers 12 fires and the first ten matches for a draft of
// threshold 3, zero for a draft of threshold 4, and writes nothing (the
// counters, the fires, the signals and the rule rows are unchanged). A
// stored coalescing summary of the type is reported as coalesced, and the
// answer then says its count is a lower bound. Skipped without
// ELITEA_TEST_DATABASE_URL, like every other *_postgres_integration_test.go.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/rules"
)

const dryRunRule = "derived.test_dry_run_api"

// dryRunManager is a rules manager whose one rule counts the distinct runs
// of a subject in content.jailbreak signals.
func dryRunManager(t *testing.T, pool *pgxpool.Pool) *rules.Manager {
	t.Helper()
	reg := securitysignal.NewRegistry()
	for _, typ := range securitysignal.Builtin().Types() {
		if err := reg.Register(typ); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Register(securitysignal.Type{
		Name: dryRunRule, Title: "Fixture derived type",
		Dispositions: []securitysignal.Disposition{securitysignal.DispositionObserved},
		Severity:     []securitysignal.SeverityRow{{Disposition: securitysignal.DispositionObserved, Severity: securitysignal.SeverityHigh}},
		NoCoalesce:   true,
	}); err != nil {
		t.Fatal(err)
	}
	set := rules.NewSet()
	if err := set.Register(rules.Rule{
		ID: dryRunRule, Title: "Fixture: one subject in many runs", GroupBy: rules.GroupByUser,
		Types: []string{"content.jailbreak"},
		Groups: func(e securitysignal.Entry) []rules.Group {
			k, ok := rules.BySubject(e)
			if !ok {
				return nil
			}
			return []rules.Group{{Key: k}}
		},
		Member: rules.MemberRun, Threshold: 3, Window: time.Hour, MinConfidence: securitysignal.ConfidenceMedium,
	}); err != nil {
		t.Fatal(err)
	}
	ev, err := rules.New(rules.Config{Rules: set, Registry: reg})
	if err != nil {
		t.Fatal(err)
	}
	m, err := rules.NewManager(pool, ev, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// appendRuns stores one content.jailbreak signal per (person, run), and a
// coalescing summary of five folded signals.
func appendRuns(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	appender := securitysignal.NewAppender(nil)
	signal := func() securitysignal.Signal {
		return securitysignal.Signal{
			Type: "content.jailbreak", TaxonomyVersion: securitysignal.TaxonomyVersion, Category: "content",
			Severity: securitysignal.SeverityHigh, Confidence: securitysignal.ConfidenceMedium, Origin: securitysignal.OriginServer,
			Detector: &securitysignal.SignalDetector{Component: "elitea-llm-gateway", Name: "fixture", Type: "pattern"},
		}
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		for person := int64(1); person <= 13; person++ {
			surrogate, err := securitysignal.SurrogateFor(ctx, tx, objectids.UserIDFromTestNumber(uint64(1000+person)))
			if err != nil {
				return err
			}
			runs := 3
			if person == 13 {
				runs = 2
			}
			for run := range runs {
				if _, err := appender.Append(ctx, tx, securitysignal.Entry{
					EventID: uuid.NewString(), Time: base.Add(time.Duration(run) * time.Minute), ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)),
					Actor:       securitysignal.Actor{Type: "user", ID: surrogate, Role: "subject"},
					Correlation: &securitysignal.Correlation{CorrelationID: fmt.Sprintf("run-%d-%d", person, run)},
					Signal:      signal(),
				}); err != nil {
					return err
				}
			}
		}
		summary := signal()
		summary.Count = 5
		for range 5 {
			summary.Folded = append(summary.Folded, uuid.NewString())
		}
		_, err := appender.Append(ctx, tx, securitysignal.Entry{
			EventID: uuid.NewString(), Time: base.Add(10 * time.Minute), ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)),
			Actor: securitysignal.Actor{Type: "system", ID: "elitea-main"}, Signal: summary,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func tableRows(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	var counters, fires, signals, rulesRows int
	if err := pool.QueryRow(context.Background(), `
SELECT (SELECT count(*) FROM elitea_runtime.security_signal_counters),
       (SELECT count(*) FROM elitea_runtime.security_signal_rule_fires),
       (SELECT count(*) FROM elitea_runtime.security_signals),
       (SELECT count(*) FROM elitea_runtime.security_signal_rules)`).Scan(&counters, &fires, &signals, &rulesRows); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("counters %d fires %d signals %d rules %d", counters, fires, signals, rulesRows)
}

func dryRun(t *testing.T, h http.Handler, body string) security.DryRunView {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/console/security_signal_rules/"+dryRunRule+":dry_run", strings.NewReader(body))
	req = req.WithContext(auth.ContextWithUser(req.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000007", UserID: "00000000-0000-0000-0000-000000000007"}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dry run %s = %d (%s)", body, rec.Code, rec.Body)
	}
	return decode[security.DryRunView](t, rec)
}

func TestTheDryRunCountsTheStoredHistoryAndWritesNothing(t *testing.T) {
	pool := newCorpusPool(t)
	appendRuns(t, pool)
	r := chi.NewRouter()
	pass := func(next http.Handler) http.Handler { return next }
	r.Route("/console", func(r chi.Router) {
		security.NewRulesHandler(dryRunManager(t, pool)).MountAdmin(r, pass, pass)
	})
	rangeOf := fmt.Sprintf(`"since":%q,"until":%q`, base.Add(-time.Hour).Format(time.RFC3339), base.Add(time.Hour).Format(time.RFC3339))

	before := tableRows(t, pool)
	fires := dryRun(t, r, `{"enabled":true,"threshold":3,`+rangeOf+`}`)
	if fires.Fires != 12 || len(fires.Matches) != 10 || fires.Truncated {
		t.Fatalf("a draft that fires 12 times: fires %d, %d matches, truncated %v", fires.Fires, len(fires.Matches), fires.Truncated)
	}
	for _, m := range fires.Matches {
		if m.Members != 3 || len(m.ContributingSignalIDs) != 3 || m.GroupKinds != "subject" || m.Subject == nil ||
			!strings.HasPrefix(*m.Subject, "user:") || len(m.GroupKey) != 16 {
			t.Fatalf("match %+v", m)
		}
	}
	// The summary stands for five signals the replay could not count.
	if fires.Coalesced != 5 || !fires.LowerBound {
		t.Fatalf("coalesced %d lower bound %v, want 5 and a lower bound", fires.Coalesced, fires.LowerBound)
	}
	none := dryRun(t, r, `{"enabled":true,"threshold":4,`+rangeOf+`}`)
	if none.Fires != 0 || len(none.Matches) != 0 {
		t.Fatalf("a draft that would not fire: %d fires", none.Fires)
	}
	if after := tableRows(t, pool); after != before {
		t.Fatalf("a dry run wrote: before %s, after %s", before, after)
	}
}
