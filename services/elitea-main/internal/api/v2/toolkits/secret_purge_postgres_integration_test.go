package toolkits

// #4102: a toolkit update that replaces or removes a sealed value, and a
// toolkit delete, must take the hidden vault secrets the row referenced with
// them, in the row's transaction, unless something else still references the
// same name. Real PostgreSQL and the real project vault: the secrets are
// sealed by the production vault writer and read back by the production
// loader.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"

	v2secrets "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/secrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/storage"
)

const (
	purgeOldName   = "0a1b2c3d4e5f60718293a4b5c6d7e8f9"
	purgeNewName   = "f9e8d7c6b5a4938271605f4e3d2c1b0a"
	purgeOtherName = "11111111222222223333333344444444"
)

type purgeFixture struct {
	t       *testing.T
	ctx     context.Context
	pool    *pgxpool.Pool
	vault   *dbrepos.CurrentSecretVaultRepository
	handler *Handler
	repo    *pgRepo
}

func newPurgeFixture(t *testing.T) *purgeFixture {
	t.Helper()
	// One key source for the vault creator and the reader below (#399).
	t.Setenv(v2secrets.MasterKeyEnvVar, "")
	pool := newToolkitsIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	vault, err := dbrepos.NewCurrentSecretVaultRepository(pool, nil,
		dbrepos.WithProjectVaultCreator(v2secrets.NewHandler(pool)))
	if err != nil {
		t.Fatalf("compose the secret sealer: %v", err)
	}
	return &purgeFixture{
		t: t, ctx: ctx, pool: pool, vault: vault,
		handler: NewHandler(pool, WithSecretSealer(vault)),
		repo:    &pgRepo{pool: pool},
	}
}

