package securityaudit

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// stageSession is the database session on which one stage (export,
// catch_up) takes its session-level stage lock.
//
// It is a connection taken out of the pool (Hijack) and kept across passes,
// never a pooled one held for the pass: a pass holds its stage lock while it
// sends, and the exporter it calls takes pooled connections of its own (the
// sink lock, positions, the record). A pass that held a pooled connection
// for its stage lock as well used two at once, and the passes of one replica
// together could drain the pool the requests of the replica need.
type stageSession struct {
	stage string
	// pass is held for a whole pass: one pass of the stage at a time in a
	// process, and the session is never used by two goroutines.
	pass sync.Mutex
	conn *pgx.Conn
}

// begin takes the stage lock for one pass. ok false with no error means
// another pass (here or on another replica) holds the stage: the pass is
// skipped and the next tick tries again. On ok the caller uses conn for its
// own statements and calls end once.
func (s *stageSession) begin(ctx context.Context, pool connAcquirer) (conn *pgx.Conn, end func(), ok bool, err error) {
	if !s.pass.TryLock() {
		return nil, nil, false, nil
	}
	if err := s.connect(ctx, pool); err != nil {
		s.pass.Unlock()
		return nil, nil, false, err
	}
	var locked bool
	if err := s.conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, stageLockKey(s.stage)).Scan(&locked); err != nil {
		// The session may hold the lock with the reply lost: end it.
		s.closeLocked(ctx)
		s.pass.Unlock()
		return nil, nil, false, fmt.Errorf("security audit %s: advisory lock: %w", s.stage, err)
	}
	if !locked {
		s.pass.Unlock()
		return nil, nil, false, nil
	}
	return s.conn, func() {
		defer s.pass.Unlock()
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := s.conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, stageLockKey(s.stage)); err != nil {
			// A dead or broken session: ending it releases a lock it may
			// still hold, so no replica is kept out of the stage.
			s.closeLocked(unlockCtx)
		}
	}, true, nil
}

// connect gives the stage its session: the kept one while it answers, else a
// pooled connection taken out of the pool.
func (s *stageSession) connect(ctx context.Context, pool connAcquirer) error {
	if s.conn != nil {
		if s.conn.IsClosed() || s.conn.PgConn().IsBusy() {
			s.closeLocked(ctx)
		} else {
			return nil
		}
	}
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("security audit %s: acquire: %w", s.stage, err)
	}
	s.conn = pooled.Hijack()
	return nil
}

func (s *stageSession) closeLocked(ctx context.Context) {
	if s.conn == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.conn.Close(closeCtx)
	s.conn = nil
}

// close ends the session once no pass runs (the relay stopped).
func (s *stageSession) close() {
	s.pass.Lock()
	defer s.pass.Unlock()
	s.closeLocked(context.Background())
}
