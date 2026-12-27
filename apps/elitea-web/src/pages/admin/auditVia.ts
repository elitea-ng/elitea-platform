/**
 * The Audit Trail filter for the work of an agent (ADR-0064 section 8): the
 * server's `via` values, and the word for each.
 */
import { t } from '@/shared/i18n';
import { CONSOLE_BASE_PATH } from '@/shared/config/consoleBase';

/** `any_agent` is a filter only; a row holds `mcp` or `assistant`. */
export const AUDIT_VIA_FILTERS = ['any_agent', 'mcp', 'assistant'] as const;

export type AuditViaFilter = (typeof AUDIT_VIA_FILTERS)[number];

export function isAuditViaFilter(value: string): value is AuditViaFilter {
  return (AUDIT_VIA_FILTERS as readonly string[]).includes(value);
}

/**
 * The page of an agent's plan (`router.tsx`), as a plain link: the Audit Trail's
 * tests mount no router. The page opens for the plan's own person only.
 */
export function agentPlanHref(planId: string): string {
  return `${CONSOLE_BASE_PATH}/plans/${encodeURIComponent(planId)}`;
}

/** The word for a `via` value; one this page does not know shows as sent. */
export function auditViaLabel(via: string): string {
  switch (via) {
    case 'any_agent':
      return t('pages.admin.audit.via.anyAgent', 'Any agent');
    case 'mcp':
      return t('pages.admin.audit.via.mcp', 'Agent: MCP client');
    case 'assistant':
      return t('pages.admin.audit.via.assistant', 'Agent: assistant');
    default:
      return via;
  }
}
