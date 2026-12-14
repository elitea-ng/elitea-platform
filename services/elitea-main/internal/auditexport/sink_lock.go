package auditexport

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The sink lock (sinkLockKey) serialises the deliveries of one sink across
// streams, passes and replicas. It is a session advisory lock, so it needs a
// session for as long as it is held.
//
// # Nothing waits for it on a pooled connection
//
// A pass used to take a pooled connection and block in pg_advisory_lock on
// it for up to 2×timeout+30s. With several passes per sink (the table relays,
// the security_audit delivery and its catch-up, the chain checkpoint, the
// dead-letter re-drive) every waiter parked one connection of the shared
// pool, and the holder then needed another for its own transaction. Once a
// sink was slow or refused, the waiters drained the pool: every request that
// needed the database, the browser session read included, hung until a wait
// timed out ("Main lost its database", session_store_unavailable).
//
// Now:
//
//   - a lock is only ever TRIED (pg_try_advisory_lock), never waited for on a
//     connection. Between tries nothing is held: the try's connection goes
//     straight back to the pool;
//   - a periodic pass tries for sinkLockPatience and then skips the sink with
//     ErrSinkBusy. Nothing is lost: its rows, positions, marks and due
//     checkpoints stay where they are and the next tick takes them;
//   - the session that holds the lock is outside the pool. A relay keeps one
//     sink session of its own while it leads its stream (apart from its
//     stream-lock session); every other holder takes the try's connection
//     out of the pool (Hijack) and closes it on unlock. A holder's own work
//     therefore uses at most one pooled connection at a time, and lock
//     sessions never count against the pool;
//   - an administrator's action (a backfill, a test send) waits by polling,
//     bounded, and at most one such request per sink waits in a process.

// ErrSinkBusy means another pass or replica holds the sink lock. A periodic
// pass skips the sink and the next tick retries it; an administrator's
// request is refused, changing nothing, and can be repeated (IsSinkBusy).
var ErrSinkBusy = errors.New("sink lock: another pass holds the sink")

const (
	// sinkLockPatience is how long a periodic pass keeps trying a busy sink
	// before it skips it. Short: it is spent with no connection held, but a
	// relay's passes are sequential, so it delays the sinks after this one.
	sinkLockPatience = 500 * time.Millisecond
	// sinkLockPoll is the first pause between two tries; it doubles up to
	// sinkLockPollMax.
	sinkLockPoll    = 25 * time.Millisecond
	sinkLockPollMax = 100 * time.Millisecond
	// sinkTurnTTL is how long a skipped pass keeps its turn without coming
	// back for it: a relay's tick (DefaultInterval) and its patience, with
	// room for a slow pass. A pass that comes back with nothing to send
	// gives its turn up (releaseTurn); a turn nobody comes back for (the
	// pass stopped) lapses after it.
	sinkTurnTTL = DefaultInterval + 4*sinkLockPatience
)

// sinkTurns gives the passes of one process their turns at a sink. A try
// at the database is first-come, and a pass with a backlog takes the lock
// again the moment it releases it, between two batches; a pass that only
// polls could then miss it forever. So a pass that found a sink busy claims
// a turn, and while an older claim of ANOTHER pass is live, a try does not
// reach the database: the oldest claimant takes the sink next. The claim
// outlives the pass that skipped (sinkTurnTTL), so the pass has it on its
// next tick. Claims are per process; between replicas the database's own
// order applies.
var sinkTurns = struct {
	sync.Mutex
	claims map[sinkTurnKey]map[string]sinkClaim
}{claims: map[sinkTurnKey]map[string]sinkClaim{}}

// sinkTurnKey names one sink of one database (tests run many databases in
// one process, with the same sink names).
type sinkTurnKey struct {
	db   uintptr
	sink string
}

// turnKey keys sink's turns on db: by db itself when it is a pointer (the
// pool), else by the sink alone. Only a pointer is keyed: a struct value
// can hold what a map cannot hash.
func turnKey(db DB, sink string) sinkTurnKey {
	if v := reflect.ValueOf(db); v.Kind() == reflect.Pointer {
		return sinkTurnKey{db: v.Pointer(), sink: sink}
	}
	return sinkTurnKey{sink: sink}
}

type sinkClaim struct{ since, seen time.Time }

// mayTry reports whether pass may try the sink now: no live claim of
// another pass is older than its own.
func mayTry(key sinkTurnKey, pass string, now time.Time) bool {
	sinkTurns.Lock()
	defer sinkTurns.Unlock()
	claims := sinkTurns.claims[key]
	own, claimed := claims[pass]
	for other, c := range claims {
		if other == pass {
			continue
		}
		if now.Sub(c.seen) > sinkTurnTTL {
			delete(claims, other) // lapsed
			continue
		}
		if !claimed || c.since.Before(own.since) {
			return false
		}
	}
	return true
}

