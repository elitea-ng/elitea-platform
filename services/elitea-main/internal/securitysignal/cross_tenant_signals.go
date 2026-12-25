package securitysignal

// access.cross_tenant (ADR-0058 decision 3, E2.6b #2656): a request that
// reached into a project outside the caller's reach. The platform hides it
// (a foreign entity is answered 404, a non-member 403, a selector the caller
// may not use is ignored); the refusal is still an event, and its partition
// is the project that was reached.
//
// The refusing code adds no database read and no timing: it hands a
// candidate (accesssignal.Refusal with a Check) to the sink and answers at
// once. The buffer's drain, off the request path, makes the check before
// ingest (resolveCrossTenant):
//
//   - CheckNone: the refusing code knew the project exists and the caller
//     is not a member (the project access gate reads both in its query).
//   - CheckProjectExists, CheckProjectNonMember: the project asked for (a
//     selector header, a project a bound token does not name) must exist,
//     and for the latter the caller must not be a member. A project id that
//     exists nowhere is not a partition: no signal, so a caller cannot make
//     partitions out of arbitrary ids.
//   - CheckEntityOwner: the conversation uuid must exist in exactly one
//     project other than the path's (by the central run-step heads: a
//     conversation with no run is not found), and the
//     caller must not be a member of it. An id that exists nowhere (a stale
//     link, a deleted entity), or in two projects, is not evidence: no
//     signal.
//
// A candidate the check refuses is dropped silently: it is a decision, not a
// loss. Each candidate is checked under its own savepoint and within
// crossTenantCheckBudget for the whole batch, so one failed or slow check
// costs only the candidates it reaches, never the batch's other signals; a
// candidate whose check cannot run is dropped and counted with the ingest
// errors.
//
// Repeats are bounded before they reach the queue (Buffer.Offer,
// candidateRepeats): one candidate per (reason, caller, project, entity) per
// crossTenantRepeatWindow, the coalescing window, so a client that keeps a
// stale selector on every call costs one check a minute, not one per call,
// and cannot crowd the other signals of the authenticated budget out.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/projectaccess"
)

// TypeCrossTenant is the signal type.
const TypeCrossTenant = "access.cross_tenant"

// LabelEntity names the foreign entity of a cross-tenant refusal: its kind
// and its uuid ("entity:conversation:<uuid>"), never a name, so that the
// distinct entities a caller probed can be counted (E2.8, #2367).
const LabelEntity = "entity:"

// crossTenantCheck is a candidate's check, carried on the Input in memory.
type crossTenantCheck struct {
	check     accesssignal.Check
	userID    int64
	pathProj  objectids.ProjectID
	kind, key string
}

// crossTenantInput is the Input of a KindCrossTenant refusal, its partition
// left to the drain when the check needs the database.
func crossTenantInput(r accesssignal.Refusal) (Input, bool) {
	if r.UserID <= 0 || !r.ProjectID.Valid() {
		return Input{}, false
	}
	in := Input{Type: TypeCrossTenant}
	if r.Reason != "" {
		in.Labels = append(in.Labels, LabelReason+r.Reason)
	}
	switch r.Check {
	case accesssignal.CheckNone, accesssignal.CheckProjectExists, accesssignal.CheckProjectNonMember:
	case accesssignal.CheckEntityOwner:
		id, err := uuid.Parse(r.EntityID)
		if err != nil || r.EntityKind != accesssignal.EntityConversation {
			return Input{}, false
		}
		key := id.String()
		in.Labels = append(in.Labels, LabelEntity+r.EntityKind+":"+id.String())
		in.crossTenant = &crossTenantCheck{check: r.Check, userID: r.UserID, pathProj: r.ProjectID, kind: r.EntityKind, key: key}
		return in, true
	default:
		return Input{}, false
	}
	if r.Check != accesssignal.CheckNone {
		in.crossTenant = &crossTenantCheck{check: r.Check, userID: r.UserID, pathProj: r.ProjectID}
	}
	return in, true
}

// The owner lookups. Each answers at most two projects: two is already
// ambiguous.
const (
	// A conversation's project, from the central run-step heads (indexed by
	// conversation_uuid, migration 0205). A conversation with no run has no
	// head: it is not found, and its candidate is dropped.
	conversationOwnersSQL = `
SELECT DISTINCT project_id FROM elitea_runtime.run_step_heads
 WHERE conversation_uuid = $1::uuid AND project_id <> '00000000-0000-0000-0000-000000000000'::uuid
 LIMIT 2`
)

// projectStandingSQL answers whether $1 exists and whether user $2 may act
// in it (projectaccess, the project access gate's own definition).
var projectStandingSQL = "SELECT " + projectaccess.ProjectExists(1) + ", " + projectaccess.Membership(1, 2)

// errCrossTenantCheck reports a check that could not run.
var errCrossTenantCheck = errors.New("cross-tenant check failed")

// crossTenantCheckBudget bounds the checks of one batch, apart from the
// ingest transaction's time: a slow check cannot spend the flush's deadline.
const crossTenantCheckBudget = 2 * time.Second

