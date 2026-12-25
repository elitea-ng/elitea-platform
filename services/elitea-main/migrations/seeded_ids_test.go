package migrations_test

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5/pgxpool"
)

// seededID is the id a seeded user or role gets in the database of the test: the
// number on a database before the upgrade, and a GUID derived from the number on a
// converted one (users, roles and project roles are GUIDs after the upgrade,
// ADR-0068 Amendment 3). The same number always gives the same GUID.
func seededID(pool *pgxpool.Pool, number int) any {
	var kind string
	if err := pool.QueryRow(context.Background(),
		`SELECT data_type FROM information_schema.columns
		  WHERE table_schema = 'public' AND table_name = 'auth_core__user' AND column_name = 'id'`).Scan(&kind); err != nil || kind != "uuid" {
		return number
	}
	// A user that the upgrade kept (the bootstrap account) keeps its place: its
	// old number is in seq.
	var existing string
	if err := pool.QueryRow(context.Background(), `SELECT id::text FROM public.auth_core__user WHERE seq = $1`, number).Scan(&existing); err == nil {
		return existing
	}
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", number)
}

// seededRef is seededID for a value that may already be an id the database gave.
func seededRef(pool *pgxpool.Pool, value any) any {
	if number, ok := value.(int); ok {
		return seededID(pool, number)
	}
	return value
}

// seededUserText is the id of a seeded user as text, for a caller that is given
// the user as a string.
func seededUserText(pool *pgxpool.Pool, text string) string {
	number := 0
	if _, err := fmt.Sscanf(text, "%d", &number); err != nil {
		return text
	}
	return fmt.Sprint(seededID(pool, number))
}
