import { RouterProvider } from '@tanstack/react-router';
import { lazy, Suspense, useEffect, useState } from 'react';

import { clientTraceContextEnabled, getConfig, MissingEnvPage } from '@/shared/config';
import { configureGeneratedClient } from '@/shared/api/generated/mutator';
import { createAuthPopupController } from '@/shared/api/auth';
import { createRealtimeStatusStore, RealtimeStatusContext } from '@/shared/api/sse';
import { authPlaneFromProbeStatus, buildLoginUrl, loginPathForPlane } from '@/shared/api/auth/login-redirect';

import { useSelectedProjectStore } from '@/widgets/app-shell';
import { ThreadGrantField } from '@/features/unattended';
import { ThreadGrantFieldContext } from '@/entities/thread-target';
import { McpConnectionContext } from '@/entities/mcp';

import './desktopLocalPin';
import { isPublicRoutePath } from './public-routes';
import { ImagePolicyBoundary } from './ImagePolicyBoundary';
import { McpConnectionSlot } from './McpConnectionSlot';
import { AppProviders, getAppBasename } from './providers';
import { createAppRouter } from './router';
import { sessionAuthContext, useSessionStore } from './session-store';
import { useClientTelemetry } from './useClientTelemetry';

/**
 * The smallest gap between two primary session probes.
 *
 * `visibilitychange` and `focus` both fire on an ordinary tab switch, so an
 * unthrottled re-check would issue a burst on every window change.
 */
const SESSION_RECHECK_INTERVAL_MS = 60_000;

/** Desktop boot probe backoff: 1 s, 2 s, 4 s, 8 s, then every 15 s. */
function sessionRetryDelay(attempt: number): number {
  return Math.min(15_000, 1000 * 2 ** attempt);
}

/**
 * Applies the signed-in user's server-stored theme, so the web app and the
 * desktop app agree (`./ThemePreferenceSync`). A lazy chunk: it and its API
 * module stay out of the initial bundle, and nothing loads before sign-in.
 */
const ThemePreferenceSync = lazy(() => import('./ThemePreferenceSync'));

/** The same for the server-stored language (`./LanguageSync`). */
const LanguageSync = lazy(() => import('./LanguageSync'));

/** The one-time notice about error reports (ADR-0058 E9.6, `./TelemetryNotice`). */
const TelemetryNotice = lazy(() => import('./TelemetryNotice'));

/**
 * App shell (spec §9.3 units F1/F3/R1/R2).
 *
 * Unit F3 wired the runtime-config gate: when any of the three required
 * config vars is missing or invalid, the shell renders MissingEnvPage
 * instead of the app — parity with old App.jsx:11 (MISSING_ENVS.length > 0
 * ? <EnvMissingPage/> : <RouterProvider/>). Unit R1 wires the TanStack
 * Router `RouterProvider` in on the non-missing branch, preserving that
 * exact gate: the router (and therefore every `beforeLoad` guard) never
 * mounts while required config is absent, matching the old app's ordering
 * exactly (`App.jsx:11` gates BEFORE `<RouterProvider>` construction). Unit
 * R2 preserves this gate unchanged: `MissingEnvPage` still returns BEFORE
 * `AppProviders` — and therefore before theme/i18n/query-client/error
 * boundary — ever mounts.
 *
 * `router` is created once per mount via `useState`'s lazy initializer
 * (not module scope — R-S2 discipline extends to router construction the
 * same way it does to zustand stores: no shared mutable singleton created
 * at import time in a file `app/` also imports).
 *
 * R2 INTEGRATION NOTE (read together with `./router.tsx` and
 * `../routes/__root.tsx`'s headers, both unit R1's files): R1's root route
 * documents wrapping `<Outlet/>` in `Providers` INSIDE `__root.tsx` as one
 * possible integration shape, but `src/routes/**` is R1's exclusive Wave-1
 * ownership (concurrent unit; not this unit's path to edit). `AppProviders`
 * is wired here instead, one level further out, around `<RouterProvider>`
 * itself. This is equivalent in coverage — everything the router renders,
 * including `router.tsx`'s `defaultPendingComponent`/`defaultErrorComponent`
 * (`RoutePending`/`RouteError`) and every route's own component, is a
 * descendant of `<RouterProvider>` and therefore of `AppProviders` — and it
 * needs no change to any file under `src/routes/**` or `src/app/router*`.
 *
 * NOT done here, and flagged rather than silently skipped: `router.tsx`'s
 * `createAppRouter()` does not yet call `basename` on `createRouter()` (spec
 * §7.1 C3), and `<RouterProvider>` below does not override the router's
 * stub `context.auth` (`./router-context.ts`) with a real session-backed
 * one. Both are real integration gaps this unit's task list (QueryClient /
 * ThemeProvider / I18nProvider / error boundary / exposing `getAppBasename`
 * / composing `AppProviders`) does not cover, and both require editing
 * `src/app/router.tsx`, which this unit does not own. `getAppBasename()`
 * (`./providers`) is ready for whoever makes that edit.
 */
