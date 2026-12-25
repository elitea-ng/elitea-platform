package migrations_test

import (
	"context"
	"testing"
)

func TestZZDebugAdmin(t *testing.T) {
	pool := newConvertedPool(t)
	for _, q := range []string{
		`SELECT id::text||' '||project_id::text||' '||name FROM public.auth_core__project_role`,
		`SELECT id::text||' '||mode||' '||name||' '||(SELECT count(*) FROM public.auth_core__role_permission g WHERE g.role_id=r.id)::text FROM public.auth_core__role r`,
		`SELECT project_id::text||' '||role_id::text||' '||permission FROM public.auth_core__project_role_permission LIMIT 20`,
		`SELECT project_id::text||' '||role_id::text||' '||user_id::text FROM public.auth_core__project_user_role`,
		`SELECT id::text||' '||seq::text||' '||coalesce(email,'') FROM public.auth_core__user`,
	} {
		rows, err := pool.Query(context.Background(), q)
		if err != nil {
			t.Error(q, err)
			continue
		}
		for rows.Next() {
			var s string
			_ = rows.Scan(&s)
			t.Error(s)
		}
		rows.Close()
	}
}
