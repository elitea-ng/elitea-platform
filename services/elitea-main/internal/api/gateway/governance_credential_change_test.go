package gateway

// A committed governance write is announced as a models change (issue
// #3501): a routing rule decides which provider credentials a model-scoped
// call may use, so the LLM gateway drops the entries it cached for a model
// scope. A write that does not commit announces nothing.

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type modelChanges struct{ owners []int64 }

func (*modelChanges) RowChanged(context.Context, objectids.ProjectID, string) {}

func (*modelChanges) VaultChanged(context.Context, objectids.ProjectID) {}

func (m *modelChanges) ModelsChanged(_ context.Context, owner objectids.ProjectID) {
	m.owners = append(m.owners, owner.Int64())
}

func TestGovernanceWritesAnnounceAModelsChange(t *testing.T) {
	rule := `{"type":"routing_rule","name":"r","data":{"cel":"provider == \"openai\"","targets":[{"provider":"openai","model":"gpt-4o","weight":1.0}]}}`
	for _, tc := range []struct {
		name, method, target, body string
		q                          *fakeQuerier
		status                     int
		announced                  int
	}{
		{"create", http.MethodPost, "/governance", rule,
			&fakeQuerier{rowResult: okRow("x", "routing_rule", "r", nil, true)}, http.StatusOK, 1},
		{"update", http.MethodPut, "/governance/id9", rule,
			&fakeQuerier{rowResult: okRow("id9", "routing_rule", "r", nil, true)}, http.StatusOK, 1},
		{"delete", http.MethodDelete, "/governance/id1", "",
			&fakeQuerier{execTag: pgconn.NewCommandTag("DELETE 1")}, http.StatusNoContent, 1},
		{"update of no row", http.MethodPut, "/governance/missing", rule,
			&fakeQuerier{rowResult: &fakeRow{scanErr: pgx.ErrNoRows}}, http.StatusNotFound, 0},
		{"delete of no row", http.MethodDelete, "/governance/missing", "",
			&fakeQuerier{execTag: pgconn.NewCommandTag("DELETE 0")}, http.StatusNotFound, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			changes := &modelChanges{}
			h := NewGovernanceHandler(tc.q, WithGovernanceCredentialChanges(changes, 5))
			if rr := doJSON(h, tc.method, tc.target, tc.body); rr.Code != tc.status {
				t.Fatalf("status = %d, want %d; body=%s", rr.Code, tc.status, rr.Body.String())
			}
			if len(changes.owners) != tc.announced || (tc.announced == 1 && changes.owners[0] != 5) {
				t.Fatalf("announced %v, want %d models change(s) of project 5", changes.owners, tc.announced)
			}
		})
	}
	// No public project id names project 1.
	changes := &modelChanges{}
	h := NewGovernanceHandler(&fakeQuerier{execTag: pgconn.NewCommandTag("DELETE 1")}, WithGovernanceCredentialChanges(changes, 0))
	doJSON(h, http.MethodDelete, "/governance/id1", "")
	if len(changes.owners) != 1 || changes.owners[0] != 1 {
		t.Fatalf("announced %v, want project 1", changes.owners)
	}
}
