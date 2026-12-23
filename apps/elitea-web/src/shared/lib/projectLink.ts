import { getConfig } from '@/shared/config';

import { normalizeBasename } from './basename';

/**
 * A link to an entity that names ITS project (#2148).
 *
 * The selected project lives in the browser (session/local storage), not in the
 * URL, so a bare `/toolkits/all/12` opens the toolkit in whatever project the
 * reader has selected: a link copied from project A opened from project B lands
 * on B's toolkit 12 (or a blank page). The router already owns the answer: a
 * path under `/{projectId}/...` is the project switcher (`routes/$projectId.$`),
 * which selects that project and reloads on the same path without the segment.
 * So the shareable form is `{origin}{basename}/{projectId}{path}`.
 */
export interface ProjectLinkParts {
  /** The origin the link is opened on (`window.location.origin` in a browser). */
  readonly origin: string;
  /** The router basepath (`''` in dev, `/app` or `/app/` in a deployed build). */
  readonly basename: string;
  readonly projectId: string;
  /** The page's own path, with or without the basename already in front. */
  readonly pathname: string;
  readonly search?: string;
  readonly hash?: string;
}

export function buildProjectLink({ origin, basename, projectId, pathname, search = '', hash = '' }: ProjectLinkParts): string {
  const base = normalizeBasename(basename);
  const inApp = base !== '' && (pathname === base || pathname.startsWith(`${base}/`)) ? pathname.slice(base.length) : pathname;
  const path = inApp.startsWith('/') ? inApp : `/${inApp}`;
  const projectPrefix = `/${encodeURIComponent(projectId)}`;
  // A page already addressed through the project segment keeps it once.
  const alreadyScoped = path === projectPrefix || path.startsWith(`${projectPrefix}/`);
  const scoped = alreadyScoped ? path : `${projectPrefix}${path === '/' ? '' : path}`;
  return `${origin}${base}${scoped}${search}${hash}`;
}

/** Where a deployment serves the web app (`WebPrefixes` in `internal/api/webedge`). */
const WEB_APP_BASE = '/app';

function deploymentOrigin(serverUrl: string): string | undefined {
  try {
    return new URL(serverUrl).origin;
  } catch {
    return undefined;
  }
}

/** Where the app is opened: this page's origin, or the deployment's when the app is the desktop shell, which has none of its own (`tauri://`). */
function appPlace(): { readonly origin: string; readonly basename: string } {
  const config = getConfig();
  const deployment = config.status === 'ok' ? config.config : undefined;
  if (import.meta.env.MODE === 'desktop' && deployment !== undefined) {
    const origin = deploymentOrigin(deployment.vite_server_url);
    // The bundled desktop app is served from `/`; the deployment serves the web app under `/app`.
    if (origin !== undefined) return { origin, basename: WEB_APP_BASE };
  }
  return { origin: window.location.origin, basename: import.meta.env.DEV || deployment === undefined ? '' : deployment.vite_base_uri };
}

/** The link to a path of the app that names its own project; `null` before the deployment is configured. */
export function appPageLink(path: string): string | null {
  if (getConfig().status !== 'ok') return null;
  const { origin, basename } = appPlace();
  return `${origin}${normalizeBasename(basename)}${path}`;
}

/**
 * The link to the page the reader is on, in project `projectId`. The desktop
 * shell has no browser origin of its own (`tauri://`), so it shares the
 * deployment's address instead. Without a project the page's own address is
 * the best there is.
 */
export function currentPageProjectLink(projectId: string | undefined): string {
  const { href, pathname, search, hash } = window.location;
  if (projectId === undefined || projectId === '') return href;
  return buildProjectLink({ ...appPlace(), projectId, pathname, search, hash });
}
