package guidswitch

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/vaultseal"
)

// CheckOpen opens every live secret of the targets with the form it has now,
// before the first change. A live secret that does not open would stop the step
// "seal" after the columns were converted; here it stops the switch while the
// database is still all numbers. It reads only: no row is locked or changed, a
// plaintext is dropped at once, and the errors name the table, the column and
// the key of the row, never a value.
//
// A row that is not live is not tried (the step leaves it as it is when it does
// not open). The key ring is asked for only when a table holds a secret. The
// command asks it in the preflight, which does not run when a run goes on after
// a stop, because the database is then partly converted and the forms differ.
func (s SecretsStep) CheckOpen(ctx context.Context, pool *pgxpool.Pool) error {
	var problems []error
	for _, target := range s.Targets {
		if err := validateTarget(target); err != nil {
			return err
		}
		if err := s.checkTableOpens(ctx, pool, target); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

func (s SecretsStep) checkTableOpens(ctx context.Context, pool *pgxpool.Pool, t SealTarget) error {
	if exists, err := tableExists(ctx, pool, t.Table.Relation); err != nil || !exists {
		return err
	}
	var (
		sealer *vaultseal.Sealer
		after  any
		paged  bool
		failed []error
	)
	for {
		batch, err := readSealPage(ctx, pool, t, after, paged, false, false)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		for _, row := range batch {
			if !row.live {
				continue
			}
			if sealer == nil {
				if sealer, err = s.sealerFor(t); err != nil {
					return err
				}
			}
			for i, column := range t.Table.Columns {
				if row.columns[i] == nil {
					continue
				}
				aad, err := t.Table.AAD(column, row.next)
				if err != nil {
					failed = append(failed, fmt.Errorf("%w: %s, column %s, row %s: the form it has now cannot be built", ErrSecretDoesNotOpen, t.Table.Name, column, row.keyText))
					continue
				}
				plain, err := sealer.Open(row.columns[i], aad)
				if err != nil {
					failed = append(failed, fmt.Errorf("%w: %s, column %s, row %s", ErrSecretDoesNotOpen, t.Table.Name, column, row.keyText))
					continue
				}
				clear(plain)
			}
			if len(failed) >= maxOpenProblems {
				return errors.Join(failed...)
			}
		}
		after, paged = batch[len(batch)-1].key, true
		if len(batch) < sealPageRows {
			break
		}
	}
	return errors.Join(failed...)
}

// maxOpenProblems bounds the list of rows that one table names.
const maxOpenProblems = 20
