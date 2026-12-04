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
//   - CheckEntityOwner: the entity (a conversation uuid, an attachment key)
//     must exist in exactly one project other than the path's (a
//     conversation by the central run-step heads: one with no run is not
//     found), and the
//     caller must not be a member of it. An id that exists nowhere (a stale
//     link, a deleted entity), or in two projects, is not evidence: no
//     signal.
//
// A candidate the check refuses is dropped silently: it is a decision, not a
// loss. A candidate whose check cannot run (a database error) is dropped and
// counted with the batch's ingest errors.

import (
	"context"
	"errors"
	"fmt"
	"strings"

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
	pathProj  int64
	kind, key string
}

// crossTenantInput is the Input of a KindCrossTenant refusal, its partition
// left to the drain when the check needs the database.
func crossTenantInput(r accesssignal.Refusal) (Input, bool) {
	if r.UserID <= 0 || r.ProjectID <= 0 {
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
		if err != nil || (r.EntityKind != accesssignal.EntityConversation && r.EntityKind != accesssignal.EntityAttachment) {
			return Input{}, false
		}
		key := r.EntityKey
		if r.EntityKind == accesssignal.EntityConversation {
			key = id.String()
		}
		if key == "" {
			return Input{}, false
		}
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
 WHERE conversation_uuid = $1::uuid AND project_id > 0
 LIMIT 2`
	// An attachment is found by its key, "<conversation uuid>/<file
	// name>" (the chat attachment routes): its owner is the conversation's
	// project (conversationOwnersSQL on the key's uuid), and the object must
	// be in a live bucket of that project (migration 0057; the per-bucket
	// key index). objects has no index on the key alone, so the owner is
	// never searched across every bucket.
	attachmentInProjectSQL = `
SELECT EXISTS (
  SELECT 1 FROM elitea_storage.objects o
    JOIN elitea_storage.buckets b ON b.id = o.bucket_id
   WHERE b.project_id = $1 AND b.deleted_at IS NULL AND o.key = $2)`
)

// projectStandingSQL answers whether $1 exists and whether user $2 may act
// in it (projectaccess, the project access gate's own definition).
var projectStandingSQL = "SELECT " + projectaccess.ProjectExists(1) + ", " + projectaccess.Membership(1, 2)

// errCrossTenantCheck reports a check that could not run.
var errCrossTenantCheck = errors.New("cross-tenant check failed")

// resolveCrossTenant makes each candidate's check and answers the batch
// with refused candidates removed and kept ones placed in their partition,
// and how many candidates could not be checked (dropped too). Signals with
// no candidate pass unchanged.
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
	// partition[n] is the candidate's partition, 0 when it is not evidence.
	partition := make([]int64, len(batch))
	err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		for n, in := range batch {
			if in.crossTenant == nil {
				continue
			}
			project, ok, err := checkCrossTenant(ctx, tx, in.crossTenant)
			if err != nil {
				return err
			}
			if ok {
				partition[n] = project
			}
		}
		return nil
	})
	out := batch[:0]
	for n, in := range batch {
		switch {
		case in.crossTenant == nil:
			out = append(out, in)
		case err == nil && partition[n] > 0:
			in.ProjectID, in.crossTenant = partition[n], nil
			out = append(out, in)
		}
	}
	clear(batch[len(out):])
	if err != nil {
		return out, candidates
	}
	return out, 0
}

// checkCrossTenant answers the partition of one candidate, and false when
// the candidate is not evidence.
func checkCrossTenant(ctx context.Context, tx pgx.Tx, c *crossTenantCheck) (int64, bool, error) {
	project := c.pathProj
	nonMember := c.check == accesssignal.CheckProjectNonMember || c.check == accesssignal.CheckEntityOwner
	if c.check == accesssignal.CheckEntityOwner {
		conversation := c.key
		if c.kind == accesssignal.EntityAttachment {
			conversation, _, _ = strings.Cut(c.key, "/")
		}
		if _, err := uuid.Parse(conversation); err != nil {
			return 0, false, nil
		}
		rows, err := tx.Query(ctx, conversationOwnersSQL, conversation)
		if err != nil {
			return 0, false, fmt.Errorf("%w: owner: %w", errCrossTenantCheck, err)
		}
		owners, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return 0, false, fmt.Errorf("%w: owner: %w", errCrossTenantCheck, err)
		}
		if len(owners) != 1 || owners[0] == c.pathProj {
			return 0, false, nil
		}
		project = owners[0]
		if c.kind == accesssignal.EntityAttachment {
			var found bool
			if err := tx.QueryRow(ctx, attachmentInProjectSQL, project, c.key).Scan(&found); err != nil {
				return 0, false, fmt.Errorf("%w: attachment: %w", errCrossTenantCheck, err)
			}
			if !found {
				return 0, false, nil
			}
		}
	}
	if project <= 0 || project > 1<<31-1 || c.userID > 1<<31-1 {
		return 0, false, nil
	}
	var exists, member bool
	if err := tx.QueryRow(ctx, projectStandingSQL, project, c.userID).Scan(&exists, &member); err != nil {
		return 0, false, fmt.Errorf("%w: project: %w", errCrossTenantCheck, err)
	}
	if !exists || (nonMember && member) {
		return 0, false, nil
	}
	return project, true, nil
}
