package securitysignal

// access.cross_tenant against a real PostgreSQL (ADR-0058 E2.6b, #2656): the
// buffer's drain checks each candidate before ingest. A conversation of
// exactly one other project the caller is not a member of
// lands in that project's partition, with the actor as a surrogate (the
// same seed runs in each test's own database, newLedgerPool); an id
// that exists nowhere, in two projects, in the path's own project, or in a
// project the caller belongs to produces nothing; a project asked for that
// does not exist produces nothing. Runs when ELITEA_TEST_DATABASE_URL is
// set.

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

const (
	crossProjectA = 51
	crossProjectB = 52
	crossProjectC = 53
)

var crossCaller = objectids.UserIDFromTestNumber(5101)

// crossGUID is the GUID of a project of this file's tests.
func crossGUID(n int) string { return objectids.ProjectIDFromTestNumber(uint64(n)).String() }

func seedCrossTenant(t *testing.T, pool *pgxpool.Pool) (inB, inBoth, inA string) {
	t.Helper()
	inB, inBoth, inA = uuid.NewString(), uuid.NewString(), uuid.NewString()
	ctx := context.Background()
	pa, pb, pc := crossGUID(crossProjectA), crossGUID(crossProjectB), crossGUID(crossProjectC)
	db := dbtest.On(pool)
	for _, n := range []int{crossProjectA, crossProjectB, crossProjectC} {
		db.CreateProject(t, objectids.ProjectIDFromTestNumber(uint64(n)), "cross")
	}
	for _, q := range []string{
		`INSERT INTO auth_core__user (id, email) VALUES ('00000000-0000-0000-0000-000000005101', NULL) ON CONFLICT DO NOTHING`,
		`INSERT INTO auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000005100', '` + pa + `', 'member') ON CONFLICT DO NOTHING`,
		`INSERT INTO auth_core__project_user_role (project_id, user_id, role_id) SELECT '` + pa + `', '00000000-0000-0000-0000-000000005101', '00000000-0000-0000-0000-000000005100' WHERE NOT EXISTS (SELECT 1 FROM auth_core__project_user_role WHERE project_id = '` + pa + `' AND user_id = '00000000-0000-0000-0000-000000005101')`,
		`INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, conversation_uuid) VALUES
  ('r-b', '` + pb + `', $1::uuid), ('r-both-1', '` + pb + `', $2::uuid), ('r-both-2', '` + pc + `', $2::uuid), ('r-a', '` + pa + `', $3::uuid) ON CONFLICT DO NOTHING`,
	} {
		var args []any
		for n, v := range []string{inB, inBoth, inA} {
			if strings.Contains(q, "$"+strconv.Itoa(n+1)) {
				args = append(args, v)
			}
		}
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return inB, inBoth, inA
}

func crossCandidate(t *testing.T, r accesssignal.Refusal) Input {
	t.Helper()
	r.Kind, r.UserGUID = accesssignal.KindCrossTenant, crossCaller
	if r.ProjectID == objectids.ProjectIDFromTestNumber(uint64(0)) {
		r.ProjectID = objectids.ProjectIDFromTestNumber(uint64(crossProjectA))
	}
	in, ok := DeriveAccessRefusalSignal(r)
	if !ok {
		t.Fatalf("candidate %+v not derived", r)
	}
	return in
}

func TestCrossTenantCandidatesAreCheckedBeforeIngest(t *testing.T) {
	pool := newLedgerPool(t, 4)
	inB, inBoth, inA := seedCrossTenant(t, pool)
	ing := newTestIngester()
	nowhere := uuid.NewString()
	entity := func(kind, id, _ string) accesssignal.Refusal {
		return accesssignal.Refusal{Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: kind, EntityID: id}
	}
	project := func(check accesssignal.Check, id int64) accesssignal.Refusal {
		return accesssignal.Refusal{Check: check, ProjectID: objectids.ProjectIDFromTestNumber(uint64(id)), Reason: "selector_not_entitled"}
	}
	cases := []struct {
		name      string
		refusal   accesssignal.Refusal
		partition string // "" means no signal
	}{
		{"conversation of another project", entity(accesssignal.EntityConversation, inB, ""), crossGUID(crossProjectB)},
		{"conversation that exists nowhere", entity(accesssignal.EntityConversation, nowhere, ""), ""},
		{"conversation in two projects", entity(accesssignal.EntityConversation, inBoth, ""), ""},
		{"conversation of the path's own project", entity(accesssignal.EntityConversation, inA, ""), ""},
		{"selector naming a project of a stranger", project(accesssignal.CheckProjectNonMember, crossProjectC), crossGUID(crossProjectC)},
		{"selector naming the caller's project", project(accesssignal.CheckProjectNonMember, crossProjectA), ""},
		{"selector naming no project", project(accesssignal.CheckProjectNonMember, 999999), ""},
		{"binding conflict with a project of a stranger", project(accesssignal.CheckProjectNonMember, crossProjectC), crossGUID(crossProjectC)},
		{"binding conflict with the caller's own project", project(accesssignal.CheckProjectNonMember, crossProjectA), ""},
		{"binding conflict with no project", project(accesssignal.CheckProjectNonMember, 999998), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := crossCandidate(t, tc.refusal)
			kept, unchecked := resolveCrossTenant(context.Background(), pool, []Input{in})
			if unchecked != 0 {
				t.Fatalf("unchecked = %d", unchecked)
			}
			if tc.partition == "" {
				if len(kept) != 0 {
					t.Fatalf("kept %+v, want no signal", kept)
				}
				return
			}
			if len(kept) != 1 || kept[0].crossTenant != nil {
				t.Fatalf("kept %d, want one checked signal", len(kept))
			}
			row, _ := ingestOne(t, pool, ing, kept[0])
			c := canonicalOf(t, row)
			if row.Partition != tc.partition || c.Signal.Type != TypeCrossTenant || c.Signal.Severity != SeverityMedium {
				t.Fatalf("row %s %s %s, want partition %s", row.Partition, c.Signal.Type, c.Signal.Severity, tc.partition)
			}
			if c.Actor.Type != "user" || c.Actor.ID == "" || c.Actor.ID == crossCaller.String() {
				t.Fatalf("actor %+v: the row must name a surrogate, never the user id", c.Actor)
			}
		})
	}
}

