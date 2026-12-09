import { useRouter } from '@tanstack/react-router';

import { normalizeBasename } from './basename';

/**
 * The address a plain `<a href>` (or `window.open`) needs for an in-app path.
 *
 * A router `<Link>` adds the deployment's base path itself; a raw `href` does
 * not. A deployed build mounts the SPA under `/app`, so a raw
 * `/credentials/create-credential/github` left the SPA and the server answered
 * 404 (issue 3389). A path that already carries the base path is returned as is.
 */
export function withRouterBasepath(basepath: string | undefined, path: string): string {
  const base = normalizeBasename(basepath ?? '');
  if (base === '' || path === base || path.startsWith(`${base}/`)) return path;
  return `${base}${path.startsWith('/') ? path : `/${path}`}`;
}

/** {@link withRouterBasepath} with the mounted router's own base path; outside a router the path is returned unchanged. */
export function useInAppHref(path: string): string {
  // `useRouter` returns undefined outside a RouterProvider (its type does not say so).
  const router = useRouter({ warn: false }) as ReturnType<typeof useRouter> | undefined;
  return withRouterBasepath(router?.basepath, path);
}
