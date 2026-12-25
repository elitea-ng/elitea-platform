package repos

// The require_second_approver rule of delegation grants (ADR-0039 Amendment 2,
// A2.9; issue 4134) against a REAL migrated database. It SKIPS without
// ELITEA_TEST_DATABASE_URL.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

func secondApproverSetting(t *testing.T, pool *pgxpool.Pool, on bool) {
	t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	if _, err := pool.Exec(t.Context(), tq(`
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS name text;
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS owner_id uuid;
ALTER TABLE p_00000000000000000000000000000001.application_versions ADD COLUMN IF NOT EXISTS application_id uuid;
ALTER TABLE p_00000000000000000000000000000001.application_versions ADD COLUMN IF NOT EXISTS author_id uuid;
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key));
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('delegation', 'require_second_approver', '`)+value+`'::jsonb, now() AT TIME ZONE 'UTC')
ON CONFLICT (section, key) DO UPDATE SET value = EXCLUDED.value`); err != nil {
		t.Fatal(err)
	}
}

func secondApproverAccess() holdsAccess {
	return holdsAccess{
		toolkits:    map[string]bool{"toolkit:11": true, "toolkit:12": true},
		credentials: map[string]bool{"ref-git": true},
	}
}

func proposeFor(t *testing.T, ctx context.Context, store *DelegationGrants, caller objectids.ApplicationID) dg.Grant {
	t.Helper()
	grant, err := store.Propose(ctx, ProposeInput{
		ProjectID: pn(1), Edge: dg.Edge{CallerEntityID: caller, CalleeEntityID: na(1), Kind: dg.EdgeSubAgent}, CalleeVersionID: nv(5),
		Requested: gitSet(), Origin: dg.OriginAttach, ProposedBy: grantUser(objectids.UserIDFromTestNumber(7)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return grant
}

// With the setting off nothing changes: the proposer approves their own grant.
func TestDelegationSecondApproverOffChangesNothing(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	secondApproverSetting(t, pool, false)
	grant := proposeFor(t, ctx, store, na(2))
	if grant.SecondApproverRequired {
		t.Fatalf("a grant proposed with the setting off is not stamped: %+v", grant)
	}
	approved, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(7), nil, secondApproverAccess())
	if err != nil || approved.State != dg.StateApproved {
		t.Fatalf("the proposer approves with the setting off: %+v %v", approved, err)
	}
}

// With the setting on the server refuses the proposer, on the direct approval
// and on the re-approval of a stale grant, and a second person approves.
func TestDelegationSecondApproverOnRefusesTheProposerOnEveryApprovalPath(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	access := secondApproverAccess()
	secondApproverSetting(t, pool, true)

	grant := proposeFor(t, ctx, store, na(2))
	if !grant.SecondApproverRequired {
		t.Fatalf("a grant proposed with the setting on is stamped: %+v", grant)
	}
	if _, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(7), nil, access); !errors.Is(err, dg.ErrSecondApproverRequired) || !errors.Is(err, dg.ErrSelfApproval) {
		t.Fatalf("the proposer's approval: %v", err)
	}
	if got, _ := store.Get(ctx, pn(1), grant.ID); got.State != dg.StatePending {
		t.Fatalf("a refused approval must not approve: %+v", got)
	}
	// The table refuses the same write past the code.
	_, err := pool.Exec(ctx, tq(`UPDATE p_00000000000000000000000000000001.delegation_grants SET state = 'approved', approved_by = '00000000-0000-0000-0000-000000000007', approved_at = now() WHERE id = $1`), grant.ID)
	if err == nil {
		t.Fatal("the table must refuse a stamped grant approved by its proposer")
	}
	if mapped := mapDelegationGrantError(err); !errors.Is(mapped, dg.ErrSecondApproverRequired) {
		t.Fatalf("the CHECK maps to %v (raw %v)", mapped, err)
	}
	approved, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(8), nil, access)
	if err != nil || approved.State != dg.StateApproved || !approved.SecondApproverRequired {
		t.Fatalf("a second person approves: %+v %v", approved, err)
	}

	// The stamp outlives the setting: lowering it never relaxes a grant.
	stale, changed, err := store.MarkStale(ctx, pn(1), approved.ID, "a-new-digest")
	if err != nil || !changed {
		t.Fatalf("stale: %+v %v %v", stale, changed, err)
	}
	secondApproverSetting(t, pool, false)
	if _, err := store.Reapprove(ctx, ReapproveInput{
		ProjectID: pn(1), GrantID: stale.ID, CalleeVersionID: nv(6), Requested: gitSet(), Access: access, Origin: dg.OriginAttach,
		ProposedBy: grantUser(objectids.UserIDFromTestNumber(7)), ApprovedBy: objectids.UserIDFromTestNumber(7),
	}); !errors.Is(err, dg.ErrSecondApproverRequired) {
		t.Fatalf("re-approval by the proposer after the setting went off: %v", err)
	}
	fresh, err := store.Reapprove(ctx, ReapproveInput{
		ProjectID: pn(1), GrantID: stale.ID, CalleeVersionID: nv(6), Requested: gitSet(), Access: access, Origin: dg.OriginAttach,
		ProposedBy: grantUser(objectids.UserIDFromTestNumber(7)), ApprovedBy: objectids.UserIDFromTestNumber(8),
	})
	if err != nil || fresh.State != dg.StateApproved || !fresh.SecondApproverRequired {
		t.Fatalf("re-approval by a second person keeps the stamp: %+v %v", fresh, err)
	}
}

