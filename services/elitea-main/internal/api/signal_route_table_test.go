package api

// The route template grammar of the security signal ingest (ADR-0058
// decision 7, E0.4b #2628) built from the router Main serves: every pattern
// chi.Walk finds is a valid template, and a raw path or a hostile string is
// not.

import (
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func TestSignalRouteTemplatesAreTheProductionRouterPatterns(t *testing.T) {
	pool := &pgxpool.Pool{}
	router := NewRouter(RouterConfig{
		Pool:         pool,
		AppsRepo:     dbrepos.NewApplicationsRepo(pool),
		ConvsRepo:    dbrepos.NewConversationsRepo(pool),
		SkillsRepo:   dbrepos.NewSkillsRepo(pool),
		FoldersRepo:  dbrepos.NewFoldersRepo(pool),
		MemoriesRepo: dbrepos.NewMemoriesRepo(pool),
		TagsRepo:     dbrepos.NewTagsRepo(pool),
	})
	table, err := securitysignal.NewRouteTable(router)
	if err != nil {
		t.Fatal(err)
	}
	if table.Len() < 100 {
		t.Fatalf("the route table holds %d templates", table.Len())
	}
	walked := 0
	if err := chi.Walk(router, func(_, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		walked++
		if _, ok := table.Template(pattern); !ok {
			t.Errorf("the router serves %q but the table refuses it", pattern)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if walked == 0 {
		t.Fatal("chi.Walk found no route")
	}
	for _, s := range []string{
		"/api/v2/console/gateway/models/42",
		"/api/v2/console/gateway/models/{id}/../../x",
		"/api/v2/console/gateway/models/{id}|x",
		"/api/v2/console/gateway/models/{id}\nsrc=1",
		"/api/v2/console/gateway/models/{id}?q=1",
		"https://example.com/api/v2/console/gateway/models/{id}",
		"/api/v2/does-not-exist",
	} {
		if _, ok := table.Template(s); ok {
			t.Errorf("%q is accepted as a route template", s)
		}
	}
}
