package securitysignal

// access.cross_tenant against a real PostgreSQL (ADR-0058 E2.6b, #2656): the
// buffer's drain checks each candidate before ingest. A conversation or an
// attachment of exactly one other project the caller is not a member of
// lands in that project's partition, with the actor as a surrogate; an id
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

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
)

const (
	crossCaller   = 5101 // a member of project 51 only
	crossProjectA = 51
	crossProjectB = 52
	crossProjectC = 53
)

func seedCrossTenant(t *testing.T, pool *pgxpool.Pool) (inB, inBoth, inA string) {
	t.Helper()
	inB, inBoth, inA = uuid.NewString(), uuid.NewString(), uuid.NewString()
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO centry.project (id, name, owner_id) VALUES (51, 'a', 1), (52, 'b', 1), (53, 'c', 1) ON CONFLICT DO NOTHING`,
		`INSERT INTO auth_core__user (id, email) VALUES (5101, NULL) ON CONFLICT DO NOTHING`,
		`INSERT INTO auth_core__project_role (id, project_id, name) VALUES (5100, 51, 'member') ON CONFLICT DO NOTHING`,
		`INSERT INTO auth_core__project_user_role (project_id, user_id, role_id) VALUES (51, 5101, 5100)`,
		`INSERT INTO elitea_runtime.run_step_heads (run_id, project_id, conversation_uuid) VALUES
  ('r-b', 52, $1::uuid), ('r-both-1', 52, $2::uuid), ('r-both-2', 53, $2::uuid), ('r-a', 51, $3::uuid)`,
		`INSERT INTO elitea_storage.buckets (project_id, name) VALUES (52, 'attachments')`,
		`INSERT INTO elitea_storage.objects (bucket_id, key, byte_length)
  SELECT id, $1 || '/report.pdf', 1 FROM elitea_storage.buckets WHERE project_id = 52`,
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
	r.Kind, r.UserID = accesssignal.KindCrossTenant, crossCaller
	if r.ProjectID == 0 {
		r.ProjectID = crossProjectA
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
	entity := func(kind, id, key string) accesssignal.Refusal {
		return accesssignal.Refusal{Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: kind, EntityID: id, EntityKey: key}
	}
	project := func(check accesssignal.Check, id int64) accesssignal.Refusal {
		return accesssignal.Refusal{Check: check, ProjectID: id, Reason: "selector_not_entitled"}
	}
	cases := []struct {
		name      string
		refusal   accesssignal.Refusal
		partition string // "" means no signal
	}{
		{"conversation of another project", entity(accesssignal.EntityConversation, inB, ""), "52"},
		{"attachment of another project", entity(accesssignal.EntityAttachment, inB, inB+"/report.pdf"), "52"},
		{"attachment key the owner does not hold", entity(accesssignal.EntityAttachment, inB, inB+"/other.pdf"), ""},
		{"conversation that exists nowhere", entity(accesssignal.EntityConversation, nowhere, ""), ""},
		{"conversation in two projects", entity(accesssignal.EntityConversation, inBoth, ""), ""},
		{"conversation of the path's own project", entity(accesssignal.EntityConversation, inA, ""), ""},
		{"selector naming a project of a stranger", project(accesssignal.CheckProjectNonMember, crossProjectC), "53"},
		{"selector naming the caller's project", project(accesssignal.CheckProjectNonMember, crossProjectA), ""},
		{"selector naming no project", project(accesssignal.CheckProjectNonMember, 999999), ""},
		{"binding conflict with an existing project", project(accesssignal.CheckProjectExists, crossProjectA), "51"},
		{"binding conflict with no project", project(accesssignal.CheckProjectExists, 999998), ""},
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
			if c.Actor.Type != "user" || c.Actor.ID == "" || c.Actor.ID == strconv.Itoa(crossCaller) {
				t.Fatalf("actor %+v: the row must name a surrogate, never the user id", c.Actor)
			}
			if strings.Contains(string(row.Canonical), "report.pdf") {
				t.Fatal("the stored signal holds the file name the caller chose")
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
	sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserID: crossCaller, ProjectID: crossProjectA,
		Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: accesssignal.EntityConversation, EntityID: inB})
	sink.AccessRefused(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserID: crossCaller, ProjectID: crossProjectA,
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
	if len(partitions) != 1 || partitions[0] != "52" {
		t.Fatalf("partitions = %v, want one signal in 52", partitions)
	}
}
