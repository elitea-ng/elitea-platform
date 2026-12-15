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
// The replica that leads the stage holds its lock on a connection taken out
// of the pool (Hijack) and keeps that session across passes; it is never a
// pooled connection held for the pass. A pass holds its stage lock while it
// sends, and the exporter it calls takes pooled connections of its own (the
// sink lock, positions, the record). A pass that held a pooled connection
// for its stage lock as well used two at once, and the passes of one replica
// together could drain the pool the requests of the replica need.
//
// A replica that does not get the lock tries on a pooled connection and
// returns it at once, and keeps no session: an install has one session per
// stage, on the leader.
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
	locked, err := s.lock(ctx, pool)
	if err != nil || !locked {
		s.pass.Unlock()
		return nil, nil, false, err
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

// lock tries the stage lock: on the kept session while this replica leads,
// else on a pooled connection, kept (out of the pool) only when it gets the
// lock. A kept session that died while idle (a restart, a failover, an idle
// timeout) is replaced once, so the pass is not lost to it.
func (s *stageSession) lock(ctx context.Context, pool connAcquirer) (bool, error) {
	if s.conn != nil {
		locked, err := s.try(ctx, s.conn)
		if err == nil {
			if !locked {
				// Another replica leads the stage now: keep no session.
				s.closeLocked(ctx)
			}
			return locked, nil
		}
		// The session may hold the lock with the reply lost, or be dead:
		// end it, and try once on a fresh connection.
		s.closeLocked(ctx)
		if ctx.Err() != nil {
			return false, err
		}
	}
	pooled, err := pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("security audit %s: acquire: %w", s.stage, err)
	}
	locked, err := s.try(ctx, pooled.Conn())
	if err != nil {
		_ = pooled.Hijack().Close(context.WithoutCancel(ctx))
		return false, err
	}
	if !locked {
		pooled.Release() // holds no lock: safe to return to the pool
		return false, nil
	}
	s.conn = pooled.Hijack()
	return true, nil
}

func (s *stageSession) try(ctx context.Context, conn *pgx.Conn) (bool, error) {
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, stageLockKey(s.stage)).Scan(&locked); err != nil {
		return false, fmt.Errorf("security audit %s: advisory lock: %w", s.stage, err)
	}
	return locked, nil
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