// resolveCrossTenant makes each candidate's check and answers a new slice
// with refused candidates removed and kept ones placed in their partition,
// and how many candidates could not be checked (dropped too). Signals with
// no candidate pass unchanged. batch itself is not changed.
func resolveCrossTenant(ctx context.Context, db TxBeginner, batch []Input) ([]Input, int) {
	candidates := 0
	for _, in := range batch {
		if in.crossTenant != nil {
			candidates++
		}
	}
	if candidates == 0 {
		return batch, 0
	}
	ctx, cancel := context.WithTimeout(ctx, crossTenantCheckBudget)
	defer cancel()
	out := make([]Input, 0, len(batch))
	failed := 0
	tx, err := db.Begin(ctx)
	if err != nil {
		tx = nil
	} else {
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	}
	for _, in := range batch {
		if in.crossTenant == nil {
			out = append(out, in)
			continue
		}
		if tx == nil {
			failed++
			continue
		}
		project, ok, err := checkCrossTenantSavepoint(ctx, tx, in.crossTenant)
		switch {
		case err != nil:
			failed++
		case ok:
			in.ProjectID, in.crossTenant = project, nil
			out = append(out, in)
		}
	}
	return out, failed
}

// checkCrossTenantSavepoint runs one check under its own savepoint, so a
// failed statement does not abort the checks of the other candidates.
func checkCrossTenantSavepoint(ctx context.Context, tx pgx.Tx, c *crossTenantCheck) (objectids.ProjectID, bool, error) {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return objectids.ProjectID{}, false, fmt.Errorf("%w: savepoint: %w", errCrossTenantCheck, err)
	}
	project, ok, err := checkCrossTenant(ctx, sp, c)
	if err != nil {
		_ = sp.Rollback(ctx)
		return objectids.ProjectID{}, false, err
	}
	if err := sp.Commit(ctx); err != nil {
		return objectids.ProjectID{}, false, fmt.Errorf("%w: savepoint: %w", errCrossTenantCheck, err)
	}
	return project, ok, nil
}

// crossTenantRepeatWindow is how long a repeated candidate is suppressed:
// the coalescing window, which would fold its rows anyway.
const crossTenantRepeatWindow = 60 * time.Second

// maxCandidateRepeats bounds the remembered candidates; past it the oldest
// half is forgotten (a forgotten repeat costs one more check, never a loss).
const maxCandidateRepeats = 4096

// candidateRepeats remembers recent candidates by (reason, caller, project,
// entity). It holds ids and enumerations only, in memory.
type candidateRepeats struct {
	mu   sync.Mutex
	seen map[string]time.Time
	now  func() time.Time
}

func newCandidateRepeats() *candidateRepeats {
	return &candidateRepeats{seen: map[string]time.Time{}, now: time.Now}
}

// admit reports whether in should be offered: true for a signal that is not
// a candidate, and for a candidate not seen within the window.
func (r *candidateRepeats) admit(in Input) bool {
	c := in.crossTenant
	if c == nil || r == nil {
		return true
	}
	key := fmt.Sprintf("%d|%d|%s|%s|%v", c.check, c.userID, c.pathProj, c.key, in.Labels)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if at, ok := r.seen[key]; ok && now.Sub(at) < crossTenantRepeatWindow {
		return false
	}
	if len(r.seen) >= maxCandidateRepeats {
		for k, at := range r.seen {
			if now.Sub(at) >= crossTenantRepeatWindow || len(r.seen) > maxCandidateRepeats/2 {
				delete(r.seen, k)
			}
		}
	}
	r.seen[key] = now
	return true
}

// checkCrossTenant answers the partition of one candidate, and false when
// the candidate is not evidence.
func checkCrossTenant(ctx context.Context, tx pgx.Tx, c *crossTenantCheck) (objectids.ProjectID, bool, error) {
	project := c.pathProj
	nonMember := c.check == accesssignal.CheckProjectNonMember || c.check == accesssignal.CheckEntityOwner
	if c.check == accesssignal.CheckEntityOwner {
		rows, err := tx.Query(ctx, conversationOwnersSQL, c.key)
		if err != nil {
			return objectids.ProjectID{}, false, fmt.Errorf("%w: owner: %w", errCrossTenantCheck, err)
		}
		owners, err := pgx.CollectRows(rows, pgx.RowTo[objectids.ProjectID])
		if err != nil {
			return objectids.ProjectID{}, false, fmt.Errorf("%w: owner: %w", errCrossTenantCheck, err)
		}
		if len(owners) != 1 || owners[0] == c.pathProj {
			return objectids.ProjectID{}, false, nil
		}
		project = owners[0]
	}
	if !project.Valid() || c.userID > 1<<31-1 {
		return objectids.ProjectID{}, false, nil
	}
	var exists, member bool
	if err := tx.QueryRow(ctx, projectStandingSQL, project, c.userID).Scan(&exists, &member); err != nil {
		return objectids.ProjectID{}, false, fmt.Errorf("%w: project: %w", errCrossTenantCheck, err)
	}
	if !exists || (nonMember && member) {
		return objectids.ProjectID{}, false, nil
	}
	return project, true, nil
}
