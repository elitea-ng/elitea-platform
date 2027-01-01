package objectkeys

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// DefaultCensusTTL is how long a replica trusts "there is no project key yet".
// It bounds how long a replica that is switched off keeps serving the start of
// objects without a check after another replica made the first key: a read of an
// encrypted object in that time is still decrypted or refused (the whole read
// looks at the start of the object in its own request), and only the cheap
// checks that skip the header wait for it.
const DefaultCensusTTL = 30 * time.Second

// Census answers whether the installation has ever had a project key. Once the
// answer is yes it is yes for the life of the process: keys are destroyed only
// when a project is deleted, and an object of a deleted project is refused all the
// same. The answer no is asked again after the TTL, so a replica that is not
// switched on notices that another one made the first key.
type Census struct {
	db  DB
	ttl time.Duration

	mu      sync.Mutex
	yes     bool
	checked time.Time
}

// NewCensus makes a census over db. A zero ttl is DefaultCensusTTL.
func NewCensus(db DB, ttl time.Duration) *Census {
	if ttl <= 0 {
		ttl = DefaultCensusTTL
	}
	return &Census{db: db, ttl: ttl}
}

const anyKeySQL = `SELECT EXISTS (SELECT 1 FROM elitea_storage.project_keys)`

// KeysExist says true when a project key exists, and also when it cannot tell: an
// error never switches the checks off.
func (c *Census) KeysExist(ctx context.Context) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.yes {
		return true
	}
	if !c.checked.IsZero() && time.Since(c.checked) < c.ttl {
		return false
	}
	var exists bool
	err := c.db.QueryRow(ctx, anyKeySQL).Scan(&exists)
	var pgErr *pgconn.PgError
	switch {
	case errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000"):
		exists = false // the migration is not applied: no key exists
	case err != nil:
		return true
	}
	c.checked = time.Now()
	c.yes = exists
	return exists
}
