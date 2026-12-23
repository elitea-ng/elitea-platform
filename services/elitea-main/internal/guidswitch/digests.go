package guidswitch

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ErrDigestsNotSettled stops the switch: the database holds definition digests
// (agent identity bindings or agent releases) and no step computes them again
// for the GUIDs.
//
// A digest is taken over the project, agent and version ids and over the stored
// definition. Computing it again for the GUIDs needs two things that are not
// part of this command yet: the reader of the version's definition under its
// GUID, and the framing with GUIDs. The old digest must be checked while the
// numbers still exist, and the new one written afterwards, only where the old
// one was valid, so a binding that was valid stays valid and an invalid one
// stays invalid (ADR-0068, section 9). Leaving the digests as they are would
// make every governed binding stop matching its agent, and every governed agent
// would need a new approval by two people. So the switch refuses, rather than
// finish with digests that name numbers.
var ErrDigestsNotSettled = errors.New("guidswitch: the database holds definition digests and no step computes them again for the GUIDs")

// digestTables are the tables whose rows hold a definition digest.
var digestTables = []string{"elitea_identity.agent_identity_bindings", "elitea_lifecycle.agent_releases"}

// CheckDigests reports the digests that nothing settles. It reads only. The
// command asks it before the first change, and the step below asks it again.
func CheckDigests(ctx context.Context, db rowQuerier) error {
	var problems []error
	for _, table := range digestTables {
		var exists bool
		if err := db.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			continue
		}
		var rows int64
		if err := db.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&rows); err != nil {
			return err
		}
		if rows > 0 {
			problems = append(problems, fmt.Errorf("%w: %s holds %d rows", ErrDigestsNotSettled, table, rows))
		}
	}
	return errors.Join(problems...)
}

// DigestsGuard is the step that stands where the computation of the digests
// goes. It does nothing when no digest exists, and stops the switch when one
// does. It replaces itself with the real step when that is written.
type DigestsGuard struct{}

// Name implements Step.
func (DigestsGuard) Name() string { return "digests" }

// Units implements Step.
func (DigestsGuard) Units(context.Context, *Env) ([]Unit, error) {
	return []Unit{{Key: "guard", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return map[string]any{"digests": 0}, CheckDigests(ctx, tx)
	}}}, nil
}