// claimTurn records (or refreshes) pass's claim on the sink.
func claimTurn(key sinkTurnKey, pass string, now time.Time) {
	sinkTurns.Lock()
	defer sinkTurns.Unlock()
	claims := sinkTurns.claims[key]
	if claims == nil {
		claims = map[string]sinkClaim{}
		sinkTurns.claims[key] = claims
	}
	c, ok := claims[pass]
	if !ok {
		c.since = now
	}
	c.seen = now
	claims[pass] = c
}

// releaseTurn gives up pass's turn at db's sink: the pass came back with
// nothing to send there, so it must not hold the other passes back.
func releaseTurn(db DB, sink, pass string) { takeTurn(turnKey(db, sink), pass) }

// takeTurn drops pass's claim: it has the sink, or gives the turn up.
func takeTurn(key sinkTurnKey, pass string) {
	sinkTurns.Lock()
	defer sinkTurns.Unlock()
	if claims := sinkTurns.claims[key]; claims != nil {
		delete(claims, pass)
		if len(claims) == 0 {
			delete(sinkTurns.claims, key)
		}
	}
}

// pollSinkLock takes the sink lock for pass, trying until it has it,
// patience runs out (ErrSinkBusy) or ctx ends. Nothing is held between two
// tries. try is one attempt at the database.
func pollSinkLock(ctx context.Context, db DB, sink, pass string, patience time.Duration, try func() (func(), error)) (func(), error) {
	key := turnKey(db, sink)
	deadline := time.Now().Add(patience)
	pause := sinkLockPoll
	for {
		now := time.Now()
		err := ErrSinkBusy
		if mayTry(key, pass, now) {
			var unlock func()
			unlock, err = try()
			if err == nil {
				takeTurn(key, pass)
				return unlock, nil
			}
		}
		if !errors.Is(err, ErrSinkBusy) {
			return nil, err
		}
		claimTurn(key, pass, now)
		if !now.Add(pause).Before(deadline) {
			return nil, err
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, fmt.Errorf("sink lock: %w", ctx.Err())
		case <-timer.C:
		}
		pause = min(2*pause, sinkLockPollMax)
	}
}

// lockSinkFor takes the sink lock for one periodic pass of db's (pass names
// it, the same on every tick), on a session of its own: ErrSinkBusy when it
// does not get it within sinkLockPatience.
func lockSinkFor(ctx context.Context, db DB, sink, pass string) (func(), error) {
	return pollSinkLock(ctx, db, sink, pass, sinkLockPatience, func() (func(), error) { return trySinkSession(ctx, db, sink) })
}

// trySinkSession tries the sink lock on a pooled connection. A busy lock
// returns the connection to the pool at once (ErrSinkBusy). A taken lock
// takes the connection out of the pool: the session holds the lock and
// nothing else, and unlock ends it.
func trySinkSession(ctx context.Context, db DB, sink string) (func(), error) {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("sink lock: acquire: %w", err)
	}
	key := sinkLockKey(sink)
	var ok bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		// The session may hold the lock if only the reply was lost: end it
		// rather than return it to the pool.
		_ = conn.Hijack().Close(context.WithoutCancel(ctx))
		return nil, fmt.Errorf("sink lock: %w", err)
	}
	if !ok {
		conn.Release() // holds no lock: safe to return to the pool
		return nil, ErrSinkBusy
	}
	session := conn.Hijack()
	return func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		// Unlock first: closing releases it too, but only once the server
		// has noticed the backend exit. Best effort; the close is the
		// backstop.
		_, _ = session.Exec(closeCtx, `SELECT pg_advisory_unlock($1)`, key)
		_ = session.Close(closeCtx)
	}, nil
}

// administratorPass names an administrator's request in sinkTurns.
const administratorPass = "administrator"

// sinkWaiters names the sinks (sinkTurnKey) an administrator's request is
// waiting for in this process: at most one waits per sink.
var sinkWaiters sync.Map

