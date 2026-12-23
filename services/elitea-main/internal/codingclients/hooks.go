package codingclients

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// RevokeOnSwitchOff revokes every session of a coding resource that the section
// just closed (ADR-0064 A2.11): the project MCP sessions of every project, or
// the model endpoint's, with the reason setting_off. Administration sessions
// and the other resource are untouched. The resources read the section on
// every call, so they are closed whether or not this ran; it can fail after the
// save has committed, and RevokeBeforeSwitchOn then removes what is left.
func RevokeOnSwitchOff(store *nativeauth.Store, logger *slog.Logger) Hook {
	return func(ctx context.Context, narrowing Narrowing) error {
		if store == nil {
			return nil
		}
		var errs []error
		for _, kind := range narrowing.Kinds() {
			revoked, err := store.RevokeKind(ctx, kind)
			if err != nil {
				errs = append(errs, fmt.Errorf("revoke the %s sessions: %w", kind, err))
				continue
			}
			if logger != nil {
				logger.InfoContext(ctx, "a coding resource was switched off; its sessions are revoked",
					"resource", string(kind), "sessions", revoked)
			}
		}
		return errors.Join(errs...)
	}
}

// RevokeBeforeSwitchOn revokes every session of a resource that a save is about
// to open, inside that save: no session from before a switch-off ever works
// again. An error keeps the resource closed.
func RevokeBeforeSwitchOn(store *nativeauth.Store) EnableHook {
	return func(ctx context.Context, tx pgx.Tx, opening Opening) error {
		if store == nil {
			return nil
		}
		for _, kind := range opening.Kinds() {
			if _, err := store.RevokeKindTx(ctx, tx, kind); err != nil {
				return err
			}
		}
		return nil
	}
}
