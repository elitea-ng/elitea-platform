package conversations_test

// The foreign-entity 404 of the conversation routes (ADR-0058 E2.6b, #2656)
// against a real PostgreSQL. A member of project 1 who names a conversation
// uuid that is not in project 1 gets the same 404 as before and the handler
// hands one content-free candidate to the request's sink: the entity kind,
// the uuid, the path's project and the caller. The handler runs exactly the
// queries it ran before (a recording tracer), and none of them looks the
// owner up: that lookup is the buffer drain's, off the request path
// (internal/securitysignal TestCrossTenantCandidatesAreCheckedBeforeIngest
// covers the owner's partition, the surrogate actor and the ids that exist
// nowhere or in two projects). Runs when ELITEA_TEST_DATABASE_URL is set.

import (
	"bytes"
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

type sqlRecorder struct {
	mu  sync.Mutex
	sql []string
}

func (r *sqlRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	r.sql = append(r.sql, data.SQL)
	r.mu.Unlock()
	return ctx
}

func (*sqlRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *sqlRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.sql
	r.sql = nil
	return out
}

type candidateSink struct {
	mu  sync.Mutex
	got []accesssignal.Refusal
}

func (s *candidateSink) AccessRefused(r accesssignal.Refusal) {
	s.mu.Lock()
	s.got = append(s.got, r)
	s.mu.Unlock()
}

func TestAForeignConversationAnswers404AndHandsACandidateToTheDrain(t *testing.T) {
	base := newChatAuthorityPool(t)
	recorder := &sqlRecorder{}
	cfg := base.Config().Copy()
	cfg.ConnConfig.Tracer = recorder
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	router := chatAuthorityRouter(pool)
	foreign := uuid.NewString()

	serve := func(sink accesssignal.Sink) (*httptest.ResponseRecorder, []string) {
		req := httptest.NewRequest(http.MethodGet, "/00000000-0000-0000-0000-000000000001/conversations/"+foreign, nil)
		ctx := chatActor("00000000-0000-0000-0000-000000000009") // a member (admin) of project 1
		if sink != nil {
			ctx = accesssignal.WithSink(ctx, sink)
		}
		rec := httptest.NewRecorder()
		recorder.take()
		router.ServeHTTP(rec, req.WithContext(ctx))
		return rec, recorder.take()
	}

	plain, plainSQL := serve(nil)
	sink := &candidateSink{}
	rec, sinkSQL := serve(sink)
	if rec.Code != http.StatusNotFound || plain.Code != http.StatusNotFound || !bytes.Equal(rec.Body.Bytes(), plain.Body.Bytes()) {
		t.Fatalf("status %d %q vs %d %q: the 404 must not change", rec.Code, rec.Body, plain.Code, plain.Body)
	}
	if len(sinkSQL) != len(plainSQL) {
		t.Fatalf("the handler ran %d queries with a sink and %d without", len(sinkSQL), len(plainSQL))
	}
	for n := range sinkSQL {
		if sinkSQL[n] != plainSQL[n] {
			t.Fatalf("query %d differs with a sink:\n%s\nvs\n%s", n, sinkSQL[n], plainSQL[n])
		}
		if strings.Contains(sinkSQL[n], "run_step_heads") || strings.Contains(sinkSQL[n], "elitea_storage") {
			t.Fatalf("the handler looked the owner up: %s", sinkSQL[n])
		}
	}
	if len(sink.got) != 1 {
		t.Fatalf("candidates = %+v, want one", sink.got)
	}
	c := sink.got[0]
	if c.Kind != accesssignal.KindCrossTenant || c.Check != accesssignal.CheckEntityOwner || c.ProjectID != objectids.ProjectIDFromTestNumber(1) || c.UserGUID != objectids.UserIDFromTestNumber(9) ||
		c.EntityKind != accesssignal.EntityConversation || c.EntityID != foreign || c.Reason != "foreign_entity" {
		t.Fatalf("candidate %+v", c)
	}

	// A numeric id names no conversation across projects: no candidate.
	numeric := &candidateSink{}
	req := httptest.NewRequest(http.MethodGet, "/00000000-0000-0000-0000-000000000001/conversations/424242", nil)
	router.ServeHTTP(httptest.NewRecorder(), req.WithContext(accesssignal.WithSink(chatActor("00000000-0000-0000-0000-000000000009"), numeric)))
	if len(numeric.got) != 0 {
		t.Fatalf("a numeric id raised %+v", numeric.got)
	}
}