// seal puts a hidden secret in the project vault, as a toolkit save does.
func (f *purgeFixture) seal(name, value string) {
	f.t.Helper()
	tx, err := f.pool.Begin(f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(f.ctx) }()
	if err := f.vault.SealProjectHiddenSecrets(f.ctx, tx, dbtest.DefaultProject,
		[]configurationapp.HiddenSecretMutation{{Name: name, Value: value}}); err != nil {
		f.t.Fatalf("seal %s: %v", name, err)
	}
	if err := tx.Commit(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

// holds reports whether the project vault still holds the hidden secret.
func (f *purgeFixture) holds(name string) bool {
	f.t.Helper()
	reader, err := storage.NewPostgresSecretVaultLoader(f.pool, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer reader.Destroy()
	vault, err := reader.LoadProjectVault(f.ctx, dbtest.DefaultProject)
	if err != nil {
		f.t.Fatalf("load the project vault: %v", err)
	}
	_, err = vault.Lookup(name)
	if err != nil && !errors.Is(err, centrysecrets.ErrSecretNotFound) {
		f.t.Fatalf("look up %s: %v", name, err)
	}
	return err == nil
}

// toolkit stores a toolkit row whose access_token references the hidden
// secret `name`.
func (f *purgeFixture) toolkit(name, secret string) string {
	f.t.Helper()
	var id string
	if err := f.pool.QueryRow(f.ctx, `
INSERT INTO p_00000000000000000000000000000001.elitea_tools (name, type, description, owner_id, author_id, created_at, settings)
VALUES ($1, 'github', '', '00000000-0000-0000-0000-000000000001', '00000000-0000-0000-0000-000000000001',
        now() AT TIME ZONE 'UTC', jsonb_build_object('access_token', $2::text))
RETURNING id::text`, name, "{{secret."+secret+"}}").Scan(&id); err != nil {
		f.t.Fatalf("seed toolkit %s: %v", name, err)
	}
	return id
}

func (f *purgeFixture) toolkitExists(id string) bool {
	f.t.Helper()
	var n int
	if err := f.pool.QueryRow(f.ctx,
		`SELECT count(*) FROM p_00000000000000000000000000000001.elitea_tools WHERE id = $1::uuid`, id).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n == 1
}

// update runs an update the way the handler does when the settings are
// replaced: sealing what is new, purging what is dropped.
func (f *purgeFixture) update(id string, settings map[string]any, sealed ...configurationapp.HiddenSecretMutation) {
	f.t.Helper()
	body := map[string]any{"settings": settings}
	if len(sealed) == 0 && !f.handler.purgesOnUpdate(body) {
		f.t.Fatal("an update that replaces the settings did not take the purging path")
	}
	if _, err := f.handler.updateToolkitWithSecrets(f.ctx, testProject, id, body, sealed); err != nil {
		f.t.Fatalf("update toolkit: %v", err)
	}
}

func (f *purgeFixture) delete(id string) error {
	return f.repo.DeleteToolkitPurging(f.ctx, testProject, id, nil, f.vault)
}

// Rotating a sealed value takes the old hidden secret and keeps the new one.
func TestRotatingASealedToolkitValuePurgesTheOldSecret(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	id := f.toolkit("gh", purgeOldName)

	f.seal(purgeNewName, "new-token")
	f.update(id, map[string]any{"access_token": "{{secret." + purgeNewName + "}}"})

	if f.holds(purgeOldName) {
		t.Fatalf("the replaced secret %s outlived the update", purgeOldName)
	}
	if !f.holds(purgeNewName) {
		t.Fatalf("the secret the row now references, %s, was purged", purgeNewName)
	}
}

// A rotation that seals the new value in the same write (the handler's own
// path) purges the old one in that transaction.
func TestAnUpdateThatSealsANewValuePurgesTheOldSecretInTheSameWrite(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	id := f.toolkit("gh", purgeOldName)

	f.update(id, map[string]any{"access_token": "{{secret." + purgeNewName + "}}"},
		configurationapp.HiddenSecretMutation{Name: purgeNewName, Value: "new-token"})

	if f.holds(purgeOldName) {
		t.Fatalf("the replaced secret %s outlived the update", purgeOldName)
	}
	if !f.holds(purgeNewName) {
		t.Fatalf("the sealed secret %s is not in the vault", purgeNewName)
	}
}

// Removing a sealed value (no new secret, so no seal at all) purges it too.
func TestRemovingASealedToolkitValuePurgesItsSecret(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	id := f.toolkit("gh", purgeOldName)

	f.update(id, map[string]any{})

	if f.holds(purgeOldName) {
		t.Fatalf("the removed secret %s outlived the update", purgeOldName)
	}
}

// An update that keeps the reference, and one that does not touch the
// settings (a rename), purge nothing.
func TestAnUpdateThatKeepsTheReferenceKeepsTheSecret(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	id := f.toolkit("gh", purgeOldName)

	f.update(id, map[string]any{"access_token": "{{secret." + purgeOldName + "}}", "max_results": 5})
	if !f.holds(purgeOldName) {
		t.Fatalf("the secret %s the row still references was purged", purgeOldName)
	}
	if f.handler.purgesOnUpdate(map[string]any{"name": "renamed"}) {
		t.Fatal("a rename that replaces no settings took the purging path")
	}
}

// A name two toolkits share is kept until the last of them lets go of it.
func TestASecretTwoToolkitsShareSurvivesUntilTheLastOneLetsGo(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "shared-token")
	first := f.toolkit("first", purgeOldName)
	second := f.toolkit("second", purgeOldName)

	f.update(first, map[string]any{})
	if !f.holds(purgeOldName) {
		t.Fatal("the secret was purged while the second toolkit still references it")
	}
	if err := f.delete(second); err != nil {
		t.Fatalf("delete the second toolkit: %v", err)
	}
	if f.holds(purgeOldName) {
		t.Fatal("the secret outlived the last toolkit that referenced it")
	}
}

// Deleting a toolkit takes the hidden secrets only it referenced.
func TestDeletingAToolkitPurgesItsHiddenSecret(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	f.seal(purgeOtherName, "other-token")
	id := f.toolkit("gh", purgeOldName)
	f.toolkit("untouched", purgeOtherName)

	if err := f.delete(id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if f.toolkitExists(id) {
		t.Fatal("the toolkit row is still there")
	}
	if f.holds(purgeOldName) {
		t.Fatalf("the deleted toolkit's secret %s outlived it", purgeOldName)
	}
	if !f.holds(purgeOtherName) {
		t.Fatalf("the secret %s of another toolkit was purged", purgeOtherName)
	}
}

// A secret anything else still references survives the delete: a copy in
// the conversation participants (a fork's or a chat's own settings) and in a
// table this code has never heard of (the scan reads the catalogue).
func TestDeletingAToolkitKeepsASecretSomethingElseStillReferences(t *testing.T) {
	for _, holder := range []string{"participant", "unknown table"} {
		t.Run(holder, func(t *testing.T) {
			f := newPurgeFixture(t)
			f.seal(purgeOldName, "shared-token")
			id := f.toolkit("gh", purgeOldName)
			reference := "{{secret." + purgeOldName + "}}"
			switch holder {
			case "participant":
				if _, err := f.pool.Exec(f.ctx, `
INSERT INTO p_00000000000000000000000000000001.chat_participants (id, entity_name, entity_meta)
VALUES (gen_random_uuid(), 'toolkit',
        jsonb_build_object('settings', jsonb_build_object('token', $1::text)))`, reference); err != nil {
					t.Fatalf("seed the participant row: %v", err)
				}
			case "unknown table":
				if _, err := f.pool.Exec(f.ctx,
					`CREATE TABLE p_00000000000000000000000000000001.later_copy (settings jsonb)`); err != nil {
					t.Fatal(err)
				}
				if _, err := f.pool.Exec(f.ctx, `
INSERT INTO p_00000000000000000000000000000001.later_copy (settings) VALUES (jsonb_build_object('token', $1::text))`, reference); err != nil {
					t.Fatal(err)
				}
			}

			if err := f.delete(id); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if f.toolkitExists(id) {
				t.Fatal("the toolkit row is still there")
			}
			if !f.holds(purgeOldName) {
				t.Fatalf("the secret %s was purged while a %s still references it", purgeOldName, holder)
			}
		})
	}
}

// A user-named project secret that a toolkit names is never a hidden secret
// of the row: the delete leaves it.
func TestDeletingAToolkitLeavesAUserNamedSecretAlone(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal("my_token", "user-token")
	id := f.toolkit("gh", "my_token")

	if err := f.delete(id); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !f.holds("my_token") {
		t.Fatal("a secret the user named was purged")
	}
}

type failingPurger struct{}

func (failingPurger) PurgeProjectHiddenSecrets(context.Context, pgx.Tx, objectids.ProjectID, []string) error {
	return errors.New("the vault is down")
}

// When the vault cannot be written the delete rolls back: the toolkit and
// its secret both stay, and nothing is half done.
func TestAFailedPurgeKeepsTheToolkitAndItsSecret(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	id := f.toolkit("gh", purgeOldName)

	err := f.repo.DeleteToolkitPurging(f.ctx, testProject, id, nil, failingPurger{})
	if err == nil {
		t.Fatal("a failed purge did not fail the delete")
	}
	if !f.toolkitExists(id) {
		t.Fatal("the toolkit row went although the purge failed")
	}
	if !f.holds(purgeOldName) {
		t.Fatal("the secret went although the purge failed")
	}
}

// The handler's delete route purges, and the response is the usual 204.
func TestTheDeleteRoutePurgesTheHiddenSecret(t *testing.T) {
	f := newPurgeFixture(t)
	f.seal(purgeOldName, "old-token")
	id := f.toolkit("gh", purgeOldName)

	request := httptest.NewRequest(http.MethodDelete, "/", http.NoBody)
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("projectID", testProject)
	routeContext.URLParams.Add("toolkitID", id)
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
	recorder := httptest.NewRecorder()
	f.handler.Delete(recorder, request)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("delete answered %d: %s", recorder.Code, recorder.Body.String())
	}
	if f.holds(purgeOldName) {
		t.Fatal("the delete route left the secret in the vault")
	}
}
