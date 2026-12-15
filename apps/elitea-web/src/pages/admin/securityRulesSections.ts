/**
 * The sections of the Rules tab that later stories fill (ADR-0058 E5.13c,
 * issue 2675): the mount points of the same tab, so each story adds one row
 * here and its component, and changes nothing else.
 *
 *  - `RULES_TAB_SECTIONS` render under the rules table, one titled panel
 *    each: the notification routes editor (E5.6d, issue 2673).
 *  - `RULE_DRAWER_SECTIONS` render in a rule's drawer under its editor,
 *    with that rule: the response bindings (E5.14c, issue 2677). The dry
 *    run (E5.15, issue 2417) is a control of the editor itself, since it
 *    replays the editor's unsaved values.
 *
 * A section decides for itself what a caller who may only read sees; the
 * tab passes it whether the caller may change rules (`rulesWritable`).
 * Every section is presentation only: the server stays the gate.
 */
import { createElement, type ReactNode } from 'react';

import { t } from '@/shared/i18n';

import type { SecuritySignalRule } from './api/securitySignalRulesApi';
import { SecurityRuleResponses } from './SecurityRuleResponses';
import { SecuritySignalRoutes } from './SecuritySignalRoutes';

export interface RulesTabSection {
  /** The test id suffix: `security-rules-section-<key>`. */
  readonly key: string;
  readonly title: () => string;
  readonly render: (writable: boolean) => ReactNode;
}

export interface RuleDrawerSection {
  /** The test id suffix: `security-rule-section-<key>`. */
  readonly key: string;
  readonly title: () => string;
  readonly render: (rule: SecuritySignalRule, writable: boolean) => ReactNode;
}

/** Under the rules table, in order. */
export const RULES_TAB_SECTIONS: readonly RulesTabSection[] = [
  {
    key: 'routes',
    title: () => t('pages.admin.securityRoutes.title', 'Notification routes'),
    render: (writable) => createElement(SecuritySignalRoutes, { writable }),
  },
];

/** In a rule's drawer, under the editor, in order. */
export const RULE_DRAWER_SECTIONS: readonly RuleDrawerSection[] = [
  {
    key: 'responses',
    title: () => t('pages.admin.securityResponses.bindingsTitle', 'Automatic responses'),
    // Keyed on the rule only: the refetch after a save must not remount it
    // (and drop its Saved line); the form resets from the saved rule instead.
    render: (rule, writable) => createElement(SecurityRuleResponses, { key: rule.rule_id, rule, writable }),
  },
];
