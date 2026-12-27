/**
 * The platform retention rows (issue 4789): the console's shared `DataTable`
 * with one editable row per data class. The drafts live here, one per row, so
 * a row keeps what was typed while the other rows save.
 */
import { useState, type ReactNode } from 'react';

import Button from '@mui/material/Button';
import Switch from '@mui/material/Switch';
import TextField from '@mui/material/TextField';
import Typography from '@mui/material/Typography';

import type { RetentionPolicy } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { DataTable, type GridTableColumn } from '@/shared/ui/grid-table';

import { classLabel } from './RetentionOverrideForm';

export interface PolicyDraft {
  readonly minDays: string;
  readonly maxDays: string;
  readonly allowOverride: boolean;
}

function classNote(policy: RetentionPolicy): string | undefined {
  switch (policy.data_class) {
    case 'gateway_request_log':
      return t(
        'pages.admin.retention.note.gateway',
        'The LLM gateway reads this value on its hourly prune. It cannot keep the log forever.',
      );
    case 'admin_audit':
    case 'security_audit':
      return policy.updated_by === null
        ? t(
            'pages.admin.retention.note.deploymentEnv',
            'Not saved yet: the deployment setting applies until you save this row.',
          )
        : undefined;
    case 'attachment':
      return t(
        'pages.admin.retention.note.attachment',
        'Attachments are deleted with their conversation. A separate maximum is not available yet.',
      );
    case 'security_signal':
      return t(
        'pages.admin.retention.note.securitySignal',
        'Deleted in whole closed epochs (a week for the platform, a month per project) once the newest signal of an epoch is older than the maximum. The seeded 400 days applies without a save.',
      );
    default:
      return undefined;
  }
}

function initialDraft(policy: RetentionPolicy): PolicyDraft {
  return {
    minDays: String(policy.min_age_days),
    maxDays: policy.max_age_days === null ? '' : String(policy.max_age_days),
    allowOverride: policy.allow_project_override,
  };
}

/** A row saved anew (its `updated_at` moved) starts again from the saved values. */
const draftKey = (policy: RetentionPolicy): string => `${policy.data_class}:${policy.updated_at}`;

function policyColumns(
  draftOf: (policy: RetentionPolicy) => PolicyDraft,
  change: (policy: RetentionPolicy, patch: Partial<PolicyDraft>) => void,
  locked: boolean,
  saving: boolean,
  onSave: (policy: RetentionPolicy, draft: PolicyDraft) => void,
): GridTableColumn<RetentionPolicy>[] {
  return [
    {
      field: 'class',
      label: t('pages.admin.retention.column.class', 'Data class'),
      width: 'minmax(12rem, 2fr)',
      render: (policy) => {
        const note = classNote(policy);
        return (
          <div>
            <Typography variant="bodyMedium" component="div">
              {classLabel(policy.data_class)}
            </Typography>
            <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
              {policy.enforced_by}
            </Typography>
            {note ? (
              <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
                {note}
              </Typography>
            ) : null}
          </div>
        );
      },
    },
    {
      field: 'min',
      label: t('pages.admin.retention.column.min', 'Minimum (days)'),
      width: '9rem',
      render: (policy) => (
        <TextField
          size="small"
          value={draftOf(policy).minDays}
          disabled={locked}
          onChange={(event) => change(policy, { minDays: event.target.value })}
          slotProps={{
            htmlInput: {
              'aria-label': `${t('pages.admin.retention.column.min', 'Minimum (days)')}: ${classLabel(policy.data_class)}`,
            },
          }}
          sx={{ width: '7rem' }}
        />
      ),
    },
    {
      field: 'max',
      label: t('pages.admin.retention.column.max', 'Maximum (days)'),
      width: '9rem',
      render: (policy) => (
        <div>
          <TextField
            size="small"
            value={draftOf(policy).maxDays}
            disabled={locked}
            placeholder={t('pages.admin.retention.forever', 'Forever')}
            onChange={(event) => change(policy, { maxDays: event.target.value })}
            slotProps={{
              htmlInput: {
                'aria-label': `${t('pages.admin.retention.column.max', 'Maximum (days)')}: ${classLabel(policy.data_class)}`,
              },
            }}
            sx={{ width: '7rem' }}
          />
          <Typography variant="bodySmall" component="div" sx={{ color: 'role.textMuted' }}>
            {t('pages.admin.retention.floor', 'Floor')}: {policy.floor_days}
          </Typography>
        </div>
      ),
    },
    {
      field: 'override',
      label: t('pages.admin.retention.column.override', 'Project overrides'),
      width: '9rem',
      hideBelow: 760,
      render: (policy) =>
        policy.overrides_supported ? (
          <Switch
            checked={draftOf(policy).allowOverride}
            disabled={locked}
            onChange={(event) => change(policy, { allowOverride: event.target.checked })}
            slotProps={{
              input: {
                'aria-label': `${t('pages.admin.retention.column.override', 'Project overrides')}: ${classLabel(policy.data_class)}`,
              },
            }}
          />
        ) : (
          t('pages.admin.retention.overrideUnsupported', 'Not available')
        ),
    },
    {
      field: 'actions',
      label: t('pages.admin.retention.column.actions', 'Actions'),
      width: '6rem',
      align: 'right',
      // Save commits the typed values of the row: an inline edit, not a row action.
      render: (policy) => (
        <Button
          variant="outlined"
          size="small"
          disabled={locked || saving}
          onClick={() => onSave(policy, draftOf(policy))}
        >
          {t('pages.admin.retention.save', 'Save')}
        </Button>
      ),
    },
  ];
}

export function RetentionPolicyTable({
  policies,
  locked,
  saving,
  onSave,
}: {
  readonly policies: readonly RetentionPolicy[];
  readonly locked: boolean;
  readonly saving: boolean;
  readonly onSave: (policy: RetentionPolicy, draft: PolicyDraft) => void;
}): ReactNode {
  const [drafts, setDrafts] = useState<Readonly<Record<string, PolicyDraft>>>({});
  const draftOf = (policy: RetentionPolicy): PolicyDraft => drafts[draftKey(policy)] ?? initialDraft(policy);
  const change = (policy: RetentionPolicy, patch: Partial<PolicyDraft>): void =>
    setDrafts((current) => ({ ...current, [draftKey(policy)]: { ...draftOf(policy), ...patch } }));
  return (
    <DataTable
      label={t('pages.admin.retention.tab.policies', 'Retention policy')}
      columns={policyColumns(draftOf, change, locked, saving, onSave)}
      rows={policies}
      getRowKey={draftKey}
      getRowTestId={(policy) => `admin-retention-row-${policy.data_class}`}
    />
  );
}
