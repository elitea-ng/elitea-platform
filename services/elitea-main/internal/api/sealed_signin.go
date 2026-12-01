package api

// The sealed break-glass sign-in page (ADR-0059 decision 5, "Path 2"; story
// R2.7b, issue 2600): the second route that can start an elevation. Like the
// start route of R2.2c it is mounted only when every control of an elevation
// is composed (elevationStartMissing): the store that signs in is built here
// from the SAME event and notice writers the start route uses, never from
// writers of its own. The page is public and outside the authentication
// middleware, and registered by its full path under /auth (auth_paths.go).

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/browserauth"
)

// SealedSignInComposition is what the composition root gives the page; the
// router adds the store from RouterConfig.Pool and RouterConfig.ElevationStart.
type SealedSignInComposition struct {
	Attempts browserauth.AttemptAdmitter
	Clients  browserauth.SealedClientResolver
	Config   browserauth.SealedConfig
}

// mountSealedSignIn mounts the page when it is composed and nothing of an
// elevation's controls is missing, and answers whether it did.
func mountSealedSignIn(r chi.Router, cfg RouterConfig, restrictions *elevationRestrictions) bool {
	if cfg.SealedSignIn == nil {
		return false
	}
	if missing := elevationStartMissing(cfg.ElevationStart, restrictions); len(missing) > 0 {
		slog.Warn("break-glass: the sealed sign-in page is not mounted; a control is missing", "missing", missing)
		return false
	}
	if cfg.Pool == nil {
		slog.Warn("break-glass: the sealed sign-in page is not mounted; no database pool")
		return false
	}
	store, err := browserauth.NewPostgresSealedStore(cfg.Pool, cfg.ElevationStart.Events, cfg.ElevationStart.Notices)
	if err != nil {
		slog.Error("break-glass: the sealed sign-in store could not be composed", "err", err)
		return false
	}
	config := cfg.SealedSignIn.Config
	// The provisional grant switch gates every start, as on the start route
	// (ElevationStartControls.ProvisionalGrants).
	config.Ready = cfg.ElevationStart.ProvisionalGrants
	handler, err := browserauth.NewSealedHandler(store, browserauth.Argon2idHasher{},
		cfg.SealedSignIn.Attempts, cfg.SealedSignIn.Clients, config)
	if err != nil {
		slog.Error("break-glass: the sealed sign-in page could not be composed", "err", err)
		return false
	}
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, http.MethodOptions} {
		r.Method(method, browserauth.SealedSignInPath, handler)
	}
	return true
}
