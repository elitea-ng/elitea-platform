package guidswitch

// The plug-in steps for what runs and waits while the platform works
// (ADR-0068, stories 19 and 21, and the counters of story 20): the queue of
// commands, runs that are open or paused, the sessions of the agent worker, and
// the counters of security rules.
//
// All of them run before the core converts anything, because they leave
// nothing for the core to convert or because they must look at the old
// numbers.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrCommandsPending stops a switch that would lose commands: a command in the
// outbox or in a stream carries numbers, and nothing reads them after the
// switch.
var ErrCommandsPending = errors.New("guidswitch: commands are not delivered yet")

// CommandStreams counts the commands that wait in the message streams. The
// command gives one that reads NATS; without one the check covers the outbox
// only.
type CommandStreams interface {
	// Pending is the number of commands that no worker has taken.
	Pending(ctx context.Context) (int64, error)
}

// pendingOutboxSQL counts the commands that were prepared and not published, and
// that a run still wants. A command of a run that was cancelled is never
// delivered, so it does not hold the switch back.
const pendingOutboxSQL = `
SELECT count(*)
  FROM elitea_runtime.command_outbox o
  JOIN elitea_runtime.execution_jobs j ON j.execution_id = o.execution_id AND j.generation = o.generation
 WHERE o.published_at IS NULL
   AND o.retired_at IS NULL
   AND j.desired_state <> 'CANCELLED'`

// QueuesDrained is the check of the start (story 19: "the switch does not start
// while a command is undelivered"). It reads only. The engine calls it as part
// of the preflight, so a run that goes on after a stop does not ask again.
func QueuesDrained(ctx context.Context, pool *pgxpool.Pool, streams CommandStreams) error {
	exists, err := regclassExists(ctx, pool, "elitea_runtime.command_outbox")
	if err != nil {
		return err
	}
	if exists {
		var n int64
		if err := pool.QueryRow(ctx, pendingOutboxSQL).Scan(&n); err != nil {
			return fmt.Errorf("guidswitch: read the command outbox: %w", err)
		}
		if n > 0 {
			return fmt.Errorf("%w: %d commands wait in the outbox; stop the publisher after it has sent them, or cancel the runs", ErrCommandsPending, n)
		}
	}
	if streams != nil {
		n, err := streams.Pending(ctx)
		if err != nil {
			return fmt.Errorf("guidswitch: read the command streams: %w", err)
		}
		if n > 0 {
			return fmt.Errorf("%w: %d commands wait in the streams; let the workers take them first", ErrCommandsPending, n)
		}
	}
	return nil
}

func regclassExists(ctx context.Context, pool *pgxpool.Pool, name string) (bool, error) {
	var exists bool
	err := pool.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&exists)
	return exists, err
}

// RuntimeOptions are the settings of RuntimeSteps.
type RuntimeOptions struct {
	// CancelReason is execution_jobs.cancel_reason of the runs that the switch
	// ends. The column accepts only the reasons its check names, so it is empty
	// (no reason) until a migration adds the reason of an upgrade, and the chat
	// then shows the same text as for any other cancel.
	CancelReason string
	// AgentState is the pool of the agent-state database. Without it the
	// sessions are not deleted, and the columns of that database count as left.
	AgentState *pgxpool.Pool
}

// RuntimeSteps returns the steps for Options.Before, in the order they must run.
func RuntimeSteps(o RuntimeOptions) []Step {
	steps := []Step{signalCountersStep{}, cancelRunsStep{reason: o.CancelReason}}
	if o.AgentState != nil {
		steps = append(steps, agentSessionsStep{pool: o.AgentState})
	}
	return steps
}

/* ── security rule counters ────────────────────────────────────────────── */

const signalCountersTable = "elitea_runtime.security_signal_counters"

// signalCountersStep empties the counters of the security rules. The group of
// a counter is a SHA-256 over its parts, and a part can be a number
// (groupkey.go: kind and value), so the digest cannot be changed in place. The
// rows only cover the window of a rule (minutes to hours), and a group that
// comes back under its new digest starts counting again. What a group already
// fired stays in security_signal_rule_fires and is only pruned by age. The
// cost is that a rule may need one more window of events before it fires again.
type signalCountersStep struct{}

func (signalCountersStep) Name() string { return "signal-counters" }

