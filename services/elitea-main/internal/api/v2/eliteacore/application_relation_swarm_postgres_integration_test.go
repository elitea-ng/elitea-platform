package eliteacore_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

// Issue 3425: a child version with Swarm Mode on runs only in direct chat, so
// attaching it as a tool is refused with a named 400 and writes nothing. The
// + Agent menu shows such an agent disabled; this keeps an API caller from
// attaching it anyway.
func TestApplicationRelationRefusesAChildWithSwarmModeOn(t *testing.T) {
	pool := newPublishCopyPool(t)
	fixture := seedRelationFixture(t, pool)
	router := relationRouter(eliteacore.NewHandler(pool))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"internal_tools": ["planner", "swarm"]}'::jsonb WHERE id = $1`,
		fixture.childVersionID); err != nil {
		t.Fatalf("turn Swarm Mode on for the child: %v", err)
	}

	recorder := relationDo(t, router, fixture, map[string]any{
		"application_id": fixture.parentAppID,
		"version_id":     fixture.parentVersionID,
		"has_relation":   true,
	})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("attach of a swarm child: status = %d, want 400; body = %s", recorder.Code, recorder.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body %s: %v", recorder.Body.String(), err)
	}
	if body["code"] != string(faults.AgentSwarmToolRefused) {
		t.Fatalf("code = %v, want %s", body["code"], faults.AgentSwarmToolRefused)
	}
	if mappings, _ := countRelationRows(t, pool, fixture.parentVersionID); mappings != 0 {
		t.Fatalf("the refused attach wrote %d mappings, want 0", mappings)
	}

	// The same child with Swarm Mode off attaches.
	if _, err := pool.Exec(ctx, `UPDATE p_00000000000000000000000000000001.application_versions SET meta = '{"internal_tools": ["planner"]}'::jsonb WHERE id = $1`,
		fixture.childVersionID); err != nil {
		t.Fatalf("turn Swarm Mode off for the child: %v", err)
	}
	if recorder := relationDo(t, router, fixture, map[string]any{
		"application_id": fixture.parentAppID,
		"version_id":     fixture.parentVersionID,
		"has_relation":   true,
	}); recorder.Code != http.StatusCreated {
		t.Fatalf("attach without Swarm Mode: status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
}
