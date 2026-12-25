package zzdebug

import (
	"context"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshdb"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
)

func dump(t *testing.T, stage string, pool *pgxpool.Pool) {
	ctx := context.Background()
	for _, q := range []string{
		`SELECT r.id::text, r.mode||'/'||r.name||' '||(SELECT count(*) FROM public.auth_core__role_permission p WHERE p.role_id=r.id) FROM public.auth_core__role r ORDER BY 2`,
		`SELECT p.role_id::text, 'no role: '||count(*) FROM public.auth_core__role_permission p WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__role r WHERE r.id=p.role_id) GROUP BY 1`,
		`SELECT 'total', count(*)::text FROM public.auth_core__role_permission`,
		`SELECT conname, pg_get_constraintdef(oid) FROM pg_constraint WHERE conname LIKE 'token_lifecycle%' OR conrelid='public.auth_core__role_permission'::regclass`,
		`SELECT n.nspname, c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relname='auth_core__token'`,
		`SELECT tgname, pg_get_triggerdef(oid) FROM pg_trigger WHERE NOT tgisinternal AND tgrelid IN ('public.auth_core__token'::regclass,'elitea_identity.token_lifecycle'::regclass)`,
	} {
		rows, err := pool.Query(ctx, q)
		if err != nil {
			t.Errorf("%s: %v", stage, err)
			continue
		}
		for rows.Next() {
			var a, b string
			_ = rows.Scan(&a, &b)
			t.Errorf("%s: %s %s", stage, a, b)
		}
		if err := rows.Err(); err != nil {
			t.Errorf("%s: %v", stage, err)
		}
		rows.Close()
	}
}

func TestZZTemplate(t *testing.T) {
	dump(t, "template", dbtest.New(t).Pool)
}

func TestZZBuild(t *testing.T) {
	admin := dbtest.New(t).Pool
	ctx := context.Background()
	if _, err := admin.Exec(ctx, `CREATE DATABASE zz_build`); err != nil {
		t.Fatal(err)
	}
	config := admin.Config().Copy()
	config.ConnConfig.Database = "zz_build"
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := freshdb.Build(ctx, pool, slog.Default(), func(_ context.Context, pool *pgxpool.Pool) error {
		dump(t, "before", pool)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dump(t, "after", pool)
}
