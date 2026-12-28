/**
 * Settings › Action rules: the allow-lists a pipeline's HTTP node (HTTP) and
 * database node (Database) are checked against, one page with two parts. Each
 * part keeps its own rights inside (manage, list, none).
 */
import { lazy } from 'react';

import { t } from '@/shared/i18n';
import { SettingsTabbedPage, type SettingsTabDefinition } from '@/shared/ui/settings/SettingsTabbedPage';
import { ACTION_RULE_TABS, resolveTab, type ActionRuleTab } from '@/shared/ui/settings/settingsTabs';

const Http = lazy(() => import('./HttpActions').then((module) => ({ default: module.HttpActionsContent })));
const Database = lazy(() => import('./DbActions').then((module) => ({ default: module.DbActionsContent })));

export interface ActionRulesPageProps {
  /** The raw `tab` search value. */
  readonly tab: string;
  readonly onSelect: (tab: ActionRuleTab) => void;
}

export function ActionRulesPage({ tab, onSelect }: ActionRulesPageProps) {
  const tabs: readonly SettingsTabDefinition<ActionRuleTab>[] = [
    { id: 'http', label: t('pages.settings.actionRules.http', 'HTTP'), render: () => <Http /> },
    { id: 'database', label: t('pages.settings.actionRules.database', 'Database'), render: () => <Database /> },
  ];
  const { active, showStrip } = resolveTab(tab, ACTION_RULE_TABS, ACTION_RULE_TABS);
  return (
    <SettingsTabbedPage
      tabs={tabs}
      active={active}
      fallback={tabs[0]!}
      showStrip={showStrip}
      ariaLabel={t('pages.settings.actionRules.parts', 'Action rules')}
      onSelect={onSelect}
    />
  );
}
