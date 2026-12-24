import { identity } from '@/config/identity';
import { routeForMarketplaceLink } from '@/linking/marketplaceLink';
import { routeForSignalLink } from '@/linking/securitySignalLink';
import { parseSurfaceLink, routeForSurfaceLink } from '@/features/surfaces/surfaceLinks';
import { getSession } from '@/state/session';
import type { ObjectId } from '@/api/ids';

/**
 * expo-router hands every URL the OS opens the app with to
 * `src/app/+native-intent.tsx`. The OAuth redirect
 * (`ai.elitea.app:/oauth/callback?code=…`) is not a screen: the system
 * browser session (`openAuthSessionAsync`) consumes it. On Android the same
 * intent also reaches the router, which would otherwise try to open a
 * non-existent `/oauth/callback` route.
 *
 *  - while the app is running: ignore it (null = stay on the current screen);
 *  - as the launch URL (the app was killed during sign-in, the attempt's PKCE
 *    verifier is gone): open the app's start, which routes to sign-in.
 * A widget or Live Activity link (`elitea://surface/…`,
 * src/features/surfaces/surfaceLinks.ts) becomes the screen it names when it
 * belongs to the active workspace (and, for a conversation, the selected
 * project), else the app's start. A Marketplace link (`elitea://marketplace`, the
 * web's `/marketplace/agents/<id>` and the old `/elitea-catalog`, `/agents-hub`
 * addresses) becomes the Marketplace tab or the agent's sheet
 * (src/linking/marketplaceLink.ts). A security signal link
 * (`elitea://security/signals/<id>?scope=…`, ADR-0058 E5.16) becomes the
 * read-only signal screen with its scope (src/linking/securitySignalLink.ts).
 * Every other URL passes through unchanged.
 */
export function rewriteSystemPath(
  path: string,
  initial: boolean,
  session: () => { workspaceId: string | null; hydrated: boolean; projectId?: ObjectId | null } = getSession,
): string | null {
  if (isOAuthRedirect(path)) return initial ? '/' : null;
  const surface = parseSurfaceLink(path);
  if (surface !== null) {
    const { workspaceId, hydrated, projectId = null } = session();
    return routeForSurfaceLink(surface, workspaceId, hydrated, projectId);
  }
  return routeForMarketplaceLink(path) ?? routeForSignalLink(path) ?? path;
}

export function isOAuthRedirect(path: string): boolean {
  const lower = path.toLowerCase();
  const callback = identity.oauthRedirectPath.toLowerCase();
  if (lower.startsWith(`${identity.oauthRedirectScheme.toLowerCase()}:`)) return true;
  const bare = lower.replace(/^\/+/, '/');
  return bare === callback || bare.startsWith(`${callback}?`) || bare.startsWith(`${callback}/`);
}
