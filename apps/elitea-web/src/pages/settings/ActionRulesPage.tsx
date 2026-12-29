/**
 * Settings › Action rules: the allow-lists a pipeline's HTTP node (HTTP) and
 * database node (Database) are checked against, one page with two parts. Each
 * part keeps its own rights inside (manage, list), and a part the person may
 * neither read nor list is not offered, as Analytics does with its parts. The
 * answer is the permission list the browser already holds; until it arrives
 * both parts are offered.
 */
import { lazy } from 'react';

import { actionRulesFeature } from '@/features/settings';
import { t } from '@/shared/i18n';
import { useSelectedProjectStore } from '@/widgets/app-shell';
import { SettingsTabbedPage, type SettingsTabDefinition } from '@/shared/ui/settings/SettingsTabbedPage';
import { ACTION_RULE_TABS, resolveTab, type ActionRuleTab } from '@/shared/ui/settings/settingsTabs';

const Http = lazy(() => import('./HttpActions').then((module) => ({ default: module.HttpActionsContent })));
const Database = lazy(() => import('./DbActions').then((module) => ({ default: module.DbActionsContent })));

export interface ActionRulesPageProps {
  /** The raw `tab` search value. */
  readonly tab: string;
  readonly onSelect: (tab: ActionRuleTab) => void;
}

/** A part is offered unless the answer is in and grants neither the full rules nor the names. */
function offered(permissions: { readonly resolved: boolean; readonly canManage: boolean; readonly canList: boolean }): boolean {
  return !permissions.resolved || permissions.canManage || permissions.canList;
}

export function ActionRulesPage({ tab, onSelect }: ActionRulesPageProps) {
  const projectId = useSelectedProjectStore((state) => state.project?.id ?? '');
  const httpOffered = offered(actionRulesFeature.http.useHttpActionRulePermissions(projectId));
  const databaseOffered = offered(actionRulesFeature.db.useDbActionRulePermissions(projectId));
  const all: readonly SettingsTabDefinition<ActionRuleTab>[] = [
    { id: 'http', label: t('pages.settings.actionRules.http', 'HTTP'), render: () => <Http /> },
    { id: 'database', label: t('pages.settings.actionRules.database', 'Database'), render: () => <Database /> },
  ];
  const tabs = all.filter((entry) => (entry.id === 'http' ? httpOffered : databaseOffered));
  const { active, showStrip } = resolveTab(
    tab,
    tabs.map((entry) => entry.id),
    ACTION_RULE_TABS,
  );
  return (
    <SettingsTabbedPage
      tabs={tabs}
      active={active}
      fallback={all.find((entry) => entry.id === active) ?? all[0]!}
      showStrip={showStrip}
      ariaLabel={t('pages.settings.actionRules.parts', 'Action rules')}
      onSelect={onSelect}
    />
  );
}
