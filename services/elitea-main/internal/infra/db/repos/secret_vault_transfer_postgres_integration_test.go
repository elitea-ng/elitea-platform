package repos

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/centrysecrets"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	transferCanaryA      = "TransferCanaryAlphaZ9x8y7"
	transferCanaryNoList = "TransferCanaryNoListK4r5t6"
	transferCanaryHidden = "TransferCanaryHiddenM7n8b9"
	transferCanaryOwn    = "TransferCanaryTargetOwn1q2w3"
)

func seedProjectVault(t *testing.T, pool *pgxpool.Pool, number int) objectids.ProjectID {
	t.Helper()
	project := objectids.ProjectIDFromTestNumber(uint64(number))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_key (id, data) VALUES ('project-' || $2::text, $1)`, []byte(currentVaultProjectKey), project.String()); err != nil {
		t.Fatalf("seed vault key: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_data (id, data) VALUES ('project-' || $2::text, $1)`, []byte(currentVaultToken), project.String()); err != nil {
		t.Fatalf("seed vault data: %v", err)
	}
	return project
}

func exportedByName(secrets []centrysecrets.TransferSecret) map[string]centrysecrets.TransferSecret {
	out := map[string]centrysecrets.TransferSecret{}
	for _, secret := range secrets {
		out[secret.Name] = secret
	}
	return out
}

// Without the check of names under the row lock, the import writes over a
// secret that the target holds; without the lists in the mutations they are
// lost on the way. Both fail this test.
func TestProjectBackupVaultCarriesValuesWithListsAndNeverOverwrites(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	source := seedProjectVault(t, pool, 1)
	target := seedProjectVault(t, pool, 2)
	repo, err := NewCurrentSecretVaultRepository(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repo.Destroy)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	hosts := []string{"api.example.invalid"}
	if err := repo.MutateProject(ctx, source, []centrysecrets.Mutation{
		{Collection: centrysecrets.RegularSecrets, Name: "api_a", Value: transferCanaryA, AllowedHosts: &hosts},
		{Collection: centrysecrets.RegularSecrets, Name: "no_list", Value: transferCanaryNoList},
		{Collection: centrysecrets.HiddenSecrets, Name: "hid", Value: transferCanaryHidden},
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.MutateProject(ctx, target, []centrysecrets.Mutation{
		{Collection: centrysecrets.RegularSecrets, Name: "api_a", Value: transferCanaryOwn},
	}); err != nil {
		t.Fatal(err)
	}

	exported, err := repo.ExportProjectSecrets(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	byName := exportedByName(exported)
	if got := byName["api_a"]; got.Value != transferCanaryA || len(got.AllowedHosts) != 1 || got.AllowedHosts[0] != "api.example.invalid" {
		t.Fatalf("the export lacks the value or its list: %+v", got)
	}
	if got := byName["no_list"]; got.Value != transferCanaryNoList || len(got.AllowedHosts) != 0 {
		t.Fatalf("a secret with no list came with one: %+v", got)
	}
	if !byName["hid"].Hidden {
		t.Fatal("a hidden secret is not marked hidden")
	}

	taken, err := repo.ProjectSecretNames(ctx, target)
	if err != nil || !taken["api_a"] {
		t.Fatalf("names of the target: %v %v", taken, err)
	}
	var visible []centrysecrets.TransferSecret
	for _, secret := range exported {
		if !secret.Hidden {
			visible = append(visible, secret)
		}
	}
	written, err := repo.ImportProjectSecrets(ctx, target, visible)
	if err != nil {
		t.Fatal(err)
	}
	// Only the names that the target did not hold are written: the ones of the
	// fixture's own vault and no_list; api_a stays as the target had it.
	if written == 0 {
		t.Fatal("nothing was written")
	}
	after, err := repo.ExportProjectSecrets(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	got := exportedByName(after)
	if got["api_a"].Value != transferCanaryOwn || len(got["api_a"].AllowedHosts) != 0 {
		t.Fatalf("a secret that the target held was changed: %+v", got["api_a"])
	}
	if got["no_list"].Value != transferCanaryNoList {
		t.Fatalf("a secret of the source did not arrive: %+v", got["no_list"])
	}
	if _, present := got["hid"]; present {
		t.Fatal("a hidden secret arrived")
	}
	again, err := repo.ImportProjectSecrets(ctx, target, visible)
	if err != nil || again != 0 {
		t.Fatalf("a second import wrote %d, err %v", again, err)
	}

	// A list travels with a value into a name the target did not hold.
	other := []centrysecrets.TransferSecret{{Name: "fresh", Value: transferCanaryA, AllowedHosts: hosts}}
	if n, err := repo.ImportProjectSecrets(ctx, target, other); err != nil || n != 1 {
		t.Fatalf("import with a list: %d %v", n, err)
	}
	final, _ := repo.ExportProjectSecrets(ctx, target)
	if l := exportedByName(final)["fresh"].AllowedHosts; len(l) != 1 || l[0] != "api.example.invalid" {
		t.Fatalf("the list did not arrive: %v", l)
	}
}

// More than 256 secrets are written in one rewrite: the cap of the secrets page
// does not apply, and a failure leaves nothing half-written.
func TestProjectBackupVaultImportHasNoCapOf256AndFailsWithoutLeaking(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	target := seedProjectVault(t, pool, 2)
	repo, err := NewCurrentSecretVaultRepository(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repo.Destroy)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	many := make([]centrysecrets.TransferSecret, 0, 300)
	for i := 0; i < 300; i++ {
		many = append(many, centrysecrets.TransferSecret{Name: fmt.Sprintf("bulk_%d", i), Value: "v"})
	}
	if n, err := repo.ImportProjectSecrets(ctx, target, many); err != nil || n != 300 {
		t.Fatalf("300 secrets: %d %v", n, err)
	}

	// A name the vault refuses fails the whole import, and the error holds
	// neither the name nor a value.
	bad := []centrysecrets.TransferSecret{
		{Name: "good_one", Value: transferCanaryA},
		{Name: "bad name with spaces", Value: transferCanaryNoList},
	}
	n, err := repo.ImportProjectSecrets(ctx, target, bad)
	if err == nil || n != 0 {
		t.Fatalf("a bad name was accepted: %d %v", n, err)
	}
	for _, canary := range []string{transferCanaryA, transferCanaryNoList, "bad name", "good_one"} {
		if strings.Contains(err.Error(), canary) {
			t.Errorf("the error holds %q", canary)
		}
	}
	names, _ := repo.ProjectSecretNames(ctx, target)
	if names["good_one"] {
		t.Error("a failed import left a part of its secrets behind")
	}

	// A project with no vault: nothing to read, and a write fails closed.
	nobody := objectids.ProjectIDFromTestNumber(9)
	if got, err := repo.ExportProjectSecrets(ctx, nobody); err != nil || len(got) != 0 {
		t.Fatalf("export of no vault: %v %v", got, err)
	}
	if _, err := repo.ImportProjectSecrets(ctx, nobody, many[:1]); err == nil {
		t.Fatal("an import into a project with no vault was accepted")
	}
}
