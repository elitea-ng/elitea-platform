package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/libs/go/routines"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/authcomposition"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/freshauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/identityrepo"
)

// freshSignInPlanes are the single sign-on handlers the fresh sign-in asks
// whether they can serve. They are set once, before Main serves, after the
// handlers exist; the primitive is built before them because the Form plane
// takes it too.
type freshSignInPlanes struct {
	oidc *v2auth.OIDCHandler
	saml *v2auth.SAMLHandler
}

// freshSignInAtBoot builds the fresh sign-in primitive of the administration
// MCP approval page (ADR-0064, issue 3835). Without a pool there is none: the
// routes then answer that the sign-in is not available.
//
// A method is offered only where Main itself runs that sign-in: the single
// sign-on plane that was mounted at boot with a provider that can serve now,
// or the Form plane while its routes are mounted. Nothing a proxy in front of
// Main says about a person is read as proof, so a deployment whose people sign
// in only through such a proxy is refused (freshauth.ErrNotOffered) rather than
// guessed at. A Form flow is refused while break_glass.refuse_form_admin
// applies.
func freshSignInAtBoot(pool *pgxpool.Pool, planes *freshSignInPlanes) (*freshauth.Service, error) {
	if pool == nil {
		return nil, nil
	}
	store, err := freshauth.NewPostgresStore(pool)
	if err != nil {
		return nil, fmt.Errorf("compose the fresh sign-in store: %w", err)
	}
	service, err := freshauth.New(store,
		freshauth.WithOffered(func(ctx context.Context, method freshauth.Method) bool {
			signIn := adminaccess.CurrentSignInPlanes()
			switch method {
			case freshauth.MethodOIDC:
				return signIn.SingleSignOnMounted && planes.oidc.FreshOffered(ctx)
			case freshauth.MethodSAML:
				return signIn.SingleSignOnMounted && planes.saml.FreshOffered(ctx)
			case freshauth.MethodForm:
				return signIn.FormSignInServed()
			default:
				return false
			}
		}),
		freshauth.WithFormRefusal(func(ctx context.Context) (bool, error) {
			return adminaccess.FormAdministrationRefused(ctx, pool)
		}),
		freshauth.WithPerson(func(ctx context.Context, user objectids.UserID) (bool, error) {
			return identityrepo.PersonCanSignIn(ctx, pool, user)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("compose the fresh sign-in primitive: %w", err)
	}
	return service, nil
}

// freshSignInHousekeepingID is the routine on the admin Schedules page.
const freshSignInHousekeepingID = "main.fresh_sign_in_housekeeping"

// startFreshSignInHousekeeping runs the routine that removes the fresh
// sign-in flows that ended a day ago, whatever became of them. Without a
// primitive (no pool) there is nothing to clean.
func startFreshSignInHousekeeping(
	ctx context.Context, pool *pgxpool.Pool, service *freshauth.Service, logger *slog.Logger,
) {
	if pool == nil || service == nil {
		return
	}
	loop := &routines.Loop{
		Backend: routines.NewStore(pool),
		Def: routines.Definition{
			ID:              freshSignInHousekeepingID,
			Owner:           routines.OwnerMain,
			Description:     "Removes the records of requests to sign in again that ended a day ago.",
			DefaultSchedule: "1h",
			MinInterval:     time.Minute,
		},
		Logger: logger,
	}
	go loop.Run(ctx, func(ctx context.Context) (string, error) {
		removed, err := service.Housekeep(ctx)
		if removed > 0 {
			logger.Info("fresh sign-in housekeeping pass", "removed", removed)
		}
		if missingRelation(err) {
			// A database the shared migrations have not reached yet holds none.
			return routines.OutcomeOK, nil
		}
		if err != nil {
			logger.Error("fresh sign-in housekeeping pass failed", "err", err)
			return routines.OutcomeError, err
		}
		return routines.OutcomeOK, nil
	})
}

// freshSessionsOf answers the browser sessions a request presents, for the
// approval page of a critical plan: the single sign-on session cookie and, when
// the Form plane serves, its own.
func freshSessionsOf(graph *authcomposition.FormGraph) func(*http.Request) []string {
	return func(r *http.Request) []string {
		presented := freshauth.PresentedSessions(r, browsersession.CookieName)
		if graph != nil {
			if sessions := graph.FormSessions(); sessions != nil {
				presented = append(presented, sessions.PresentedSessions(r)...)
			}
		}
		return presented
	}
}
