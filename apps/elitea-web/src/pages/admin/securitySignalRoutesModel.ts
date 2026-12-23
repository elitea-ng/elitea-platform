/**
 * The pure half of the notification routes editor (ADR-0058 decision 9,
 * E5.6d, issue 2673): the form of one route, the request body it sends,
 * what the server would refuse, and what a change weakens.
 *
 * Both checks mirror the server, which judges again:
 *  - `floorProblems` is `securitysignal.ValidateFloorRoute` through
 *    `notify.CheckFloorRoute`: the default route stays enabled, sends every
 *    floor-type signal, keeps recipients (its recipients by permission
 *    unchanged) and is not limited to projects or categories.
 *  - `routeWeakening` is `notify.RouteWeakening`: switching a route off or
 *    leaving it with nobody is `route_removed`; a higher threshold, a
 *    narrower filter, floor types or derived signals dropped, fewer
 *    recipients or channels, or a lower rate cap is `route_narrowed`.
 */
import type { SecuritySignalRoute, SecuritySignalRouteWrite } from './api/securitySignalRoutesApi';
import { wireId, type ProjectId } from '@elitea/client-core/ids';

export const ROUTE_SEVERITIES = ['low', 'medium', 'high', 'critical'] as const;
export const ROUTE_CONFIDENCES = ['low', 'medium', 'high'] as const;
/** The deliverable channels (mobile_push is reserved until its delivery exists). */
export const ROUTE_CHANNELS = ['bell', 'email', 'email_digest', 'web_push'] as const;
/** The categories offered; the field also takes another. */
export const ROUTE_CATEGORIES = ['access', 'content', 'data', 'derived', 'egress', 'platform', 'tool'] as const;
const RATE_CAP_MIN = 1;
const RATE_CAP_MAX = 1000;
const NAME_MAX = 128;

export type RecipientKind = 'permission' | 'roles' | 'users';

/** The editor's fields; the rate cap as typed. */
export interface RouteForm {
  readonly name: string;
  readonly enabled: boolean;
  readonly minSeverity: string;
  readonly minConfidence: string;
  readonly categories: readonly string[];
  readonly projectIds: readonly ProjectId[];
  readonly includeFloorTypes: boolean;
  readonly includeDerived: boolean;
  readonly recipientKind: RecipientKind;
  readonly permission: string;
  readonly roles: readonly string[];
  readonly userIds: readonly number[];
  readonly channels: readonly string[];
  readonly rateCap: string;
}

/** Why the form cannot be sent, by field; empty when it can. */
export type RouteProblem =
  | 'name'
  | 'recipients'
  | 'channels'
  | 'rate_cap'
  | 'floor_enabled'
  | 'floor_types'
  | 'floor_recipients'
  | 'floor_permission'
  | 'floor_projects'
  | 'floor_categories';

export type RouteWeakeningKind = 'route_removed' | 'route_narrowed';

/** A new route: the default's shape without the floor types, reaching nobody until recipients are named. */
export const NEW_ROUTE_FORM: RouteForm = {
  name: '',
  enabled: true,
  minSeverity: 'high',
  minConfidence: 'medium',
  categories: [],
  projectIds: [],
  includeFloorTypes: false,
  includeDerived: true,
  recipientKind: 'roles',
  permission: '',
  roles: [],
  userIds: [],
  channels: ['bell'],
  rateCap: '20',
};

export function formOfRoute(route: SecuritySignalRoute): RouteForm {
  const r = route.recipients;
  return {
    name: route.name,
    enabled: route.enabled,
    minSeverity: route.min_severity,
    minConfidence: route.min_confidence,
    categories: route.categories,
    projectIds: route.project_ids,
    includeFloorTypes: route.include_floor_types,
    includeDerived: route.include_derived,
    recipientKind: r.kind,
    permission: r.permission ?? '',
    roles: r.roles,
    userIds: r.user_ids,
    channels: route.channels,
    rateCap: String(route.rate_cap_per_hour),
  };
}

function rateCapOf(raw: string): number | undefined {
  const trimmed = raw.trim();
  if (!/^\d{1,4}$/.test(trimmed)) return undefined;
  const value = Number(trimmed);
  return value < RATE_CAP_MIN || value > RATE_CAP_MAX ? undefined : value;
}

