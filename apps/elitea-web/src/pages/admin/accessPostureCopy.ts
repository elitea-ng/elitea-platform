/**
 * The words of the access posture list (R2.14c, issue 2608): the title of
 * each check, keyed by the check id the server sends (its `text_key` is
 * `admin.access.posture.<id>`), and the names of the severities. The finding
 * itself, with its facts, is the server's `text`.
 *
 * A check this build does not know has no title here: the list then shows
 * its id and severity, so a new server check is never invisible.
 */
import { t } from '@/shared/i18n';

import type { PostureSeverity } from './api/adminAccessPostureApi';

function checkTitles(): Readonly<Record<string, string>> {
  return {
    no_emergency_path: t('pages.admin.access.posture.check.no_emergency_path', 'An emergency path exists'),
    break_glass_approval_off: t('pages.admin.access.posture.check.break_glass_approval_off', 'Break-glass approval is on'),
    sealed_without_trusted_proxies: t(
      'pages.admin.access.posture.check.sealed_without_trusted_proxies',
      'The sealed sign-in page can tell clients apart',
    ),
    sealed_credential_expired: t(
      'pages.admin.access.posture.check.sealed_credential_expired',
      'No sealed credential is past its lifetime',
    ),
    no_notice_channel: t('pages.admin.access.posture.check.no_notice_channel', 'Break-glass notices can be sent'),
    builtin_name_collision: t(
      'pages.admin.access.posture.check.builtin_name_collision',
      'Built-in role names belong to built-in roles',
    ),
    builtin_set_drift: t('pages.admin.access.posture.check.builtin_set_drift', 'Built-in roles hold their defined sets'),
    break_glass_too_few_approvers: t(
      'pages.admin.access.posture.check.break_glass_too_few_approvers',
      'Two or more people can approve break-glass',
    ),
    break_glass_no_independent_reviewer: t(
      'pages.admin.access.posture.check.break_glass_no_independent_reviewer',
      'Someone outside the administrators can review break-glass',
    ),
    unreviewed_elevations: t(
      'pages.admin.access.posture.check.unreviewed_elevations',
      'Every recent elevation was reviewed or acknowledged',
    ),
    sealed_credential_expiring: t(
      'pages.admin.access.posture.check.sealed_credential_expiring',
      'No sealed credential expires within 30 days',
    ),
    unbound_sealed_credential: t(
      'pages.admin.access.posture.check.unbound_sealed_credential',
      'Sealed credentials are bound to named people',
    ),
    inherit_tokens: t('pages.admin.access.posture.check.inherit_tokens', 'No token has inherit administration access'),
    custom_role_legacy_permission: t(
      'pages.admin.access.posture.check.custom_role_legacy_permission',
      'No custom role holds a legacy permission',
    ),
    legacy_system_role_held: t('pages.admin.access.posture.check.legacy_system_role_held', 'Nobody holds the legacy role system'),
    initial_global_admins_configured: t(
      'pages.admin.access.posture.check.initial_global_admins_configured',
      'The initial global administrators list is not left behind',
    ),
    sealed_without_network_range: t(
      'pages.admin.access.posture.check.sealed_without_network_range',
      'Network range of the sealed sign-in page',
    ),
    super_admin_holders: t('pages.admin.access.posture.check.super_admin_holders', 'Standing global administrators'),
    legacy_system_role_exists: t('pages.admin.access.posture.check.legacy_system_role_exists', 'The legacy role system'),
    legacy_format_tokens: t(
      'pages.admin.access.posture.check.legacy_format_tokens',
      'Personal access tokens in the legacy format',
    ),
    plaintext_provider_credentials: t(
      'pages.admin.access.posture.check.plaintext_provider_credentials',
      'AI provider credentials are kept in the vault',
    ),
    reserved_named_buckets: t(
      'pages.admin.access.posture.check.reserved_named_buckets',
      'Buckets under reserved names',
    ),
    object_encryption_off: t('pages.admin.access.posture.check.object_encryption_off', 'Private files are encrypted'),
  };
}

/** The title of a check; `undefined` for an id this build does not know. */
export function postureCheckTitle(id: string): string | undefined {
  const titles = checkTitles();
  return Object.hasOwn(titles, id) ? titles[id] : undefined;
}

/** The heading of a severity group. */
export function postureSeverityLabel(severity: PostureSeverity): string {
  switch (severity) {
    case 'fail':
      return t('pages.admin.access.posture.severity.fail', 'Failures');
    case 'warn':
      return t('pages.admin.access.posture.severity.warn', 'Warnings');
    case 'info':
    default:
      return t('pages.admin.access.posture.severity.info', 'Worth knowing');
  }
}
