/**
 * The table of Console › Security signals › Rules (E5.13c, issue 2675): one
 * row per correlation rule, with the values in effect. A row opens the
 * rule's drawer (read-only for a caller who may not change rules). There is
 * no delete control: rules are defined in code and never deleted.
 */
import type { ReactNode } from 'react';

import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';
import { StatusChip } from '@/shared/ui/status-chip';

import type { SecuritySignalRule } from './api/securitySignalRulesApi';
import { groupKeyLabel } from './securityRulesCopy';
import { windowText } from './securityRulesModel';
import { confidenceLabel, severityLabel, signalTime } from './securitySignalLabels';

function NameCell({ rule }: { readonly rule: SecuritySignalRule }): ReactNode {
  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', minWidth: 0 }}>
      <Typography
        variant="bodyMedium"
        component="span"
        sx={{ overflowWrap: 'anywhere' }}
        data-testid={`security-rule-open-${rule.rule_id}`}
      >
        {rule.title}
      </Typography>
      <Typography variant="bodySmall" component="span" sx={{ color: 'role.textMuted', overflowWrap: 'anywhere' }}>
        {rule.rule_id}
      </Typography>
    </Box>
  );
}

function StateChip({ rule }: { readonly rule: SecuritySignalRule }): ReactNode {
  const on = rule.effective.enabled;
  return (
    <span data-testid="security-rule-state" data-enabled={String(on)}>
      <StatusChip
        variant="chip"
        tone={on ? 'success' : 'neutral'}
        label={on ? t('pages.admin.securityRules.state.on', 'On') : t('pages.admin.securityRules.state.off', 'Off')}
      />
    </span>
  );
}

function thresholdText(rule: SecuritySignalRule): string {
  const multiple = rule.effective.multiple;
  return multiple == null
    ? String(rule.effective.threshold)
    : t('pages.admin.securityRules.baseline', '{{multiple}}× baseline, at least {{floor}}', {
        multiple,
        floor: rule.effective.threshold,
      });
}

function columns(): GridTableColumn<SecuritySignalRule>[] {
  return [
    {
      field: 'name',
      label: t('pages.admin.securityRules.column.name', 'Rule'),
      width: '2.5fr',
      render: (r) => <NameCell rule={r} />,
    },
    {
      field: 'group',
      label: t('pages.admin.securityRules.column.group', 'Grouped by'),
      width: '1.2fr',
      hideBelow: 900,
      render: (r) => groupKeyLabel(r.group_key),
    },
    {
      field: 'counts',
      label: t('pages.admin.securityRules.column.counts', 'Counts'),
      width: '1.5fr',
      hideBelow: 1000,
      render: (r) => r.types.join(', '),
    },
    {
      field: 'threshold',
      label: t('pages.admin.securityRules.column.threshold', 'Threshold'),
      width: '7rem',
      render: thresholdText,
    },
    {
      field: 'window',
      label: t('pages.admin.securityRules.column.window', 'Window'),
      width: '5rem',
      hideBelow: 1100,
      render: (r) => windowText(r.effective.window_seconds),
    },
    {
      field: 'confidence',
      label: t('pages.admin.securityRules.column.confidence', 'Min. confidence'),
      width: '7rem',
      hideBelow: 1000,
      render: (r) => confidenceLabel(r.effective.min_confidence),
    },
    {
      field: 'severity',
      label: t('pages.admin.securityRules.column.severity', 'Severity'),
      width: '6rem',
      render: (r) => severityLabel(r.severity),
    },
    {
      field: 'enabled',
      label: t('pages.admin.securityRules.column.enabled', 'State'),
      width: '5rem',
      render: (r) => <StateChip rule={r} />,
    },
    {
      field: 'fired',
      label: t('pages.admin.securityRules.column.lastFired', 'Last fired'),
      width: '10rem',
      hideBelow: 1100,
      render: (r) => (
        <span data-testid="security-rule-fired">
          {r.last_fired_at === null
            ? t('pages.admin.securityRules.neverFired', 'Not in 7 days')
            : signalTime(r.last_fired_at)}
        </span>
      ),
    },
  ];
}

export interface SecurityRulesTableProps {
  readonly rules: readonly SecuritySignalRule[];
  readonly onOpen: (ruleId: string) => void;
}

export function SecurityRulesTable({ rules, onOpen }: SecurityRulesTableProps): ReactNode {
  return (
    <DataTable
      label={t('pages.admin.securitySignals.tab.rules', 'Rules')}
      columns={columns()}
      rows={rules}
      getRowKey={(rule) => rule.rule_id}
      getRowTestId={(rule) => `security-rule-row-${rule.rule_id}`}
      onRowClick={(rule) => onOpen(rule.rule_id)}
      data-testid="security-rules-table"
    />
  );
}
