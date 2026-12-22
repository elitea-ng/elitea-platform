package configurations_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
)

// The first secret of a project creates its vault. That runs on the
// connection the caller's transaction holds: a second one from the pool
// makes concurrent first saves wait for each other without end when the open
// transactions hold every connection.
func TestTheFirstSecretsOfAProjectNeedNoSecondConnection(t *testing.T) {
	admin := newStoredCheckPool(t)
	config := admin.Config().Copy()
	config.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	sealer, err := repos.NewCurrentSecretVaultRepository(pool, nil, repos.WithProjectVaultCreator(secrets.NewHandler(pool)))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Both transactions are open, so the pool is empty, before either seals.
	writers := make([]pgx.Tx, config.MaxConns)
	names := make([]string, len(writers))
	for index := range writers {
		if writers[index], err = pool.Begin(ctx); err != nil {
			t.Fatal(err)
		}
		names[index] = fmt.Sprintf("%032x", index+1)
	}
	results := make(chan error, len(writers))
	for index, tx := range writers {
		go func() {
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if err := sealer.SealProjectHiddenSecrets(ctx, tx, storedCheckProject, []configurationapp.HiddenSecretMutation{
				{Name: names[index], Value: "value"},
			}); err != nil {
				results <- err
				return
			}
			results <- tx.Commit(ctx)
		}()
	}
	for range writers {
		if err := <-results; err != nil {
			t.Fatalf("a first secret was not saved: %v (%d of %d connections in use)", err, pool.Stat().AcquiredConns(), config.MaxConns)
		}
	}
	for _, name := range names {
		if !purgeVaultHolds(t, admin, name) {
			t.Errorf("the vault does not hold %s", name)
		}
	}
}