/** The body a valid form sends; the digest hour is kept as stored (null). */
export function bodyOfForm(form: RouteForm): SecuritySignalRouteWrite {
  return {
    name: form.name.trim(),
    enabled: form.enabled,
    min_severity: form.minSeverity as SecuritySignalRouteWrite['min_severity'],
    min_confidence: form.minConfidence as SecuritySignalRouteWrite['min_confidence'],
    categories: [...form.categories],
    project_ids: form.projectIds.map((id) => wireId(id)),
    include_floor_types: form.includeFloorTypes,
    include_derived: form.includeDerived,
    recipients: {
      kind: form.recipientKind,
      permission: form.recipientKind === 'permission' ? form.permission : null,
      roles: form.recipientKind === 'roles' ? [...form.roles] : [],
      user_ids: form.recipientKind === 'users' ? [...form.userIds] : [],
    },
    channels: [...form.channels] as SecuritySignalRouteWrite['channels'],
    rate_cap_per_hour: rateCapOf(form.rateCap) ?? RATE_CAP_MIN,
    digest_hour_utc: null,
  };
}

function reachesNobody(form: RouteForm): boolean {
  if (form.recipientKind === 'roles') return form.roles.length === 0;
  if (form.recipientKind === 'users') return form.userIds.length === 0;
  return form.permission.trim() === '';
}

/** What the default route may not lose (`ValidateFloorRoute`). */
function floorProblems(before: SecuritySignalRoute, form: RouteForm): RouteProblem[] {
  const permission = before.recipients.kind === 'permission' ? (before.recipients.permission ?? '') : '';
  const checks: readonly [RouteProblem, boolean][] = [
    ['floor_enabled', !form.enabled],
    ['floor_types', !form.includeFloorTypes],
    // The floor check counts a permission or named users; roles count as nobody.
    ['floor_recipients', reachesNobody(form) || form.recipientKind === 'roles'],
    ['floor_permission', permission !== '' && (form.recipientKind !== 'permission' || form.permission !== permission)],
    ['floor_projects', form.projectIds.length > 0],
    ['floor_categories', form.categories.length > 0],
  ];
  return checks.filter(([, failed]) => failed).map(([problem]) => problem);
}

/** Every reason the form cannot be sent: field bounds, then the default route's floor. */
export function routeProblems(before: SecuritySignalRoute | undefined, form: RouteForm): RouteProblem[] {
  const problems: RouteProblem[] = [];
  const name = form.name.trim();
  if (name === '' || name.length > NAME_MAX) problems.push('name');
  if (reachesNobody(form) && before?.is_default !== true) problems.push('recipients');
  if (form.channels.length === 0) problems.push('channels');
  if (rateCapOf(form.rateCap) === undefined) problems.push('rate_cap');
  if (before?.is_default === true) problems.push(...floorProblems(before, form));
  return problems;
}

function rank(list: readonly string[], value: string): number {
  return list.indexOf(value);
}

function covers<T>(have: readonly T[], need: readonly T[]): boolean {
  return need.every((entry) => have.includes(entry));
}

/** A filter (empty is everything) that now admits less. */
function narrowsFilter<T>(before: readonly T[], after: readonly T[]): boolean {
  if (after.length === 0) return false;
  return before.length === 0 || !covers(after, before);
}

function recipientsCover(before: RouteForm, after: RouteForm): boolean {
  if (before.recipientKind !== after.recipientKind) return false;
  if (before.recipientKind === 'permission') return before.permission === after.permission;
  if (before.recipientKind === 'roles') return covers(after.roles, before.roles);
  return covers(after.userIds, before.userIds);
}

function narrows(b: RouteForm, a: RouteForm): boolean {
  return [
    rank(ROUTE_SEVERITIES, a.minSeverity) > rank(ROUTE_SEVERITIES, b.minSeverity),
    rank(ROUTE_CONFIDENCES, a.minConfidence) > rank(ROUTE_CONFIDENCES, b.minConfidence),
    narrowsFilter(b.categories, a.categories),
    narrowsFilter(b.projectIds, a.projectIds),
    b.includeFloorTypes && !a.includeFloorTypes,
    b.includeDerived && !a.includeDerived,
    !recipientsCover(b, a),
    !covers(a.channels, b.channels),
    (rateCapOf(a.rateCap) ?? 0) < (rateCapOf(b.rateCap) ?? 0),
  ].some(Boolean);
}

/** What saving `after` (undefined: deleting) would weaken; nothing for a new route. */
export function routeWeakening(before: SecuritySignalRoute | undefined, after: RouteForm | undefined): RouteWeakeningKind | undefined {
  if (before === undefined) return undefined;
  const was = formOfRoute(before);
  if (!was.enabled || reachesNobody(was)) return undefined;
  if (after === undefined || !after.enabled || reachesNobody(after)) return 'route_removed';
  return narrows(was, after) ? 'route_narrowed' : undefined;
}
