package signaltest

// The scheduled chain verifier in the no-content journey (ADR-0058 E3.12,
// issue 2386): an audit trail row whose action holds a marker text is
// changed to another marker text behind the chain triggers, the verifier's
// pass over the audit trail chain raises platform.chain_broken through Main's
// ingester, and the row is put back so the chain verifies again for every
// later producer. The signal names the chain, the partition and the
// sequence; neither the stored nor the changed content may reach it.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

func init() {
	Register(Producer{Name: "chain-verifier", Trigger: triggerChainVerifier})
}

func triggerChainVerifier(ctx context.Context, env Env) ([]string, error) {
	m := env.Markers
	var id int64
	if err := env.DB.QueryRow(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, duration_ms, is_error, entity_name)
VALUES (now() AT TIME ZONE 'UTC', 'api', $1, 1.5, false, $2) RETURNING id`,
		m.PromptText(), m.SecretText()).Scan(&id); err != nil {
		return nil, fmt.Errorf("chain verifier: insert the audit row: %w", err)
	}
	tamper := func(action string) error {
		for _, stmt := range []struct {
			sql  string
			args []any
		}{
			{`ALTER TABLE centry.audit_events DISABLE TRIGGER audit_events_append_only`, nil},
			{`UPDATE centry.audit_events SET action = $1 WHERE id = $2`, []any{action, id}},
			{`ALTER TABLE centry.audit_events ENABLE TRIGGER audit_events_append_only`, nil},
		} {
			if _, err := env.DB.Exec(ctx, stmt.sql, stmt.args...); err != nil {
				return err
			}
		}
		return nil
	}
	if err := tamper(m.ToolResultText()); err != nil {
		return nil, fmt.Errorf("chain verifier: change the audit row: %w", err)
	}
	ids, passErr := chainVerifierPass(ctx, env)
	// Put the row back whatever the pass did: later producers export over
	// an intact chain.
	if err := tamper(m.PromptText()); err != nil {
		return nil, errors.Join(passErr, fmt.Errorf("chain verifier: restore the audit row: %w", err))
	}
	return ids, passErr
}

// chainVerifierPass runs one pass of the production verifier over the audit
// trail chain only and returns the event ids it raised.
func chainVerifierPass(ctx context.Context, env Env) ([]string, error) {
	// The verifier's own log lines name what a check that could not run was;
	// they are in the failure, whatever the process's default logger is.
	var logs bytes.Buffer
	v, err := securitysignal.NewChainVerifier(securitysignal.ChainVerifierConfig{
		DB: env.DB, Ingester: env.Ingester, Logger: slog.New(slog.NewTextHandler(&logs, nil)),
	})
	if err != nil {
		return nil, err
	}
	checks := v.Checks[:0]
	for _, c := range v.Checks {
		if c.Chain == securitysignal.ChainAuditTrail {
			checks = append(checks, c)
		}
	}
	v.Checks = checks
	var ids []string
	raise := v.Raise
	v.Raise = func(ctx context.Context, in securitysignal.Input) error {
		if err := raise(ctx, in); err != nil {
			return err
		}
		ids = append(ids, in.EventID)
		return nil
	}
	result, err := v.Pass(ctx)
	if err != nil {
		return nil, err
	}
	if result.Raised != 1 || result.Errors != 0 {
		return nil, fmt.Errorf("chain verifier: pass %s, want one break raised\nverifier log:\n%s", result, logs.String())
	}
	return ids, nil
}