// waitSinkLock takes the sink lock for an administrator's action, waiting at
// most wait by polling with no connection held. A second request for the
// same sink while one waits, or a wait that runs out, answers an error that
// names the lock as busy; the request can be repeated.
func waitSinkLock(ctx context.Context, db DB, sink string, wait time.Duration) (func(), error) {
	key := turnKey(db, sink)
	if _, waiting := sinkWaiters.LoadOrStore(key, struct{}{}); waiting {
		return nil, fmt.Errorf("%w: another request is waiting for it", ErrSinkBusy)
	}
	defer sinkWaiters.Delete(key)
	// A request that gave up does not come back on a tick: it keeps no
	// turn that would hold the passes back.
	defer takeTurn(key, administratorPass)
	// One administrator request per sink waits (sinkWaiters), so one
	// pass name serves them all.
	unlock, err := pollSinkLock(ctx, db, sink, administratorPass, wait, func() (func(), error) { return trySinkSession(ctx, db, sink) })
	if errors.Is(err, ErrSinkBusy) {
		return nil, fmt.Errorf("sink lock: timeout: %w", err)
	}
	return unlock, err
}

// lockSink takes the sink lock for one of the relay's passes, trying for
// sinkLockPatience (ErrSinkBusy after it).
func (r *AuditEventsRelay) lockSink(ctx context.Context, sink string) (func(), error) {
	return pollSinkLock(ctx, r.db, sink, r.sinkPass(), sinkLockPatience, func() (func(), error) { return r.trySinkLock(ctx, sink) })
}

// sinkPass names the relay's passes in the sink turns.
func (r *AuditEventsRelay) sinkPass() string { return "relay:" + r.spec.stream }

// trySinkLock tries the sink lock on the relay's sink session: a session
// out of the pool, kept while the relay leads its stream, and apart from the
// session of its stream lock, so the end of one never silently ends the
// other's lock. The relay therefore takes no pooled connection for a sink it
// holds. A session grants one key twice, so the relay keeps the keys it
// holds and refuses a second take of one.
func (r *AuditEventsRelay) trySinkLock(ctx context.Context, sink string) (func(), error) {
	key := sinkLockKey(sink)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sinkHeld[key] {
		return nil, ErrSinkBusy
	}
	conn, ok, err := r.sinkSessionTry(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("sink lock: %w", err)
	}
	if !ok {
		return nil, ErrSinkBusy
	}
	if r.sinkHeld == nil {
		r.sinkHeld = map[int64]bool{}
	}
	r.sinkHeld[key] = true
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.sinkHeld, key)
		if r.sinkConn != conn {
			return // the session ended, and the lock with it
		}
		unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, key); err != nil {
			r.dropSinkSessionLocked() // ending the session releases the lock
		}
	}, nil
}

// sinkSessionTry tries key on the relay's sink session, opening it from the
// pool when it has none (kept only when the try takes the lock). A kept
// session that died while idle is replaced once. r.mu is held.
func (r *AuditEventsRelay) sinkSessionTry(ctx context.Context, key int64) (*pgx.Conn, bool, error) {
	if r.sinkConn != nil {
		var ok bool
		err := r.sinkConn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok)
		if err == nil {
			return r.sinkConn, ok, nil
		}
		// Dead, or holding the lock with the reply lost: end it. The locks
		// it held go with it; their holders see r.sinkConn change.
		r.dropSinkSessionLocked()
		if len(r.sinkHeld) > 0 || ctx.Err() != nil {
			return nil, false, err
		}
	}
	pooled, err := r.db.Acquire(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("acquire: %w", err)
	}
	var ok bool
	if err := pooled.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&ok); err != nil {
		_ = pooled.Hijack().Close(context.WithoutCancel(ctx))
		return nil, false, err
	}
	if !ok {
		pooled.Release() // holds no lock: safe to return to the pool
		return nil, false, nil
	}
	r.sinkConn = pooled.Hijack()
	return r.sinkConn, true, nil
}

// dropSinkSessionLocked ends the relay's sink session. r.mu is held.
func (r *AuditEventsRelay) dropSinkSessionLocked() {
	if r.sinkConn == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.sinkConn.Close(closeCtx) // ends the session, which releases its locks
	r.sinkConn = nil
}

// IsSinkBusy reports a request refused because another delivery to the sink
// holds it, or another request already waits for it: nothing changed, and
// the request can be repeated.
func IsSinkBusy(err error) bool { return errors.Is(err, ErrSinkBusy) }

// sinkBusy reports a pass that found a sink busy and skipped it; the next
// tick retries it. It is not a failure.
func sinkBusy(err error) bool { return errors.Is(err, ErrSinkBusy) }

// sinkWentAway reports a write refused because the sink it names was deleted
// after the pass read the sink set (an administrator deleted it mid-pass):
// the foreign key of a sink's positions, checkpoints or secrets. The pass
// stops for that sink cleanly; the next pass reads the sink set again.
func sinkWentAway(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503" &&
		strings.HasPrefix(pgErr.ConstraintName, "audit_export_") && strings.HasSuffix(pgErr.ConstraintName, "_sink_id_fkey")
}