// The buffer's drain makes the check: a candidate offered on the request
// path lands in the owner's partition, and a candidate that is not evidence
// leaves no row.
func TestTheBufferChecksCrossTenantCandidates(t *testing.T) {
	pool := newLedgerPool(t, 4)
	inB, _, _ := seedCrossTenant(t, pool)
	buf, err := NewBuffer(BufferConfig{Ingester: newTestIngester(), DB: pool})
	if err != nil {
		t.Fatal(err)
	}
	sink := AccessRefusalSignals{Buffer: buf}
	sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: crossCaller, ProjectID: objectids.ProjectIDFromTestNumber(uint64(crossProjectA)),
		Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: accesssignal.EntityConversation, EntityID: inB})
	sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: crossCaller, ProjectID: objectids.ProjectIDFromTestNumber(uint64(crossProjectA)),
		Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: accesssignal.EntityConversation, EntityID: uuid.NewString()})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := buf.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	var partitions []string
	rows, err := pool.Query(ctx, `SELECT partition FROM elitea_runtime.security_signals WHERE signal_type = $1`, TypeCrossTenant)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		partitions = append(partitions, p)
	}
	if len(partitions) != 1 || partitions[0] != crossGUID(crossProjectB) {
		t.Fatalf("partitions = %v, want one signal in 52", partitions)
	}
}

// One failed check costs only its own candidate: the other candidates of the
// batch are still checked (each under its own savepoint) and the batch's
// other signals pass unchanged.
func TestAFailedCheckCostsOnlyItsCandidate(t *testing.T) {
	pool := newLedgerPool(t, 4)
	inB, _, _ := seedCrossTenant(t, pool)
	if _, err := pool.Exec(context.Background(), `ALTER TABLE elitea_runtime.run_step_heads RENAME TO run_step_heads_gone`); err != nil {
		t.Fatal(err)
	}
	plain := Input{Type: TypeAuthzDenied, ProjectID: objectids.ProjectIDFromTestNumber(uint64(4))}
	conversation := crossCandidate(t, accesssignal.Refusal{Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity",
		EntityKind: accesssignal.EntityConversation, EntityID: inB})
	selector := crossCandidate(t, accesssignal.Refusal{Check: accesssignal.CheckProjectNonMember, ProjectID: objectids.ProjectIDFromTestNumber(uint64(crossProjectC)), Reason: "selector_not_entitled"})
	batch := []Input{conversation, plain, selector}
	kept, unchecked := resolveCrossTenant(context.Background(), pool, batch)
	if unchecked != 1 || len(kept) != 2 || kept[0].Type != TypeAuthzDenied || kept[1].ProjectID != objectids.ProjectIDFromTestNumber(uint64(crossProjectC)) {
		t.Fatalf("kept %+v unchecked %d, want the plain signal and the selector", kept, unchecked)
	}
	if batch[0].crossTenant == nil || batch[2].crossTenant == nil {
		t.Fatal("the caller's batch was changed")
	}
}
