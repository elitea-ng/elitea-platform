package notify_test

// The routes API's writes against PostgreSQL (ADR-0058 E5.6d, issue 2673):
// every write appends one config.changed event; deleting or narrowing a
// route that is not the default raises one platform.control_disabled with
// route_removed or route_narrowed in the same transaction; widening raises
// none; the default route cannot be deleted or narrowed below the floor
// types, and a refused change writes nothing. Skipped without
// ELITEA_TEST_DATABASE_URL, like every other *_postgres_integration_test.go.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/notify"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/signaltest"
)

var routeAuthor = objectids.UserIDFromTestNumber(42)

// routeChanges answers the change label of every stored
// platform.control_disabled about a notification route, in ledger order.
func routeChanges(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT l FROM elitea_runtime.security_signals AS s,
       jsonb_array_elements_text(convert_from(s.canonical, 'UTF8')::jsonb #> '{signal,labels}') AS l
 WHERE s.signal_type = $1 AND l LIKE $2 ORDER BY s.id`, securitysignal.TypeControlDisabled, securitysignal.LabelChange+"route_%")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		out = append(out, strings.TrimPrefix(l, securitysignal.LabelChange))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func routeEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	return count(t, pool, `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
 WHERE event_type = $1 AND event->'data'->>'action' LIKE 'config.security_signal_routes.%'`,
		string(securityaudit.TypeConfigChanged))
}

func newRouteManager(t *testing.T) (*pgxpool.Pool, *notify.RouteManager) {
	t.Helper()
	pool := newCorpusPool(t)
	ing := securitysignal.NewIngester(securitysignal.IngesterConfig{Keys: signaltest.Keys()})
	t.Cleanup(securitysignal.InstallAuditSignals(ing))
	return pool, notify.NewRouteManager(pool)
}

func TestARouteNarrowedOrDeletedRaisesItsKindAndWideningRaisesNone(t *testing.T) {
	pool, m := newRouteManager(t)
	ctx := context.Background()
	in := teamRoute()
	in.ID = objectids.ObjectID{}
	created, err := m.Create(ctx, in, routeAuthor)
	if err != nil {
		t.Fatal(err)
	}
	if got := routeChanges(t, pool); len(got) != 0 || routeEvents(t, pool) != 1 {
		t.Fatalf("a create raised %v with %d events", got, routeEvents(t, pool))
	}

	// Widening: a lower severity, another channel and a higher cap.
	wider := created
	wider.MinSeverity = securitysignal.SeverityLow
	wider.Channels = append(wider.Channels, notify.ChannelWebPush)
	wider.RateCapPerHour = 40
	if _, err := m.Update(ctx, wider, routeAuthor); err != nil {
		t.Fatal(err)
	}
	if got := routeChanges(t, pool); len(got) != 0 || routeEvents(t, pool) != 2 {
		t.Fatalf("widening raised %v with %d events", got, routeEvents(t, pool))
	}

	// Narrowing: one recipient fewer.
	narrower := wider
	narrower.Recipients.UserIDs = []objectids.UserID{objectids.UserIDFromTestNumber(31)}
	if _, err := m.Update(ctx, narrower, routeAuthor); err != nil {
		t.Fatal(err)
	}
	if got := routeChanges(t, pool); !slices.Equal(got, []string{securitysignal.ChangeRouteNarrowed}) || routeEvents(t, pool) != 3 {
		t.Fatalf("narrowing raised %v with %d events, want one route_narrowed and 3 events", got, routeEvents(t, pool))
	}

	// Deleting it.
	if err := m.Delete(ctx, created.ID, routeAuthor); err != nil {
		t.Fatal(err)
	}
	want := []string{securitysignal.ChangeRouteNarrowed, securitysignal.ChangeRouteRemoved}
	if got := routeChanges(t, pool); !slices.Equal(got, want) || routeEvents(t, pool) != 4 {
		t.Fatalf("deleting raised %v with %d events, want %v and 4 events", got, routeEvents(t, pool), want)
	}
	if _, err := m.Get(ctx, created.ID); !errors.Is(err, notify.ErrRouteNotFound) {
		t.Fatalf("the deleted route reads %v", err)
	}
}

func TestTheDefaultRouteCannotBeDeletedOrNarrowedBelowTheFloorTypes(t *testing.T) {
	pool, m := newRouteManager(t)
	ctx := context.Background()
	def, err := notify.NewStore(pool).DefaultRoute(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Delete(ctx, def.ID, routeAuthor); !errors.Is(err, securitysignal.ErrFloorRoute) {
		t.Fatalf("deleting the default route: %v", err)
	}
	for name, f := range map[string]func(*notify.Route){
		"floor types off": func(r *notify.Route) { r.IncludeFloorTypes = false },
		"switched off":    func(r *notify.Route) { r.Enabled = false },
		"one project":     func(r *notify.Route) { r.ProjectIDs = []objectids.ProjectID{objectids.ProjectIDFromTestNumber(4)} },
		"one category":    func(r *notify.Route) { r.Categories = []string{"access"} },
	} {
		after := def
		f(&after)
		if _, err := m.Update(ctx, after, routeAuthor); !errors.Is(err, securitysignal.ErrFloorRoute) {
			t.Errorf("%s: %v, want refused", name, err)
		}
	}
	if got := routeChanges(t, pool); len(got) != 0 || routeEvents(t, pool) != 0 {
		t.Fatalf("a refused change wrote %v and %d events", got, routeEvents(t, pool))
	}
	// Widening the default route is accepted and raises nothing.
	wider := def
	wider.MinSeverity = securitysignal.SeverityMedium
	if _, err := m.Update(ctx, wider, routeAuthor); err != nil {
		t.Fatal(err)
	}
	if got := routeChanges(t, pool); len(got) != 0 || routeEvents(t, pool) != 1 {
		t.Fatalf("widening the default route raised %v with %d events", got, routeEvents(t, pool))
	}
	// Dropping a channel of the default route narrows it.
	fewer := wider
	fewer.Channels = []notify.Channel{notify.ChannelBell}
	if _, err := m.Update(ctx, fewer, routeAuthor); err != nil {
		t.Fatal(err)
	}
	if got := routeChanges(t, pool); !slices.Equal(got, []string{securitysignal.ChangeRouteNarrowed}) {
		t.Fatalf("dropping a channel of the default route raised %v", got)
	}
}