func (signalCountersStep) Converts() []string {
	return []string{"shared " + signalCountersTable + ".group_key"}
}

func (signalCountersStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{{Key: "empty", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, signalCountersTable); err != nil || !exists {
			return map[string]any{"deleted": 0}, err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM `+signalCountersTable)
		if err != nil {
			return nil, fmt.Errorf("empty the security rule counters: %w", err)
		}
		return map[string]any{"deleted": tag.RowsAffected()}, nil
	}}}, nil
}

/* ── open and paused runs ──────────────────────────────────────────────── */

// cancelRunsStep ends the runs that are open or paused, by the same update as
// the kill switch (execution_suspensions.go, cancellableJobPredicate): the
// desired state becomes CANCELLED, and the worker settles it as it does for any
// cancel. A run that is paused (SUSPENDED) or being handed over (DRAINING) is
// open too, so both are in the list. A run that has ended keeps its frozen
// input as a record.
type cancelRunsStep struct{ reason string }

func (cancelRunsStep) Name() string { return "runs" }

func (s cancelRunsStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{{Key: "cancel", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		if exists, err := tableExists(ctx, tx, "elitea_runtime.execution_jobs"); err != nil || !exists {
			return map[string]any{"cancelled": 0}, err
		}
		tag, err := tx.Exec(ctx, `
UPDATE elitea_runtime.execution_jobs
   SET desired_state = 'CANCELLED', cancel_reason = NULLIF($1::text, '')
 WHERE desired_state IN ('RUNNING', 'SUSPENDED', 'DRAINING')
   AND state IN ('PENDING', 'DISPATCHED', 'CLAIMED', 'RUNNING', 'SETTLING')`, s.reason)
		if err != nil {
			return nil, fmt.Errorf("cancel the open runs: %w", err)
		}
		return map[string]any{"cancelled": tag.RowsAffected()}, nil
	}}}, nil
}

/* ── sessions of the agent worker ──────────────────────────────────────── */

// sessionTables are the tables of the agent-state database that hold the
// sessions of agents. Each is keyed by the project number, and the session is
// built again from the chat messages on the next turn. The writer tables are
// emptied too: they only fence a worker from before the switch, and no run
// token of that time is valid after it. The sandbox tables and the compiled
// snapshots are not here; they are not sessions.
var sessionTables = []string{
	"agent_graph_checkpoint_writers", "agent_graph_checkpoints",
	"agent_session_app_states", "agent_session_events", "agent_session_user_states",
	"agent_session_writers", "agent_sessions",
}

var sessionColumns = []string{"projection_project_id", "resource_project_id", "tenant_id"}

type agentSessionsStep struct{ pool *pgxpool.Pool }

func (agentSessionsStep) Name() string { return "agent-sessions" }

func (agentSessionsStep) Converts() []string {
	var keys []string
	for _, table := range sessionTables {
		for _, column := range sessionColumns {
			keys = append(keys, "agentstate elitea_runtime."+table+"."+column)
		}
	}
	return keys
}

// Units: the delete runs on the other database, so it is not part of the
// transaction that records the unit. A kill between the two repeats the delete,
// which finds the tables empty.
func (s agentSessionsStep) Units(_ context.Context, _ *Env) ([]Unit, error) {
	return []Unit{{Key: "delete", Group: groupShared, Run: func(ctx context.Context, _ pgx.Tx) (map[string]any, error) {
		n, err := deleteSessions(ctx, s.pool)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tables": n}, nil
	}}}, nil
}

func deleteSessions(ctx context.Context, pool *pgxpool.Pool) (int, error) {
	var present []string
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeoutSQL+"'"); err != nil {
			return err
		}
		for _, table := range sessionTables {
			qualified := pgx.Identifier{"elitea_runtime", table}.Sanitize()
			if exists, err := tableExists(ctx, tx, qualified); err != nil {
				return err
			} else if exists {
				present = append(present, qualified)
			}
		}
		if len(present) == 0 {
			return nil
		}
		// One statement: the tables refer to each other, and TRUNCATE accepts
		// that when all of them are named.
		if _, err := tx.Exec(ctx, `TRUNCATE `+strings.Join(present, ", ")); err != nil {
			return fmt.Errorf("delete the sessions: %w", err)
		}
		return nil
	})
	return len(present), err
}
