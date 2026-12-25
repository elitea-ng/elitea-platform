package main

// `elitea-main break-glass issue | list | revoke`: the sealed credentials
// (ADR-0059 decision 5, "Path 2"; story R2.6a, issue 2520). The store is
// internal/adminaccess/sealed.go; the group and the exit codes are
// break_glass.go's.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// breakGlassIssueTx issues one credential and answers the lines that show
// it. The lines are printed after the commit, and only there: the secret is
// in no log line, no event and no row.
func breakGlassIssueTx(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, req breakGlassRequest, at time.Time) ([]string, error) {
	issue := adminaccess.SealedIssue{
		Level: req.level, Label: req.label, Split: req.split, At: at, Lifetime: req.lifetime,
		Ticket: req.ticket, Unbound: req.unbound, Source: securityaudit.ElevationSourceOperator,
	}
	holder := "the reserved account " + adminaccess.ReservedBreakGlassEmail
	if !req.unbound {
		person, err := resolveAdminRoleUser(ctx, tx, req.user)
		if err != nil {
			return nil, err
		}
		if person.suspended {
			return nil, refusedError("%s is suspended; a sealed credential is bound to an active account", person.label())
		}
		issue.UserID, holder = person.id, person.label()
	}
	issued, err := adminaccess.IssueSealedCredential(ctx, tx, appender, issue)
	switch {
	case errors.Is(err, adminaccess.ErrSealedCredentialPerson):
		return nil, refusedError("%s is not an active account", holder)
	case errors.Is(err, adminaccess.ErrSealedCredentialReserved):
		return nil, refusedError("%s is the reserved break-glass account: issue its credentials with --unbound", holder)
	case errors.Is(err, adminaccess.ErrReservedAccountUnusable):
		return nil, refusedError("%s is suspended or holds a role, so it cannot take an unbound credential", holder)
	case err != nil:
		return nil, err
	}
	lines := []string{
		fmt.Sprintf("issued sealed credential %s for %s at the level %s, expires %s%s%s",
			issued.ID, holder, issued.Level, issued.ExpiresAt.UTC().Format(time.RFC3339), labelSuffix(issued.Label),
			ticketSuffix(req.ticket)),
	}
	if issued.ReservedAccountCreated {
		lines = append(lines, fmt.Sprintf("created the reserved account %s (user %d) with no role",
			adminaccess.ReservedBreakGlassEmail, issued.UserID))
	}
	lines = append(lines, "It is shown this once and stored only as a digest: seal it now. Revoke it with `"+
		breakGlassCommand+" "+breakGlassRevoke+" "+issued.ID.String()+"`.")
	if !issued.Split {
		return append(lines, issued.Credential()), nil
	}
	first, second := issued.Halves()
	return append(lines,
		"Split knowledge: give each half to a different custodian. The sign-in page asks for the selector and both halves.",
		"selector: "+adminaccess.SealedCredentialPrefix+issued.Selector,
		"half 1: "+first,
		"half 2: "+second,
	), nil
}

func ticketSuffix(ticket string) string {
	if ticket == "" {
		return ""
	}
	return ", ticket " + ticket
}

func labelSuffix(label string) string {
	if label == "" {
		return ""
	}
	return fmt.Sprintf(", label %q", label)
}

// breakGlassListTx lists every credential and records the read.
func breakGlassListTx(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, at time.Time) ([]string, error) {
	credentials, err := adminaccess.ListSealedCredentials(ctx, tx, appender, adminaccess.SealedList{
		Source: securityaudit.ElevationSourceOperator,
	})
	if err != nil {
		return nil, err
	}
	if len(credentials) == 0 {
		return []string{"no sealed credential"}, nil
	}
	ids := make([]objectids.UserID, 0, len(credentials))
	for _, credential := range credentials {
		ids = append(ids, credential.UserID)
	}
	emails := map[objectids.UserID]string{}
	rows, err := tx.Query(ctx, `SELECT id, COALESCE(email, '') FROM public.auth_core__user WHERE id = ANY($1::uuid[])`, objectids.PGs(ids))
	if err != nil {
		return nil, fmt.Errorf("read the people of the credentials: %w", err)
	}
	var id objectids.UserID
	var email string
	if _, err := pgx.ForEachRow(rows, []any{&id, &email}, func() error { emails[id] = email; return nil }); err != nil {
		return nil, fmt.Errorf("read the people of the credentials: %w", err)
	}
	lines := make([]string, 0, len(credentials))
	for _, c := range credentials {
		line := fmt.Sprintf("%s %s level=%s user=%s <%s> split=%t issued=%s expires=%s",
			c.ID, c.State(at), c.Level, c.UserID, emails[c.UserID], c.Split,
			c.IssuedAt.UTC().Format(time.RFC3339), c.ExpiresAt.UTC().Format(time.RFC3339))
		if !c.UsedAt.IsZero() {
			line += " used=" + c.UsedAt.UTC().Format(time.RFC3339)
		}
		if !c.RevokedAt.IsZero() {
			line += " revoked=" + c.RevokedAt.UTC().Format(time.RFC3339)
		}
		if c.Label != "" {
			line += fmt.Sprintf(" label=%q", c.Label)
		}
		lines = append(lines, line)
	}
	return lines, nil
}

// breakGlassRevokeTx revokes every id, or refuses the whole command.
func breakGlassRevokeTx(ctx context.Context, tx pgx.Tx, appender securityaudit.Appender, ids []uuid.UUID, at time.Time) ([]string, error) {
	lines := make([]string, 0, len(ids))
	for _, id := range ids {
		revoked, changed, err := adminaccess.RevokeSealedCredential(ctx, tx, appender, adminaccess.SealedRevoke{
			ID: id, At: at, Source: securityaudit.ElevationSourceOperator,
		})
		switch {
		case errors.Is(err, adminaccess.ErrSealedCredentialNotFound):
			return nil, refusedError("no sealed credential %s", id)
		case err != nil:
			return nil, err
		case !changed:
			return nil, refusedError("sealed credential %s is already %s", id, strings.ToLower(revoked.State(at)))
		}
		lines = append(lines, fmt.Sprintf("revoked sealed credential %s of user %d at %s",
			revoked.ID, revoked.UserID, revoked.RevokedAt.UTC().Format(time.RFC3339)))
	}
	return lines, nil
}