// A grant that records no proposer is not made unapprovable.
func TestDelegationSecondApproverWithNoProposerOnRecord(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	secondApproverSetting(t, pool, true)
	grant, err := store.Propose(ctx, ProposeInput{
		ProjectID: pn(1), Edge: dg.Edge{CallerEntityID: na(4), CalleeEntityID: na(1), Kind: dg.EdgeSubAgent}, CalleeVersionID: nv(5),
		Requested: gitSet(), Origin: dg.OriginMigration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if approved, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(9), nil, secondApproverAccess()); err != nil || approved.State != dg.StateApproved {
		t.Fatalf("approval of a grant with no proposer: %+v %v", approved, err)
	}
}

// A personal project is exempt: one person owns it, so a second approver
// could never exist.
func TestDelegationSecondApproverPersonalProjectIsExempt(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS name text;
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS owner_id uuid;
UPDATE centry.project SET name = 'project_user_00000000-0000-0000-0000-000000000007', owner_id = '00000000-0000-0000-0000-000000000007' WHERE id = '00000000-0000-0000-0000-000000000001'`); err != nil {
		t.Fatal(err)
	}
	secondApproverSetting(t, pool, true)
	grant := proposeFor(t, ctx, store, na(2))
	if grant.SecondApproverRequired {
		t.Fatalf("a personal project grant is not stamped: %+v", grant)
	}
	if _, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(7), nil, secondApproverAccess()); err != nil {
		t.Fatalf("the owner approves in a personal project: %v", err)
	}
	required, err := store.SecondApproverRequired(ctx, pn(1))
	if err != nil || required {
		t.Fatalf("the read of the rule for a personal project: %v %v", required, err)
	}
}

// A project that is only NAMED like a personal one is not exempt: an
// administrator can create a project with any name, and it has many members.
func TestDelegationSecondApproverNameAloneDoesNotMakeAProjectPersonal(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS name text;
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS owner_id uuid;
UPDATE centry.project SET name = 'project_user_7_team', owner_id = '00000000-0000-0000-0000-000000000007' WHERE id = '00000000-0000-0000-0000-000000000001'`); err != nil {
		t.Fatal(err)
	}
	secondApproverSetting(t, pool, true)
	grant := proposeFor(t, ctx, store, na(2))
	if !grant.SecondApproverRequired {
		t.Fatalf("a project that only starts with the personal prefix needs a second approver: %+v", grant)
	}
	// The exact name of ANOTHER user's personal project is not this owner's either.
	if _, err := pool.Exec(ctx, `UPDATE centry.project SET name = 'project_user_00000000-0000-0000-0000-000000000008' WHERE id = '00000000-0000-0000-0000-000000000001'`); err != nil {
		t.Fatal(err)
	}
	if required, err := store.SecondApproverRequired(ctx, pn(1)); err != nil || !required {
		t.Fatalf("a project named for a user it is not owned by: %v %v", required, err)
	}
}

