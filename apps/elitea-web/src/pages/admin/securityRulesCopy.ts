/**
 * The words of Console › Security signals › Rules (E5.13c, issue 2675): the
 * group key the server names (`SecuritySignalRule.group_key`) and the change
 * kinds a weakening raises.
 */
import { t } from '@/shared/i18n';

import type { WeakeningKind } from './securityRulesModel';

/** What a rule groups its counts by, in words. A key this build does not know is shown as sent. */
export function groupKeyLabel(key: string): string {
  switch (key) {
    case 'user':
      return t('pages.admin.securityRules.group.user', 'Person');
    case 'source':
      return t('pages.admin.securityRules.group.source', 'Content source or digest');
    case 'author':
      return t('pages.admin.securityRules.group.author', 'Content author');
    case 'account_or_client':
      return t('pages.admin.securityRules.group.accountOrClient', 'Account or client');
    case 'deployment':
      return t('pages.admin.securityRules.group.deployment', 'Whole deployment');
    case 'actor':
      return t('pages.admin.securityRules.group.actor', 'Actor of the change');
    case 'principal':
      return t('pages.admin.securityRules.group.principal', 'Principal');
    case 'run':
      return t('pages.admin.securityRules.group.run', 'Run');
    case 'detector':
      return t('pages.admin.securityRules.group.detector', 'Guardrail detector');
    case 'agent':
      return t('pages.admin.securityRules.group.agent', 'Agent');
    default:
      return key;
  }
}

/** One weakening kind as a sentence of the warning. */
export function weakeningText(kind: WeakeningKind): string {
  switch (kind) {
    case 'rule_disabled':
      return t('pages.admin.securityRules.weaken.disabled', 'The rule is turned off.');
    case 'rule_threshold_raised':
      return t('pages.admin.securityRules.weaken.threshold', 'The rule needs more members, or the same in less time.');
    case 'rule_confidence_raised':
      return t('pages.admin.securityRules.weaken.confidence', 'The rule counts only surer signals.');
  }
}
