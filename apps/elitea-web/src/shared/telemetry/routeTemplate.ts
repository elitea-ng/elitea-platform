/**
 * The route template a report names: the matched route's id with the
 * pathless layout segments removed and TanStack's parameter syntax turned
 * into the server's (`$conversationId` -> `:conversationId`, `$` ->
 * `:_splat`). Never the URL the person was on: the template holds no id, no
 * name and no query.
 */
let current: string | undefined;

export function toRouteTemplate(routeId: string): string {
  const segments = routeId
    .split('/')
    .filter((segment) => segment !== '' && !segment.startsWith('_') && !/^\(.*\)$/.test(segment))
    .map((segment) => {
      if (segment === '$') return ':_splat';
      return segment.startsWith('$') ? `:${segment.slice(1)}` : segment;
    });
  return `/${segments.join('/')}`;
}

/** Record the template of the route now shown (App.tsx, on each resolved navigation). */
export function setRouteTemplate(routeId: string | undefined): void {
  current = routeId === undefined ? undefined : toRouteTemplate(routeId);
}

export function currentRouteTemplate(): string | undefined {
  return current;
}
