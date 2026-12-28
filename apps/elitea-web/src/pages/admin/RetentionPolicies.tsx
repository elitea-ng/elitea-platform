/**
 * The Retention policy section of Console > Data retention (issue 1495).
 *
 * One editable row per data class, and the project overrides below. An empty
 * maximum keeps the data forever. The server validates every bound; its
 * refusal text is shown as it is.
 */
import { useState } from 'react';

import Alert from '@mui/material/Alert';
import Box from '@mui/material/Box';
import Typography from '@mui/material/Typography';

import type { RetentionPolicy } from '@/shared/api/generated/model';
import { t } from '@/shared/i18n';
import { ShortIds } from '@/shared/ui/IdText';
import { DataTable, RowActions, type GridTableColumn } from '@/shared/ui/grid-table';

import { RetentionPolicyTable, type PolicyDraft } from './RetentionPolicyTable';
import { OverrideForm, classLabel, errorMessage, parseDays, retentionRequest } from './RetentionOverrideForm';
import { useAdminDangerousConfirm, type AdminDangerousRequest } from './useAdminDangerousConfirm';
import { ADMIN_ACTION, ADMIN_ITEM } from './adminItemIds';
import { useAdminActionControl, useAdminWritable } from './adminWriteAccess';
import { useDeleteProjectOverride, useSetPlatformPolicy } from './api/adminRetentionApi';

function useSavePolicy(
  onError: (message: string) => void,
  onSaved: () => void,
  ask: (request: AdminDangerousRequest) => void,
) {
  const access = useAdminWritable(ADMIN_ITEM.dataRetention);
  const save = access.guard(useSetPlatformPolicy());
  const onSave = (policy: RetentionPolicy, draftText: PolicyDraft) => {
    const parsedMin = parseDays(draftText.minDays);
    const parsedMax = parseDays(draftText.maxDays);
    if (parsedMin === 'invalid' || parsedMax === 'invalid') {
      onError(t('pages.admin.retention.error.days', 'Enter a whole number of days.'));
      return;
    }
    const draft = {
      dataClass: policy.data_class,
      minAgeDays: parsedMin ?? 0,
      maxAgeDays: parsedMax,
      allowProjectOverride: draftText.allowOverride,
    };
    ask({
      ...retentionRequest(policy.data_class, undefined),
      action: 'PUT /api/v2/console/retention/policies/{dataClass} shorten',
      run: (reason) =>
        save.mutate({ draft, reason }, { onSuccess: onSaved, onError: (error) => onError(errorMessage(error)) }),
    });
  };
  return { onSave, isPending: save.isPending };
}

export function RetentionPolicies({ policies }: { readonly policies: readonly RetentionPolicy[] }) {
  const access = useAdminWritable(ADMIN_ITEM.dataRetention);
  const locked = useAdminActionControl(ADMIN_ACTION.retentionManage).disabled;
  const removeOverride = access.guard(useDeleteProjectOverride());
  const confirm = useAdminDangerousConfirm();
  const [error, setError] = useState('');
  const [saved, setSaved] = useState(false);

  const platform = policies.filter((policy) => policy.project_id === null);
  const overrides = policies.filter(
    (policy): policy is typeof policy & { readonly project_id: string } => policy.project_id !== null,
  );
  const overridable = platform
    .filter((policy) => policy.overrides_supported && policy.allow_project_override)
    .map((policy) => policy.data_class);

  const onError = (message: string) => {
    setSaved(false);
    setError(message);
  };
  const onSaved = () => {
    setError('');
    setSaved(true);
  };
  const savePolicy = useSavePolicy(onError, onSaved, confirm.ask);

  const overrideColumns: GridTableColumn<(typeof overrides)[number]>[] = [
    {
      field: 'class',
      label: t('pages.admin.retention.column.class', 'Data class'),
      width: 'minmax(9rem, 1fr)',
      render: (policy) => classLabel(policy.data_class),
    },
    {
      field: 'project',
      label: t('pages.admin.retention.override.project', 'Project id'),
      width: 'minmax(8rem, 1fr)',
      render: (policy) => <ShortIds text={policy.project_id} />,
    },
    {
      field: 'max',
      label: t('pages.admin.retention.column.max', 'Maximum (days)'),
      width: '9rem',
      align: 'right',
      render: (policy) => String(policy.max_age_days ?? t('pages.admin.retention.forever', 'Forever')),
    },
    {
      field: 'actions',
      label: t('pages.admin.retention.column.actions', 'Actions'),
      width: '5rem',
      align: 'right',
      render: (policy) => (
        <RowActions
          rowName={`${classLabel(policy.data_class)} ${policy.project_id}`}
          actions={[
            {
              kind: 'remove',
              disabled: locked || removeOverride.isPending,
              onClick: () =>
                confirm.ask({
                  ...retentionRequest(policy.data_class, policy.project_id),
                  action: 'DELETE /api/v2/console/retention/policies/{dataClass}/projects/{projectID} shorten',
                  run: (reason) =>
                    removeOverride.mutate(
                      { dataClass: policy.data_class, projectId: policy.project_id, reason },
                      { onSuccess: onSaved, onError: (failure) => onError(errorMessage(failure)) },
                    ),
                }),
            },
          ]}
        />
      ),
    },
  ];

  return (
    <Box sx={{ display: 'flex', flexDirection: 'column', gap: '0.75rem' }}>
      {error !== '' ? (
        <Alert severity="error" onClose={() => setError('')} data-testid="admin-retention-error">
          {error}
        </Alert>
      ) : null}
      {saved ? (
        <Alert severity="success" onClose={() => setSaved(false)} data-testid="admin-retention-saved">
          {t('pages.admin.retention.saved', 'Retention policy saved. It applies on the next sweep.')}
        </Alert>
      ) : null}

      <RetentionPolicyTable
        policies={platform}
        locked={locked}
        saving={savePolicy.isPending}
        onSave={savePolicy.onSave}
      />

      <Typography variant="headingSmall" component="h2">
        {t('pages.admin.retention.override.title', 'Project overrides')}
      </Typography>
      <Typography variant="bodySmall" color="text.secondary">
        {t(
          'pages.admin.retention.override.description',
          'A project can keep data for a different time, inside the platform minimum and maximum.',
        )}
      </Typography>
      {overrides.length > 0 ? (
        <DataTable
          label={t('pages.admin.retention.override.title', 'Project overrides')}
          columns={overrideColumns}
          rows={overrides}
          getRowKey={(policy) => `${policy.data_class}:${policy.project_id}`}
        />
      ) : null}
      <OverrideForm classes={overridable} onError={onError} onSaved={onSaved} ask={confirm.ask} />
      {confirm.dialog}
    </Box>
  );
}
