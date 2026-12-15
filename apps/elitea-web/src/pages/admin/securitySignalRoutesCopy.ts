/**
 * The words of the notification routes editor (E5.6d, issue 2673): why a
 * form cannot be saved, the weakening a change raises, the channels, and
 * who a route reaches.
 */
import { t } from '@/shared/i18n';

import type { SecuritySignalRoute } from './api/securitySignalRoutesApi';
import type { RouteProblem, RouteWeakeningKind } from './securitySignalRoutesModel';

export function routeProblemText(problem: RouteProblem): string {
  switch (problem) {
    case 'name':
      return t('pages.admin.securityRoutes.problem.name', 'Give the route a name of at most 128 characters.');
    case 'recipients':
      return t('pages.admin.securityRoutes.problem.recipients', 'Name at least one recipient.');
    case 'channels':
      return t('pages.admin.securityRoutes.problem.channels', 'Choose at least one channel.');
    case 'rate_cap':
      return t('pages.admin.securityRoutes.problem.rateCap', 'The rate cap is a whole number from 1 to 1000.');
    case 'floor_enabled':
      return t('pages.admin.securityRoutes.problem.floorEnabled', 'The default route cannot be switched off: floor-type signals would reach nobody.');
    case 'floor_types':
      return t('pages.admin.securityRoutes.problem.floorTypes', 'The default route must send every floor-type signal.');
    case 'floor_recipients':
      return t('pages.admin.securityRoutes.problem.floorRecipients', 'The default route must reach holders of a permission or named people.');
    case 'floor_permission':
      return t('pages.admin.securityRoutes.problem.floorPermission', 'The permission whose holders the default route reaches cannot change.');
    case 'floor_projects':
      return t('pages.admin.securityRoutes.problem.floorProjects', 'The default route cannot be limited to projects.');
    case 'floor_categories':
      return t('pages.admin.securityRoutes.problem.floorCategories', 'The default route cannot be limited to categories.');
  }
}

export function routeWeakeningText(kind: RouteWeakeningKind): string {
  return kind === 'route_removed'
    ? t('pages.admin.securityRoutes.weaken.removed', 'This route stops sending notifications. Saving raises a platform.control_disabled signal (route_removed).')
    : t('pages.admin.securityRoutes.weaken.narrowed', 'This route sends fewer notifications or to fewer people. Saving raises a platform.control_disabled signal (route_narrowed).');
}

export function channelLabel(channel: string): string {
  switch (channel) {
    case 'bell':
      return t('pages.admin.securityRoutes.channel.bell', 'Bell');
    case 'email':
      return t('pages.admin.securityRoutes.channel.email', 'E-mail');
    case 'email_digest':
      return t('pages.admin.securityRoutes.channel.emailDigest', 'Daily e-mail digest');
    case 'web_push':
      return t('pages.admin.securityRoutes.channel.webPush', 'Browser push');
    default:
      return channel;
  }
}

/** Who a route reaches, in words; named people by count (a reader gets the count only; an editor sees their names in the form). */
export function recipientsText(route: SecuritySignalRoute): string {
  const r = route.recipients;
  if (r.kind === 'permission') {
    return t('pages.admin.securityRoutes.recipients.permission', 'Holders of {{permission}}', { permission: r.permission ?? '' });
  }
  if (r.kind === 'roles') {
    return t('pages.admin.securityRoutes.recipients.roles', 'Roles: {{roles}}', { roles: r.roles.join(', ') });
  }
  return t('pages.admin.securityRoutes.recipients.users', '{{count}} named people', { count: r.user_count ?? r.user_ids.length });
}

/** The rule every recipient is held to (the dispatcher's visibility check). */
export function recipientVisibilityText(): string {
  return t(
    'pages.admin.securityRoutes.visibility',
    'A recipient is told only about signals they may see: a holder of security.signals.view sees every signal; anyone else only signals of projects where they hold security.signals.project.view, and never platform signals.',
  );
}