// A read of the last author that FAILS refuses the approval: it is not "nobody
// on record". Without the fix the proposer-less grant was approved by anyone.
func TestDelegationSecondApproverFailedAuthorReadRefuses(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	secondApproverSetting(t, pool, true)
	grant, err := store.Propose(ctx, ProposeInput{
		ProjectID: pn(1), Edge: dg.Edge{CallerEntityID: na(5), CalleeEntityID: na(1), Kind: dg.EdgeSubAgent}, CalleeVersionID: nv(5),
		Requested: gitSet(), Origin: dg.OriginMigration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, tq(`ALTER TABLE p_00000000000000000000000000000001.application_versions RENAME TO application_versions_gone`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(9), nil, secondApproverAccess()); err == nil {
		t.Fatal("an approval whose last author could not be read must be refused")
	}
	if got, _ := store.Get(ctx, pn(1), grant.ID); got.State != dg.StatePending {
		t.Fatalf("a refused approval must not approve: %+v", got)
	}
	// Nobody on record (the table reads fine and holds no author) still approves.
	if _, err := pool.Exec(ctx, tq(`ALTER TABLE p_00000000000000000000000000000001.application_versions_gone RENAME TO application_versions`)); err != nil {
		t.Fatal(err)
	}
	if approved, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(9), nil, secondApproverAccess()); err != nil || approved.State != dg.StateApproved {
		t.Fatalf("nobody on record: %+v %v", approved, err)
	}
}

// The reads of the rule run on the approval's own transaction: a pool of ONE
// connection must not wait for a second one while the approval holds the first.
func TestDelegationSecondApproverReadsOnTheApprovalsTransaction(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	secondApproverSetting(t, pool, true)
	config := pool.Config().Copy()
	config.MaxConns, config.MinConns = 1, 0
	single, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer single.Close()
	store := newDelegationGrantStore(t, single)
	grant, err := store.Propose(ctx, ProposeInput{
		ProjectID: pn(1), Edge: dg.Edge{CallerEntityID: na(6), CalleeEntityID: na(1), Kind: dg.EdgeSubAgent}, CalleeVersionID: nv(5),
		Requested: gitSet(), Origin: dg.OriginAttach, ProposedBy: grantUser(objectids.UserIDFromTestNumber(7)),
	})
	if err != nil {
		t.Fatalf("propose on a one-connection pool: %v", err)
	}
	if _, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(8), nil, secondApproverAccess()); err != nil {
		t.Fatalf("approve on a one-connection pool: %v", err)
	}
}

// A grant that was not stamped when it was proposed (the setting went on
// later) is also compared with the last author of its calling agent.
func TestDelegationSecondApproverUnstampedGrantComparesTheLastAuthor(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	store := newDelegationGrantStore(t, pool)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	secondApproverSetting(t, pool, false)
	if _, err := pool.Exec(ctx, `INSERT INTO p_00000000000000000000000000000001.applications (id, name, owner_id, created_at, updated_at)
VALUES ('00000000-0000-0000-0000-000000000002', 'Caller', '00000000-0000-0000-0000-000000000001', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, tq(`INSERT INTO p_00000000000000000000000000000001.application_versions (application_id, name, author_id, created_at) VALUES ('00000000-0000-0000-0000-000000000002', 'v', '00000000-0000-0000-0000-000000000012', now() AT TIME ZONE 'UTC')`)); err != nil {
		t.Fatal(err)
	}
	grant := proposeFor(t, ctx, store, na(2))
	secondApproverSetting(t, pool, true)
	if _, err := store.Approve(ctx, pn(1), grant.ID, objectids.UserIDFromTestNumber(12), nil, secondApproverAccess()); !errors.Is(err, dg.ErrSecondApproverRequired) {
		t.Fatalf("the last author of the caller approving a grant that needs a second approver: %v", err)
	}
}
