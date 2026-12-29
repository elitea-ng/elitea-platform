/**
 * Settings › Analytics: the project's activity (Activity) and its spend against
 * the budget (Spend), one page with two parts. Each part keeps its own switch
 * on the platform: Activity needs `analytics_enabled`, Spend needs
 * `cost_budgets_enabled`. The page is in the menu when either is on, and a part
 * that is off is absent from the strip.
 */
import { lazy, type ReactNode } from 'react';

import { t } from '@/shared/i18n';
import { useIsAnalyticsVisible } from '@/shared/lib/hooks/useIsAnalyticsVisible';
import { useIsUsageVisible } from '@/shared/lib/hooks/useIsUsageVisible';
import { SettingsTabbedPage, type SettingsTabDefinition } from '@/shared/ui/settings/SettingsTabbedPage';
import { ANALYTICS_TABS, resolveTab, type AnalyticsTab } from '@/shared/ui/settings/settingsTabs';

import type { UsageScope } from './api/projectUsageApi';

const Activity = lazy(() => import('./ActivityTab').then((module) => ({ default: module.ActivityTab })));
const Spend = lazy(() => import('./SpendTab').then((module) => ({ default: module.SpendTab })));

export interface AnalyticsPageProps {
  /** The raw `tab` search value. */
  readonly tab: string;
  readonly onSelect: (tab: AnalyticsTab) => void;
  readonly userId: string;
  readonly dateFrom: string;
  readonly dateTo: string;
  readonly scope: UsageScope;
}

export interface AnalyticsTabsProps {
  readonly tab: string;
  readonly onSelect: (tab: AnalyticsTab) => void;
  /** `analytics_enabled`: the Activity tab exists. */
  readonly activityVisible: boolean;
  /** `cost_budgets_enabled`: the Spend tab exists. */
  readonly spendVisible: boolean;
  readonly renderActivity: () => ReactNode;
  readonly renderSpend: () => ReactNode;
}

/** The tabs and the rule for which one opens; the flags and the screens come in as arguments. */
export function AnalyticsTabs({ tab, onSelect, activityVisible, spendVisible, renderActivity, renderSpend }: AnalyticsTabsProps) {
  const all: readonly SettingsTabDefinition<AnalyticsTab>[] = [
    { id: 'activity', label: t('pages.settings.analytics.activity', 'Activity'), render: renderActivity },
    { id: 'spend', label: t('pages.settings.analytics.spend', 'Spend'), render: renderSpend },
  ];
  const visible = all.filter((entry) => (entry.id === 'activity' ? activityVisible : spendVisible));
  const { active, showStrip } = resolveTab(
    tab,
    visible.map((entry) => entry.id),
    ANALYTICS_TABS,
  );
  return (
    <SettingsTabbedPage
      tabs={visible}
      active={active}
      fallback={all.find((entry) => entry.id === active) ?? all[0]!}
      showStrip={showStrip}
      ariaLabel={t('pages.settings.analytics.parts', 'Analytics')}
      onSelect={onSelect}
    />
  );
}

export function AnalyticsPage({ tab, onSelect, userId, dateFrom, dateTo, scope }: AnalyticsPageProps) {
  return (
    <AnalyticsTabs
      tab={tab}
      onSelect={onSelect}
      activityVisible={useIsAnalyticsVisible()}
      spendVisible={useIsUsageVisible()}
      renderActivity={() => <Activity userId={userId} dateFrom={dateFrom} dateTo={dateTo} />}
      renderSpend={() => <Spend scope={scope} />}
    />
  );
}
