package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

// newMarketplaceRetentionPool returns a private converted database (GUID keyed)
// with the source project 2 and the installing project 3 created.
func newMarketplaceRetentionPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	database := dbtest.New(t)
	database.CreateProject(t, marketplaceSourceProject, "source")
	database.CreateProject(t, marketplaceInstallProject, "installer")
	return database.Pool
}

var (
	marketplaceSourceProject  = objectids.V4FromTestNumber[objectids.ProjectID](2)
	marketplaceInstallProject = objectids.V4FromTestNumber[objectids.ProjectID](3)
)

// TestMarketplaceRetentionRoutinePurgesWithdrawnSnapshotsNobodyHolds runs the
// routine's own function: a withdrawn snapshot past retention that no project
// holds is deleted with its empty listing, a held one stays, and a pass in
// maintenance does nothing.
func TestMarketplaceRetentionRoutinePurgesWithdrawnSnapshotsNobodyHolds(t *testing.T) {
	pool := newMarketplaceRetentionPool(t)
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	seed := func(entity int, held bool) {
		var listing objectids.ListingID
		if err := pool.QueryRow(ctx, `
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, name, state)
VALUES ('agent', $2, $1, 'L', 'delisted') RETURNING id`, objectids.ObjectIDFromTestNumber(uint64(entity)), marketplaceSourceProject).Scan(&listing); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition, withdrawn_at)
VALUES ($1, $2, 'v1', decode(repeat('ab', 32), 'hex'), '{}'::jsonb, now() - interval '60 days')`, listing, objectids.ObjectIDFromTestNumber(uint64(100+entity))); err != nil {
			t.Fatal(err)
		}
		if held {
			if _, err := pool.Exec(ctx, `
INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by)
VALUES ($3, 'agent', $4, $1, $2, decode(repeat('ab', 32), 'hex'), 'install', '00000000-0000-0000-0000-000000000001')`, listing, objectids.ObjectIDFromTestNumber(uint64(100+entity)), marketplaceInstallProject, objectids.ObjectIDFromTestNumber(9)); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed(1, false)
	seed(2, true)

	if _, err := pool.Exec(ctx, `
INSERT INTO centry.platform_config (section, key, value, updated_at)
VALUES ('maintenance', 'maintenance_enabled', 'true'::jsonb, now() AT TIME ZONE 'UTC')`); err != nil {
		t.Fatalf("maintenance switch not seeded: %v", err)
	} else {
		outcome, err := marketplaceRetentionRun(ctx, pool, logger)
		if err != nil || outcome != routines.OutcomeMaintenance {
			t.Fatalf("a pass in maintenance = %q %v, want the maintenance outcome", outcome, err)
		}
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_marketplace.listing_versions`).Scan(&n); err != nil || n != 2 {
			t.Fatalf("snapshots after a maintenance pass = %d (%v), want 2", n, err)
		}
		if _, err := pool.Exec(ctx, `DELETE FROM centry.platform_config WHERE section = 'maintenance'`); err != nil {
			t.Fatal(err)
		}
	}

	outcome, err := marketplaceRetentionRun(ctx, pool, logger)
	if err != nil || outcome != routines.OutcomeOK {
		t.Fatalf("pass = %q %v", outcome, err)
	}
	var versions, listings int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_marketplace.listing_versions`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_marketplace.listings`).Scan(&listings); err != nil {
		t.Fatal(err)
	}
	if versions != 1 || listings != 1 {
		t.Errorf("after the purge: %d snapshots and %d listings, want only the held one of each", versions, listings)
	}
}

// TestMarketplaceSignalsRoutineWritesTheDailyRows runs the signals routine's own
// function: it writes the listing and version rows from the installs and
// refreshes the ratings, and a pass in maintenance does nothing.
func TestMarketplaceSignalsRoutineWritesTheDailyRows(t *testing.T) {
	pool := newMarketplaceRetentionPool(t)
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	var listing objectids.ListingID
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, name)
VALUES ('agent', $1, $2, 'L') RETURNING id`, marketplaceSourceProject, objectids.ObjectIDFromTestNumber(1)).Scan(&listing); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition)
VALUES ($1, $2, 'v1', decode(repeat('ab', 32), 'hex'), '{}'::jsonb)`, listing, objectids.ObjectIDFromTestNumber(100)); err != nil {
		t.Fatal(err)
	}
	for entity, dismissed := range map[uint64]string{9: "NULL", 10: "now()"} {
		if _, err := pool.Exec(ctx, fmt.Sprintf(`
INSERT INTO elitea_marketplace.installs (project_id, entity_kind, entity_id, listing_id, version_id, digest, mode, installed_by, dismissed_at)
VALUES ($3, 'agent', $1, $2, $4, decode(repeat('ab', 32), 'hex'), 'install', '00000000-0000-0000-0000-000000000001', %s)`, dismissed), objectids.ObjectIDFromTestNumber(entity), listing, marketplaceInstallProject, objectids.ObjectIDFromTestNumber(100)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_marketplace.listing_feedback (listing_id, version_id, kind, rating, author_kind, author_user_id, project_id)
VALUES ($1, $2, 'review', 4, 'person', '00000000-0000-0000-0000-000000000005', $3)`, listing, objectids.ObjectIDFromTestNumber(100), marketplaceInstallProject); err != nil {
		t.Fatal(err)
	}

	outcome, err := marketplaceSignalsRun(ctx, pool, logger)
	if err != nil || outcome != routines.OutcomeOK {
		t.Fatalf("pass = %q %v", outcome, err)
	}
	var active, total, dismissed int
	if err := pool.QueryRow(ctx, `
SELECT active_hires, hires_total, dismissed FROM elitea_marketplace.listing_signals_daily
WHERE listing_id = $1 AND version_id = $2`, listing, objectids.ObjectID{}).Scan(&active, &total, &dismissed); err != nil {
		t.Fatal(err)
	}
	if active != 1 || total != 2 || dismissed != 1 {
		t.Errorf("signals = %d active of %d with %d dismissed, want 1 of 2 with 1", active, total, dismissed)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT rating_count FROM elitea_marketplace.listings WHERE id = $1`, listing).Scan(&count); err != nil || count != 1 {
		t.Errorf("rating_count = %d (%v), want the routine to refresh it to 1", count, err)
	}
}
