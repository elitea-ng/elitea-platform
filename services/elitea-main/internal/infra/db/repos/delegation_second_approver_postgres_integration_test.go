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

	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

func secondApproverSetting(t *testing.T, pool *pgxpool.Pool, on bool) {
	t.Helper()
	value := "false"
	if on {
		value = "true"
	}
	if _, err := pool.Exec(t.Context(), `
ALTER TABLE centry.project ADD COLUMN IF NOT EXISTS name text;
CREATE TABLE IF NOT EXISTS centry.platform_config (
    section VARCHAR(64) NOT NULL, key VARCHAR(128) NOT NULL, value JSONB NOT NULL,
    updated_at TIMESTAMP NOT NULL DEFAULT now(), updated_by VARCHAR(255), PRIMARY KEY (section, key));
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('delegation', 'require_second_approver', '`+value+`'::jsonb, now() AT TIME ZONE 'UTC')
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

func proposeFor(t *testing.T, ctx context.Context, store *DelegationGrants, caller int64) dg.Grant {
	t.Helper()
	grant, err := store.Propose(ctx, ProposeInput{
		ProjectID: 1, Edge: dg.Edge{CallerEntityID: caller, CalleeEntityID: 1, Kind: dg.EdgeSubAgent}, CalleeVersionID: 5,
		Requested: gitSet(), Origin: dg.OriginAttach, ProposedBy: grantUser(7),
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
	grant := proposeFor(t, ctx, store, 2)
	if grant.SecondApproverRequired {
		t.Fatalf("a grant proposed with the setting off is not stamped: %+v", grant)
	}
	approved, err := store.Approve(ctx, 1, grant.ID, 7, nil, secondApproverAccess())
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

	grant := proposeFor(t, ctx, store, 2)
	if !grant.SecondApproverRequired {
		t.Fatalf("a grant proposed with the setting on is stamped: %+v", grant)
	}
	if _, err := store.Approve(ctx, 1, grant.ID, 7, nil, access); !errors.Is(err, dg.ErrSecondApproverRequired) || !errors.Is(err, dg.ErrSelfApproval) {
		t.Fatalf("the proposer's approval: %v", err)
	}
	if got, _ := store.Get(ctx, 1, grant.ID); got.State != dg.StatePending {
		t.Fatalf("a refused approval must not approve: %+v", got)
	}
	// The table refuses the same write past the code.
	_, err := pool.Exec(ctx, `UPDATE p_1.delegation_grants SET state = 'approved', approved_by = 7, approved_at = now() WHERE id = $1`, grant.ID)
	if err == nil {
		t.Fatal("the table must refuse a stamped grant approved by its proposer")
	}
	if mapped := mapDelegationGrantError(err); !errors.Is(mapped, dg.ErrSecondApproverRequired) {
		t.Fatalf("the CHECK maps to %v (raw %v)", mapped, err)
	}
	approved, err := store.Approve(ctx, 1, grant.ID, 8, nil, access)
	if err != nil || approved.State != dg.StateApproved || !approved.SecondApproverRequired {
		t.Fatalf("a second person approves: %+v %v", approved, err)
	}

	// The stamp outlives the setting: lowering it never relaxes a grant.
	stale, changed, err := store.MarkStale(ctx, 1, approved.ID, "a-new-digest")
	if err != nil || !changed {
		t.Fatalf("stale: %+v %v %v", stale, changed, err)
	}
	secondApproverSetting(t, pool, false)
	if _, err := store.Reapprove(ctx, ReapproveInput{
		ProjectID: 1, GrantID: stale.ID, CalleeVersionID: 6, Requested: gitSet(), Access: access, Origin: dg.OriginAttach,
		ProposedBy: grantUser(7), ApprovedBy: 7,
	}); !errors.Is(err, dg.ErrSecondApproverRequired) {
		t.Fatalf("re-approval by the proposer after the setting went off: %v", err)
	}
	fresh, err := store.Reapprove(ctx, ReapproveInput{
		ProjectID: 1, GrantID: stale.ID, CalleeVersionID: 6, Requested: gitSet(), Access: access, Origin: dg.OriginAttach,
		ProposedBy: grantUser(7), ApprovedBy: 8,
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
		ProjectID: 1, Edge: dg.Edge{CallerEntityID: 4, CalleeEntityID: 1, Kind: dg.EdgeSubAgent}, CalleeVersionID: 5,
		Requested: gitSet(), Origin: dg.OriginMigration,
	})
	if err != nil {
		t.Fatal(err)
	}
	if approved, err := store.Approve(ctx, 1, grant.ID, 9, nil, secondApproverAccess()); err != nil || approved.State != dg.StateApproved {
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
UPDATE centry.project SET name = 'project_user_7' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	secondApproverSetting(t, pool, true)
	grant := proposeFor(t, ctx, store, 2)
	if grant.SecondApproverRequired {
		t.Fatalf("a personal project grant is not stamped: %+v", grant)
	}
	if _, err := store.Approve(ctx, 1, grant.ID, 7, nil, secondApproverAccess()); err != nil {
		t.Fatalf("the owner approves in a personal project: %v", err)
	}
	required, err := store.SecondApproverRequired(ctx, 1)
	if err != nil || required {
		t.Fatalf("the read of the rule for a personal project: %v %v", required, err)
	}
}
