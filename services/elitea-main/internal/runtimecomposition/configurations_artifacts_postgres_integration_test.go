package runtimecomposition_test

// TestCurrentArtifactsConfigurationCreatePersistsThroughGenericMutationService
// proves issue #251 item 2 end to end: the legacy elitea_core s3_credentials
// and bucket_permissions modules have no dedicated Go route because they are
// ported onto the existing generic Configurations model (types "s3" and
// "s3_api_credentials", validated by configurations.CurrentArtifactsDataNormalizer)
// — this asserts a real create through CurrentConfigurationMutationService
// actually persists the normalized row in Postgres, not just that the
// normalizer unit-validates data in isolation (#128 pattern).
//
// This lives in its own external test package (not internal/infra/db/repos,
// where the rest of this suite's harness helpers are defined) because
// runtimecomposition already imports repos: an internal repos test file
// importing runtimecomposition back would be a real import cycle, not just a
// style choice. Duplicating the minimal schema bootstrap here follows this
// codebase's existing per-file harness convention (see e.g. the social and
// configuration_validation postgres integration tests).

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/runtimecomposition"
)

func TestCurrentArtifactsConfigurationCreatePersistsThroughGenericMutationService(t *testing.T) {
	database := newCurrentArtifactsConfigurationPostgresPool(t)
	pool := database.Pool
	configuration := database.Schema(dbtest.DefaultProject) + ".configuration"
	prepareCurrentArtifactsConfigurationVault(t, pool)

	runtime, err := runtimecomposition.NewCurrentConfigurationsRuntime(pool, dbtest.DefaultProject, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Destroy)
	service, err := runtime.NewMutationService(currentArtifactsSDKValidatorStub{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	t.Run("s3 credentials persist", func(t *testing.T) {
		created, err := service.Create(ctx, configurationapp.CurrentConfigurationCreateRequest{
			ProjectID:   dbtest.DefaultProject,
			AuthorID:    objectids.UserIDFromTestNumber(42),
			EliteaTitle: "primary-bucket-credentials",
			Type:        "s3",
			Data: map[string]any{
				"access_key":             "AKIA-integration",
				"secret_access_key":      "s3-secret",
				"region_name":            "us-east-1",
				"use_compatible_storage": false,
				"storage_url":            "https://s3.us-east-1.amazonaws.com",
			},
		})
		if err != nil {
			t.Fatalf("create s3 configuration: %v", err)
		}
		if !created.ID.Valid() {
			t.Fatalf("created configuration=%#v", created)
		}

		var storedType, storedTitle string
		var storedData map[string]any
		if err := pool.QueryRow(ctx,
			"SELECT type, elitea_title, data FROM "+configuration+" WHERE uuid = $1",
			created.UUID,
		).Scan(&storedType, &storedTitle, &storedData); err != nil {
			t.Fatalf("read persisted s3 configuration: %v", err)
		}
		if storedType != "s3" || storedTitle != "primary-bucket-credentials" {
			t.Fatalf("persisted type=%q title=%q", storedType, storedTitle)
		}
		if storedData["region_name"] != "us-east-1" || storedData["storage_url"] != "https://s3.us-east-1.amazonaws.com" {
			t.Fatalf("persisted data=%#v", storedData)
		}
	})

	t.Run("s3_api_credentials with bucket_permissions persist", func(t *testing.T) {
		created, err := service.Create(ctx, configurationapp.CurrentConfigurationCreateRequest{
			ProjectID:   dbtest.DefaultProject,
			AuthorID:    objectids.UserIDFromTestNumber(42),
			EliteaTitle: "scoped-bucket-grant",
			Type:        "s3_api_credentials",
			Data: map[string]any{
				"access_key_id": "grant-access-key",
				"user_id":       7,
				"permissions":   []any{"read", "write"},
				"bucket_permissions": map[string]any{
					"reports": []any{"read"},
					"uploads": []any{"read", "write"},
				},
			},
		})
		if err != nil {
			t.Fatalf("create s3_api_credentials configuration: %v", err)
		}

		var storedData map[string]any
		if err := pool.QueryRow(ctx,
			"SELECT data FROM "+configuration+" WHERE uuid = $1",
			created.UUID,
		).Scan(&storedData); err != nil {
			t.Fatalf("read persisted s3_api_credentials configuration: %v", err)
		}
		bucketPermissions, ok := storedData["bucket_permissions"].(map[string]any)
		if !ok {
			t.Fatalf("persisted data missing bucket_permissions: %#v", storedData)
		}
		uploads, ok := bucketPermissions["uploads"].([]any)
		if !ok || len(uploads) != 2 || uploads[0] != "read" || uploads[1] != "write" {
			t.Fatalf("persisted bucket_permissions.uploads=%#v", bucketPermissions["uploads"])
		}
	})

	t.Run("invalid s3_api_credentials rejected before any write", func(t *testing.T) {
		_, err := service.Create(ctx, configurationapp.CurrentConfigurationCreateRequest{
			ProjectID:   dbtest.DefaultProject,
			AuthorID:    objectids.UserIDFromTestNumber(42),
			EliteaTitle: "invalid-grant",
			Type:        "s3_api_credentials",
			Data: map[string]any{
				"access_key_id": "grant-access-key",
				// user_id is required by normalizeCurrentArtifactsS3APICredentials.
			},
		})
		if err == nil {
			t.Fatal("expected validation error for missing user_id")
		}
		var count int
		if err := pool.QueryRow(ctx,
			"SELECT count(*) FROM "+configuration+" WHERE elitea_title = 'invalid-grant'",
		).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("rejected configuration was persisted anyway: count=%d", count)
		}
	})
}

type currentArtifactsSDKValidatorStub struct{}

func (currentArtifactsSDKValidatorStub) ValidateCurrentSDKConfiguration(
	context.Context,
	configurationapp.CurrentSDKConfigurationValidationRequest,
) error {
	return nil
}

// newCurrentArtifactsConfigurationPostgresPool is a private converted (GUID)
// database: the migrations, the tenant of project 1 and the conversion are
// already applied (dbtest).
func newCurrentArtifactsConfigurationPostgresPool(t *testing.T) *dbtest.Database {
	t.Helper()
	return dbtest.New(t)
}

func prepareCurrentArtifactsConfigurationVault(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// Fixture key/token pair copied from
	// internal/infra/db/repos/secret_vault_test.go (test-only fernet
	// material, not a real secret) — this package can't import that
	// unexported constant across the package boundary.
	const projectKey = "ICEiIyQlJicoKSorLC0uLzAxMjM0NTY3ODk6Ozw9Pj8="
	const vaultToken = "gAAAAABlU_EBsLGys7S1tre4ubq7vL2-vx1XMkCj-NAPVrz2qJjob7g8g2X5uZRKHkqRYf3PrTLUC8Q1IHnCMja09Xr6VixBNDJNqcJhTDidsE3D9XlcDpLfJ6e5zNz6DsTP67crLz-PvCJO0qwoNSpc2vwiLlTkf2xnyvlVOAMXlrmueSNrVxUoOGRzpK_fci7UQqhXtn2DDrjEgHLzW77baCUbY6nqH4w48HOBwzsCN7Y6dpkZkns7IK5pFKZs4WwYxYbAU6Q0"
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_key (id, data, key_id) VALUES ($1, $2, NULL)
ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data, key_id = NULL`, "project-"+dbtest.DefaultProject.String(), []byte(projectKey)); err != nil {
		t.Fatalf("prepare current project vault key: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO centry.secrets_data (id, data) VALUES ($1, $2)
ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data`, "project-"+dbtest.DefaultProject.String(), []byte(vaultToken)); err != nil {
		t.Fatalf("prepare current project vault data: %v", err)
	}
}