export function App() {
  const config = getConfig();
  const [router] = useState(() => createAppRouter());
  const fetchSession = useSessionStore((state) => state.fetchSession);
  const sessionUserId = useSessionStore((state) => state.user?.id);
  // Client error reporting (ADR-0058 E9.3): level, global handlers, route template.
  useClientTelemetry(router, sessionUserId);
  /**
   * The live-channel health store the sidebar connection dot reads (SSE
   * subscriptions report into it; see shared/api/sse/realtimeStatus.ts).
   * Mounted here, not in `AppProviders`: the admin, maintenance and
   * brand-preview entries share `AppProviders` but subscribe to no live
   * channel, so they would ship the store for nothing.
   */
  const [realtimeStatus] = useState(createRealtimeStatusStore);
  /**
   * ONE controller for the whole app lifetime (issue #136 B). A controller
   * created per render would defeat its single-flight slot — `flight` is
   * closure state — so it is built once by a lazy `useState` initializer,
   * the same R-S2 shape `router` above uses. Created before the config gate
   * below because hooks must be unconditional; construction itself touches
   * neither config nor the DOM.
   *
   * `basePath` is trimmed of the trailing slash `VITE_BASE_URI` carries
   * (`/app/`), because the callback path it is concatenated with already
   * starts with one — `/app//auth-callback` is a different URL and would not
   * match ROUTE-001.
   */
  const [authPopup] = useState(() =>
    createAuthPopupController({
      basePath: getAppBasename().replace(/\/$/, ''),
      /**
       * The login entry point differs per authentication plane, and the two
       * planes are mutually exclusive. A popup opened at the OIDC path on a
       * form-auth deployment shows a 404. The callback route therefore never
       * loads, and no result is ever posted. Every request behind the
       * single-flight slot stays pending until the user closes the window.
       *
       * A GETTER, not a value. This initializer runs before the first
       * `fetchSession()` resolves, so `probeStatus` is still undefined here
       * and `authPlaneFromProbeStatus(undefined)` answers `'oidc'`. The
       * getter runs once per flight, by which time the probe has answered.
       */
      loginPath: () =>
        loginPathForPlane(authPlaneFromProbeStatus(useSessionStore.getState().probeStatus)),
    }),
  );

  /**
   * Re-read the permission list when the user switches project, then re-run
   * every active `beforeLoad`.
   *
   * A permission list answers for ONE project. Without this the list read at
   * boot stays attached to the old project. `routes/-guards/requirePermission.ts`
   * then keeps deferring for the rest of the session. The guards go inert
   * again after the first switch.
   *
   * The boot fetch already reads the list for the first selection, so this
   * skips the run before the session is loaded.
   */
  const selectedProjectId = useSelectedProjectStore((state) => state.project?.id);
  const refreshPermissions = useSessionStore((state) => state.refreshPermissions);
  useEffect(() => {
    if (selectedProjectId === undefined) return;
    if (!useSessionStore.getState().loaded) return;
    void refreshPermissions().then(() => router.invalidate());
  }, [selectedProjectId, refreshPermissions, router]);

  /**
   * Re-run the PRIMARY session check when the tab comes back into view.
   *
   * The boot probe answers once. A session that expires while the page is
   * open is never noticed by it, which is the state the 1.60.0 smoke run
   * recorded: the user came back to a tab whose every request failed and
   * nothing moved the browser. The probe is the one call that can say
   * "expired" rather than "this request failed", and the session store
   * navigates on that answer.
   *
   * ONE PROBE PER MINUTE AT MOST. `visibilitychange` and `focus` both fire on
   * an ordinary tab switch, and a user moving between windows would otherwise
   * issue a burst.
   */
  useEffect(() => {
    let lastProbe = 0;
    const recheck = (): void => {
      if (document.visibilityState !== 'visible') return;
      if (!useSessionStore.getState().loaded) return;
      const now = Date.now();
      if (now - lastProbe < SESSION_RECHECK_INTERVAL_MS) return;
      lastProbe = now;
      void fetchSession();
    };
    window.addEventListener('focus', recheck);
    document.addEventListener('visibilitychange', recheck);
    return () => {
      window.removeEventListener('focus', recheck);
      document.removeEventListener('visibilitychange', recheck);
    };
  }, [fetchSession]);

  useEffect(() => {
    let cancelled = false;
    let retry: ReturnType<typeof setTimeout> | undefined;
    const boot = (attempt: number): void => void fetchSession().then(() => {
      if (cancelled) return;
      // Re-run all active beforeLoad guards now that the session is known.
      void router.invalidate();

      // Not logged in -> send the browser to the login form.
      //
      // Without this the app renders `<RoutePending />` forever: nothing gates
      // /app/** at the edge, so an unauthenticated deep link is served the SPA
      // shell, the session probe correctly reports "no session", every route
      // guard fails open, and the index guard returns {kind:'loading'}. The
      // login form was one redirect away and nothing performed it.
      //
      // A full-page assign rather than the router: the login form is served by
      // elitea-main and is outside this SPA's route tree.
      //
      // The PUBLIC routes are exempt — see `./public-routes.ts` for the list
      // and for what each one is. The callback path is one of them: it is
      // where the OIDC popup lands to hand its result back, and it runs while
      // the opener is still unauthenticated by definition, so redirecting it
      // would cancel the flight it completes. The shared conversation page is
      // the other: its whole audience is a link holder with no account, and
      // this redirect used to throw every one of them at a login screen.
      const { user, probeStatus } = useSessionStore.getState();
      if (user !== undefined) return;
      if (isPublicRoutePath(window.location.pathname)) return;

      // Desktop (ADR-0029): no user here means the probe FAILED — the app is
      // only mounted while the host holds a session, and a refused token signs
      // out to the connect screen, which unmounts this. A network that is not
      // up yet at launch or after wake, or a refresh the server could not
      // answer, used to leave `/` on its pending screen for good. Ask again.
      if (import.meta.env.MODE === 'desktop') {
        retry = setTimeout(() => boot(attempt + 1), sessionRetryDelay(attempt));
        return;
      }

      /*
       * A probe that never ANSWERED is not a probe that said "no session".
       *
       * `probeStatus` is `undefined` only for the two `HttpFailure` kinds that
       * carry no status: `network` and `aborted` (`shared/api/http.ts:48-51`).
       * Every real answer has one — 200, 401 and the Form plane's 404 alike.
       *
       * DEFECT this repairs (J20c, webkit). The browser cancels every in-flight
       * request the instant it starts leaving a page. `/auth/info` is
       * issued from this effect, so a reload or a link click during boot aborts
       * it. `fetchSession` then stored `user: undefined`, this continuation ran
       * inside the UNLOADING document, and the assign below fought the
       * navigation already under way. Measured on the E2E stack: `page.reload()`
       * failed with "Frame load interrupted" and the browser landed on the OIDC
       * authorize page instead of the page it was loading. A signed-in user who
       * reloads early was thrown into a re-login.
       *
       * Correction (2026-10): this was not the only thing behind that "Frame
       * load interrupted". The same unload also cancels any lazy ROUTE CHUNK
       * still loading, and TanStack Router answered that chunk error with
       * `window.location.reload()`, which replaced the navigation under way —
       * the more frequent cause in CI traces, now fixed in
       * `shared/lib/chunk-load-guard.ts`. The OIDC-landing half of the
       * measurement is this redirect, and the check below stays for it.
       *
       * Not redirecting is also the right answer away from that race: when the
       * probe cannot reach elitea-main, the login form it would send the browser
       * to is served by that same unreachable elitea-main.
       */
      if (probeStatus === undefined) return;

      const returnTo = window.location.pathname + window.location.search;
      window.location.assign(buildLoginUrl(authPlaneFromProbeStatus(probeStatus), returnTo));
    });
    boot(0);
    return () => {
      cancelled = true;
      clearTimeout(retry);
    };
  }, [fetchSession, router]);

  if (config.status === 'missing') {
    return <MissingEnvPage missing={config.missing} />;
  }

  // Wire the generated API client with the runtime server URL (R2 gap).
  // Called on every render, but idempotent — configureGeneratedClient replaces
  // the singleton in-place, which is fine since the URL never changes at runtime.
  //
  // `reauthenticate` is what makes §5.4 behaviour 2/3 live: without it
  // `http.ts`'s `runReauth()` returns false before doing anything, so
  // `needsReauth()` was dead for every 401/403 in the app and
  // `createAuthPopupController` had no production call site at all (issue
  // #136 B). Passing the CONTROLLER's method (not a fresh flight per client)
  // keeps single-flight intact across the re-configurations this render-time
  // call performs.
  configureGeneratedClient({
    baseUrl: config.config.vite_server_url,
    // Called through the controller rather than passed as a bare method
    // reference: the flight slot is closure state on that one object, so it
    // must stay the receiver (and `typescript(unbound-method)` says so too).
    reauthenticate: () => authPopup.reauthenticate(),
    // The deployment's `client_trace_context` switch (ADR-0058 E8.13a).
    tracingEnabled: clientTraceContextEnabled(),
  });

  return (
    <AppProviders>
      {sessionUserId !== undefined && (
        <Suspense fallback={null}>
          <ThemePreferenceSync key={sessionUserId} userId={String(sessionUserId)} />
          <LanguageSync key={`lang-${String(sessionUserId)}`} />
          <TelemetryNotice router={router} />
        </Suspense>
      )}
      <RealtimeStatusContext.Provider value={realtimeStatus}>
        {/* The grant field of a schedule or a webhook on a handed-off thread: see `entities/thread-target`'s `threadGrantSlot.ts`. */}
        <ThreadGrantFieldContext.Provider value={ThreadGrantField}>
          {/* Which hosts markdown images load from (ADR-0058 E3.11b): see `./ImagePolicyBoundary`. */}
          {/* An MCP's connection state and Log in where it is used: see `entities/mcp`'s `mcpConnectionSlot.ts`. */}
          <McpConnectionContext.Provider value={McpConnectionSlot}>
            <ImagePolicyBoundary enabled={sessionUserId !== undefined}>
              <RouterProvider router={router} context={{ auth: sessionAuthContext }} />
            </ImagePolicyBoundary>
          </McpConnectionContext.Provider>
        </ThreadGrantFieldContext.Provider>
      </RealtimeStatusContext.Provider>
    </AppProviders>
  );
}
