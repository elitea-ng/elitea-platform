/**
 * The words of the break-glass pages (ADR-0059 decision 5; R3.10a, issue
 * 2541; R3.10b, issue 2617): the reason codes of a request and of a denial,
 * the two levels, and how a span of time reads. The codes are the ledger's
 * (`internal/adminaccess/elevation_request.go`); an unknown code reads as
 * itself, never as nothing.
 */
import { t } from '@/shared/i18n';

/** The reason codes of a request, in the order the form offers them. */
/** The four break-glass names; any one opens the Break-glass page (decision 6). */
export const BREAK_GLASS_PERMISSIONS: readonly string[] = [
  'access.breakglass.request',
  'access.breakglass.approve',
  'access.breakglass.review',
  'access.breakglass.manage',
];

export const ELEVATION_REASON_CODES = ['incident', 'identity_outage', 'recovery', 'other'] as const;

/** The reason codes of a denial, in the order the deny control offers them. */
export const ELEVATION_DENIAL_CODES = [
  'not_justified',
  'more_information_needed',
  'standing_access_suffices',
  'other',
] as const;

export function elevationReasonLabel(code: string): string {
  switch (code) {
    case 'incident':
      return t('pages.admin.breakGlass.reason.incident', 'Incident');
    case 'identity_outage':
      return t('pages.admin.breakGlass.reason.identityOutage', 'Identity outage');
    case 'recovery':
      return t('pages.admin.breakGlass.reason.recovery', 'Recovery');
    case 'other':
      return t('pages.admin.breakGlass.reason.other', 'Other');
    default:
      return code;
  }
}

export function elevationDenialLabel(code: string): string {
  switch (code) {
    case 'not_justified':
      return t('pages.admin.breakGlass.denial.notJustified', 'Not justified');
    case 'more_information_needed':
      return t('pages.admin.breakGlass.denial.moreInformation', 'More information needed');
    case 'standing_access_suffices':
      return t('pages.admin.breakGlass.denial.standingAccess', 'The person’s own access is enough');
    case 'other':
      return t('pages.admin.breakGlass.denial.other', 'Other');
    default:
      return code;
  }
}

/** An elevation level as the console names it: the role's display name. */
export function elevationLevelLabel(level: string): string {
  switch (level) {
    case 'super_admin':
      return t('pages.admin.breakGlass.level.superAdmin', 'Global administrator');
    case 'admin':
      return t('pages.admin.breakGlass.level.admin', 'Platform administrator');
    default:
      return level;
  }
}

/** A span of whole seconds as `1 h 05 min`, `4 min 09 s` or `42 s`. */
export function formatTimeLeft(seconds: number): string {
  const total = Math.max(0, Math.floor(seconds));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  const rest = total % 60;
  const pad = (value: number): string => String(value).padStart(2, '0');
  if (hours > 0) return t('pages.admin.breakGlass.time.hours', '{{h}} h {{m}} min', { h: hours, m: pad(minutes) });
  if (minutes > 0) return t('pages.admin.breakGlass.time.minutes', '{{m}} min {{s}} s', { m: minutes, s: pad(rest) });
  return t('pages.admin.breakGlass.time.seconds', '{{s}} s', { s: rest });
}
