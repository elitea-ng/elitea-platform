/**
 * `window.admin_ui_config` — the object the Go adminui handler substitutes into
 * `src/entries/admin/index.html` at serve time
 * (`services/elitea-main/internal/api/adminui/handler.go`).
 *
 * It carries the API base, the operator's id, name and e-mail address, and
 * `access`: whether the console may mount at all. It carries NO permission
 * list (ADR-0059 decision 6, R4.9, issue 2623): what the console shows comes
 * from the capability document (`./api/adminConsoleApi`) alone. An earlier
 * handler injected the operator's administration permissions, and before that
 * a hardcoded 37-name list for every caller; neither may come back.
 *
 * `access` is PRESENTATION state, not authorisation. `AdminApp.tsx`'s boot
 * gate reads it to decide whether to mount the router. A caller who spoofed
 * it would see the shell and still have every request refused server-side:
 * every admin route resolves the caller's permissions again.
 */

export type AdminAccess = 'granted' | 'denied' | 'unauthenticated' | 'unavailable';

interface AdminUiConfig {
  readonly vite_server_url?: string;
  readonly vite_base_uri?: string;
  readonly user_id?: string | number;
  readonly user_name?: string;
  readonly user_email?: string;
  /**
   * Whether the console may mount (handler.go `adminUIConfig.Access`): "no
   * administration role", "no / expired session" and "lookup failed" are
   * told apart. Absent when the page was not served by the handler.
   */
  readonly access?: AdminAccess;
}

declare global {
  interface Window {
    admin_ui_config?: AdminUiConfig;
  }
}

const EMPTY: AdminUiConfig = Object.freeze({});

/** Reads the injected config, or an empty object when the page was not served by the Go handler (dev, tests). */
function readAdminUiConfig(): AdminUiConfig {
  return globalThis.window?.admin_ui_config ?? EMPTY;
}

/** The API base the admin bundle talks to. Defaults to the same `/api/v2` the handler injects in production. */
export function adminApiBaseUrl(): string {
  const configured = readAdminUiConfig().vite_server_url;
  return configured !== undefined && configured !== '' ? configured : '/api/v2';
}

/**
 * The signed-in operator's display name for the nav footer.
 *
 * `user_name` is what the Go handler injects (it fills both `user_name` and
 * `user_email` from the session JWT's `email` claim), `user_email` is the
 * fallback for a handler that filled only one, and `'Admin'` is the last resort
 * for dev/tests where nothing was injected. There is no fabricated identity in
 * that chain: the fallback is a generic ROLE word, not a made-up person, and it
 * only ever appears when the page was not served by the handler.
 */
export function adminUiUserName(): string {
  const config = readAdminUiConfig();
  const name = config.user_name ?? config.user_email ?? '';
  return name !== '' ? name : 'Admin';
}

/** The operator's email, when the handler injected one (the account menu's header). */
export function adminUiUserEmail(): string | undefined {
  const email = readAdminUiConfig().user_email;
  return email !== undefined && email !== '' ? email : undefined;
}

/** The operator's user id, when the handler injected one: the theme preference is stored per user. */
export function adminUiUserId(): string | undefined {
  const id = readAdminUiConfig().user_id;
  return id === undefined || id === null || id === '' ? undefined : String(id);
}

/**
 * The handler's stated access reason, or `undefined` when none was injected
 * (dev, tests). An unknown value reads as "denied": fail closed.
 */
export function adminUiAccess(): AdminAccess | undefined {
  const access = readAdminUiConfig().access;
  if (access === undefined) return undefined;
  return access === 'granted' || access === 'unauthenticated' || access === 'unavailable' ? access : 'denied';
}
